package modelconn

import (
	"bytes"
	"context"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/pkg/config"
)

func configuredAt(name string, l Location) (m config.ModelConfig) {
	m = configured(name)
	m.Location = string(l)
	return m
}

func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	usual := log.Logger
	log.Logger = zerolog.New(&out)
	t.Cleanup(func() { log.Logger = usual })
	return &out
}

func TestTheConfigurationDeclaresWhereAModelRuns(t *testing.T) {
	s := newService(t, false)
	out := logged(t)
	declared := configuredAt("Declared", LocationPrivate)
	price := 0.3
	declared.CachedInputPricePerMTok = &price
	use(t, s, modelsConfig(declared, configured("Silent")))

	c, err := s.Get(t.Context(), "config:declared")
	require.NoError(t, err)
	assert.Equal(t, LocationPrivate, c.Location)
	assert.Equal(t, &price, c.CachedInputPricePerMTok)

	c, err = s.Get(t.Context(), "config:silent")
	require.NoError(t, err)
	assert.Empty(t, c.Location, "the address never sets it")
	assert.Equal(t, 1, bytes.Count(out.Bytes(), []byte("\n")), "one warning, for the one that says nothing: %s", out)
	for _, part := range []string{"Silent", "models.connections[1].location", `"suggested":"local"`} {
		assert.Contains(t, out.String(), part)
	}

	_, err = FromConfig(modelsConfig(configuredAt("Hosted", fakeKey)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "location")
	assert.NotContains(t, err.Error(), fakeKey)
}

func TestThePlanningDefault(t *testing.T) {
	s := newService(t, false)
	ctx := t.Context()
	run, err := s.Create(ctx, ollamaInput("Run"), "admin")
	require.NoError(t, err)
	plan, err := s.Create(ctx, ollamaInput("Plan"), "admin")
	require.NoError(t, err)
	st, err := s.DefaultsState(ctx)
	require.NoError(t, err)
	assert.Empty(t, st.PlanningModelID, "adding models chooses none")

	_, err = s.SetDefaults(ctx, Defaults{ChatModelID: run.ID, TasksModelID: run.ID, PlanningModelID: "00000000-0000-0000-0000-000000000000"}, "")
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, "planning_model_id", verr.Field)
	_, err = s.SetDefaults(ctx, Defaults{ChatModelID: run.ID, TasksModelID: run.ID, PlanningModelID: plan.ID}, "")
	require.NoError(t, err)
	d, err := s.Defaults(ctx)
	require.NoError(t, err)
	assert.Equal(t, plan.ID, d.PlanningModelID)

	require.NoError(t, s.Delete(ctx, plan.ID, ""))
	st, err = s.DefaultsState(ctx)
	require.NoError(t, err)
	assert.True(t, st.PlanningRemoved)
	assert.Empty(t, st.PlanningModelID)

	cfg := modelsConfig(configured("Gateway"))
	cfg.Defaults.Planning = "gateway"
	use(t, s, cfg)
	st, err = s.DefaultsState(ctx)
	require.NoError(t, err)
	assert.True(t, st.PlanningFromConfig)
	assert.Equal(t, "config:gateway", st.PlanningModelID)
	_, err = s.SetDefaults(ctx, Defaults{ChatModelID: run.ID, TasksModelID: run.ID}, "")
	var fixed *FixedDefaultError
	require.ErrorAs(t, err, &fixed)
	assert.Equal(t, "models.defaults.planning", fixed.Setting)
}

func TestChoosingWhereSensitiveDataMayGo(t *testing.T) {
	s := newService(t, false)
	ctx := t.Context()
	in := ollamaInput("Local")
	in.Location = LocationLocal
	local, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)
	in.Name, in.Location = "Private", LocationPrivate
	private, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)
	in.Name, in.Location = "Undeclared", ""
	undeclared, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)

	st, err := s.SensitiveDataState(ctx)
	require.NoError(t, err)
	assert.Equal(t, SensitiveDataState{SensitiveData: SensitiveData{Allowed: AllowedPerModel, Untraced: UntracedSensitive}}, st, "a new install is told the defaults in full")

	for name, tc := range map[string]struct {
		set   SensitiveData
		field string
	}{
		"allowed":                 {SensitiveData{Allowed: "everywhere"}, "allowed"},
		"untraced":                {SensitiveData{Untraced: "maybe"}, "untraced"},
		"no such model":           {SensitiveData{ContinueOn: "00000000-0000-0000-0000-000000000000"}, "continue_on"},
		"not a model":             {SensitiveData{ContinueOn: "nonsense"}, "continue_on"},
		"undeclared":              {SensitiveData{ContinueOn: undeclared.ID}, "continue_on"},
		"undeclared, untraced ok": {SensitiveData{ContinueOn: undeclared.ID, Untraced: UntracedAllowed}, "continue_on"},
		"private under local":     {SensitiveData{Allowed: AllowedLocal, ContinueOn: private.ID}, "continue_on"},
	} {
		_, err := s.SetSensitiveData(ctx, tc.set, "")
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, name)
		assert.Equal(t, tc.field, verr.Field, name)
	}
	st, err = s.SensitiveDataState(ctx)
	require.NoError(t, err)
	assert.False(t, st.Chosen, "nothing refused was stored")

	st, err = s.SetSensitiveData(ctx, SensitiveData{Allowed: AllowedLocal, ContinueOn: local.ID}, "")
	require.NoError(t, err)
	want := SensitiveDataState{SensitiveData: SensitiveData{Allowed: AllowedLocal, Untraced: UntracedSensitive, ContinueOn: local.ID, Chosen: true}}
	assert.Equal(t, want, st)
	rule, err := s.sensitiveData(ctx)
	require.NoError(t, err)
	assert.Equal(t, want.SensitiveData, rule)

	// It is said when the model to go on with no longer serves
	in.Name, in.Location = "Local", LocationExternal
	_, err = s.Update(ctx, local.ID, in)
	require.NoError(t, err)
	st, err = s.SensitiveDataState(ctx)
	require.NoError(t, err)
	assert.True(t, st.ContinueOnNotAllowed)
	require.NoError(t, s.Delete(ctx, local.ID, ""))
	st, err = s.SensitiveDataState(ctx)
	require.NoError(t, err)
	assert.True(t, st.ContinueOnRemoved)
	assert.False(t, st.ContinueOnNotAllowed)
}

func TestTheConfigurationWinsOverTheChosenRule(t *testing.T) {
	s := newService(t, false)
	ctx := t.Context()
	_, err := s.SetSensitiveData(ctx, SensitiveData{Allowed: AllowedAny, Untraced: UntracedAllowed}, "")
	require.NoError(t, err)

	cfg := modelsConfig(configuredAt("NAS", LocationLocal), configuredAt("Hosted", LocationExternal))
	cfg.SensitiveData.Allowed, cfg.SensitiveData.ContinueOn = "local", " nas "
	use(t, s, cfg)
	rule, err := s.sensitiveData(ctx)
	require.NoError(t, err)
	assert.Equal(t, SensitiveData{Allowed: AllowedLocal, Untraced: UntracedAllowed, ContinueOn: "config:nas", Chosen: true}, rule)
	st, err := s.SensitiveDataState(ctx)
	require.NoError(t, err)
	assert.True(t, st.AllowedFromConfig)
	assert.True(t, st.ContinueOnFromConfig)
	assert.False(t, st.UntracedFromConfig)

	var fixed *FixedDefaultError
	_, err = s.SetSensitiveData(ctx, SensitiveData{Allowed: AllowedAny, ContinueOn: "config:nas"}, "")
	require.ErrorAs(t, err, &fixed)
	assert.Equal(t, "models.sensitive_data.allowed", fixed.Setting)
	_, err = s.SetSensitiveData(ctx, SensitiveData{Allowed: AllowedLocal}, "")
	require.ErrorAs(t, err, &fixed)
	assert.Equal(t, "models.sensitive_data.continue_on", fixed.Setting)
	_, err = s.SetSensitiveData(ctx, SensitiveData{Allowed: AllowedLocal, Untraced: UntracedSensitive, ContinueOn: "config:nas"}, "")
	require.NoError(t, err, "what the configuration leaves open can still be chosen")

	// The same database once the configuration says nothing: what was chosen before applies again
	without := NewService(s.db, s.settings, nil)
	rule, err = without.sensitiveData(ctx)
	require.NoError(t, err)
	assert.Equal(t, SensitiveData{Allowed: AllowedAny, Untraced: UntracedSensitive, Chosen: true}, rule)
}

func TestABadRuleInTheConfigurationStopsTheStart(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*config.SensitiveDataConfig)
		want string
	}{
		"allowed":           {func(c *config.SensitiveDataConfig) { c.Allowed = fakeKey }, "models.sensitive_data.allowed"},
		"untraced":          {func(c *config.SensitiveDataConfig) { c.Untraced = fakeKey }, "models.sensitive_data.untraced"},
		"no such model":     {func(c *config.SensitiveDataConfig) { c.ContinueOn = fakeKey }, "models.sensitive_data.continue_on"},
		"a forbidden model": {func(c *config.SensitiveDataConfig) { c.Allowed, c.ContinueOn = "local", "Hosted" }, "models.sensitive_data.continue_on"},
	} {
		cfg := modelsConfig(configuredAt("Hosted", LocationExternal))
		tc.set(&cfg.SensitiveData)
		_, err := FromConfig(cfg)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), tc.want)
		assert.NotContains(t, err.Error(), fakeKey)
	}
}

// Whatever is in the setting, a value nobody knows never opens the rule.
func TestAnOddStoredRuleIsNotReadAsOpen(t *testing.T) {
	s := NewService(nil, &memorySettings{values: map[string]string{SensitiveDataKey: `{"allowed":"everywhere","untraced":"maybe"}`}}, nil)
	rule, err := s.sensitiveData(context.Background())
	require.NoError(t, err)
	for _, l := range []Location{LocationLocal, LocationPrivate, LocationExternal, ""} {
		for _, c := range []sensitivity.Class{sensitivity.UntracedText, sensitivity.Unknown, sensitivity.Sensitive} {
			assert.False(t, rule.Permits(Connection{Location: l}, sensitivity.Held{Class: c}))
		}
	}
}

func TestAnUpgradeIsToldAtStartUpThatNobodyChoseTheRule(t *testing.T) {
	s := newService(t, false)
	out := logged(t)
	require.NoError(t, s.UseConfig(t.Context(), ConfigModels{}))
	assert.Empty(t, out.String(), "a new install has nothing to be told")

	// As migration 000114 leaves it where models were in use before
	require.NoError(t, s.settings.Set(t.Context(), SensitiveDataKey, SensitiveData{Allowed: AllowedAny}, ""))
	require.NoError(t, s.UseConfig(t.Context(), ConfigModels{}))
	assert.Contains(t, out.String(), "models.sensitive_data.allowed")
	st, err := s.SensitiveDataState(t.Context())
	require.NoError(t, err)
	assert.Equal(t, AllowedAny, st.Allowed)
	assert.False(t, st.Chosen)

	out.Reset()
	_, err = s.SetSensitiveData(t.Context(), SensitiveData{Allowed: AllowedAny}, "")
	require.NoError(t, err)
	require.NoError(t, s.UseConfig(t.Context(), ConfigModels{}))
	assert.Empty(t, out.String())
}
