package pipelinetools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// binarySource is a plugin that is a binary of its own, which none of these tests start.
type binarySource struct{ plugin.Source }

func (binarySource) Binary() plugin.Binary { return plugin.Binary{Path: "/nowhere", SHA256: []byte{1}} }

var azureSecret = []string{"tenant_id", "client_id", "client_secret"}

func TestMain(m *testing.M) {
	tools := []pluginsdk.ToolSpec{{Name: "scale"}, {Name: "restart"}, {Name: "logs", Reversibility: pluginsdk.ReversibilityReadOnly}, {Name: "status", Reversibility: pluginsdk.ReversibilityReadOnly}}
	triggers := []pluginsdk.TriggerSpec{{Name: "unhealthy", Params: []pluginsdk.ToolParam{{Name: "minutes", Type: pluginsdk.ParamInt, Min: 1, Max: 60}}}}
	for _, p := range []struct {
		meta   pluginsdk.Meta
		source plugin.Source
	}{
		{pluginsdk.Meta{ID: "toolful", Name: "Toolful", SupportsTools: true, Tools: tools, SupportsTriggers: true, Triggers: triggers}, binarySource{}},
		{pluginsdk.Meta{ID: "azure", Name: "Azure", SupportsTools: true, Tools: tools, SupportsTriggers: true, Triggers: triggers, SignIn: []pluginsdk.SignInMethod{
			pluginsdk.AzureIdentitySignInAt(""), {ID: "secret", Fields: azureSecret, Required: azureSecret},
		}}, binarySource{}},
		{pluginsdk.Meta{ID: "bearer", Name: "Bearer", SupportsTools: true, Tools: tools, SignIn: []pluginsdk.SignInMethod{
			{ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot, Fields: []string{"client_id"}, Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "host"}},
			{ID: "token", Fields: []string{"host", "client_id", "api_key"}},
		}}, binarySource{}},
		{pluginsdk.Meta{ID: "github", Name: "GitHub", SupportsTools: true, Tools: tools}, binarySource{}},
		{pluginsdk.Meta{ID: "toolless", Name: "Toolless"}, binarySource{}},
		{pluginsdk.Meta{ID: "builtin", Name: "Built in", SupportsTools: true, Tools: tools}, nil},
	} {
		if err := plugin.GetRegistry().Register(p.meta, p.source); err != nil {
			panic(err)
		}
	}
	os.Exit(pgtest.Main(m))
}

func TestSetGetAndList(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	one, err := schedules.CreateSchedule(ctx, "one", "toolful", map[string]any{"host": "x"}, "", true, false, false, nil)
	require.NoError(t, err)
	_, err = schedules.CreateSchedule(ctx, "two", "toolful", nil, "", true, false, false, nil)
	require.NoError(t, err)

	got, err := store.Get(ctx, one.ID)
	require.NoError(t, err)
	assert.False(t, got.On(), "nothing is on until someone says so")

	_, err = store.Set(ctx, one.ID, []string{"scale", "restart", "scale"}, map[string]Trigger{"unhealthy": {Params: map[string]any{"minutes": 5}, Cooldown: "10m"}}, nil)
	require.NoError(t, err)
	enabled, err := store.ListEnabled(ctx)
	require.NoError(t, err)
	require.Len(t, enabled, 1)
	assert.Equal(t, []string{"restart", "scale"}, enabled[0].Tools)
	assert.Equal(t, "10m", enabled[0].Triggers["unhealthy"].Cooldown)

	for name, bad := range map[string]struct {
		tools    []string
		triggers map[string]Trigger
	}{
		"unknown tool":      {tools: []string{"destroy"}},
		"unknown trigger":   {triggers: map[string]Trigger{"nope": {}}},
		"bad parameter":     {triggers: map[string]Trigger{"unhealthy": {Params: map[string]any{"minutes": 500}}}},
		"unknown parameter": {triggers: map[string]Trigger{"unhealthy": {Params: map[string]any{"expr": "x"}}}},
		"short cooldown":    {triggers: map[string]Trigger{"unhealthy": {Cooldown: "1s"}}},
	} {
		_, err := store.Set(ctx, one.ID, bad.tools, bad.triggers, nil)
		require.ErrorIs(t, err, ErrInvalid, name)
	}

	_, err = store.Set(ctx, one.ID, nil, nil, nil)
	require.NoError(t, err)
	enabled, err = store.ListEnabled(ctx)
	require.NoError(t, err)
	assert.Empty(t, enabled)

	_, err = store.Set(ctx, one.ID, []string{"scale"}, nil, nil)
	require.NoError(t, err)
	require.NoError(t, schedules.DeleteSchedule(ctx, one.ID))
	enabled, err = store.ListEnabled(ctx)
	require.NoError(t, err)
	assert.Empty(t, enabled, "the settings go with the pipeline")
}

// The one switch that lets people read must not carry a change or an event, whatever a page sends with it.
func TestSetReadsAddsNothingButReads(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := t.Context()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	one, err := schedules.CreateSchedule(ctx, "one", "toolful", nil, "", true, false, false, nil)
	require.NoError(t, err)

	got, err := store.SetReads(ctx, one.ID, []string{"logs", "status"}, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"logs", "status"}, got.Tools)

	watched := map[string]Trigger{"unhealthy": {Params: map[string]any{"minutes": 5}, Cooldown: "10m"}}
	for name, bad := range map[string]struct {
		tools    []string
		triggers map[string]Trigger
	}{
		"a change":                 {tools: []string{"logs", "scale"}},
		"an event":                 {tools: []string{"logs"}, triggers: watched},
		"a tool it does not have":  {tools: []string{"logs", "destroy"}},
		"an event without setting": {triggers: map[string]Trigger{"unhealthy": {}}},
	} {
		_, err := store.SetReads(ctx, one.ID, bad.tools, bad.triggers, nil)
		require.ErrorIs(t, err, ErrInvalid, name)
		now, err := store.Get(ctx, one.ID)
		require.NoError(t, err)
		assert.Equal(t, []string{"logs", "status"}, now.Tools, name)
		assert.Empty(t, now.Triggers, name)
	}

	// What was on already goes back untouched, and only the same
	_, err = store.Set(ctx, one.ID, []string{"scale"}, watched, nil)
	require.NoError(t, err)
	got, err = store.SetReads(ctx, one.ID, []string{"scale", "logs", "status"}, watched, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"logs", "scale", "status"}, got.Tools)
	assert.Equal(t, "10m", got.Triggers["unhealthy"].Cooldown)
	_, err = store.SetReads(ctx, one.ID, []string{"scale", "logs"}, map[string]Trigger{"unhealthy": {Params: map[string]any{"minutes": 9}}}, nil)
	require.ErrorIs(t, err, ErrInvalid, "the settings of an event are not this switch's to change")
	got, err = store.SetReads(ctx, one.ID, []string{"scale"}, watched, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"scale"}, got.Tools, "switched off again, the change stays")
}

func TestEligibleConfigSaysWhyBeforeThereIsAPipeline(t *testing.T) {
	require.NoError(t, EligibleConfig("toolful", map[string]any{"host": "x"}))
	require.NoError(t, EligibleConfig("toolful", nil))
	require.NoError(t, EligibleConfig("toolful", map[string]any{"audience": "sts.amazonaws.com"}), "Marmot's own identity")
	for name, err := range map[string]error{
		"an identity for no one": EligibleConfig("toolful", map[string]any{"audience": "https://nobody.example"}),
		"no tools":               EligibleConfig("toolless", nil),
		"a community one":        EligibleConfig("kelp/kelp", nil),
		"not installed":          EligibleConfig("gone", nil),
	} {
		require.ErrorIs(t, err, ErrNotEligible, name)
	}
}

func TestToolOn(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	on := func(pipeline, tool string) bool {
		t.Helper()
		ok, err := store.ToolOn(ctx, pipeline, tool)
		require.NoError(t, err)
		return ok
	}
	one, err := schedules.CreateSchedule(ctx, "one", "toolful", nil, "", true, false, false, nil)
	require.NoError(t, err)
	_, err = schedules.CreateSchedule(ctx, "two", "toolful", nil, "", true, false, false, nil)
	require.NoError(t, err)
	assert.False(t, on("one", "scale"), "nothing is on until someone says so")
	_, err = store.Set(ctx, one.ID, []string{"scale"}, nil, nil)
	require.NoError(t, err)
	assert.True(t, on("one", "scale"))
	assert.False(t, on("one", "restart"))
	assert.False(t, on("two", "scale"))
	assert.False(t, on("three", "scale"))

	_, err = db.Exec(ctx, `UPDATE ingestion_schedules SET config = '{"audience": "sts.amazonaws.com"}' WHERE id = $1`, one.ID)
	require.NoError(t, err)
	assert.True(t, on("one", "scale"), "it now signs in with Marmot's own identity")
	_, err = db.Exec(ctx, `UPDATE ingestion_schedules SET config = '{"audience": "https://nobody.example"}' WHERE id = $1`, one.ID)
	require.NoError(t, err)
	assert.False(t, on("one", "scale"), "the local runner can no longer serve it")
	_, err = db.Exec(ctx, `UPDATE ingestion_schedules SET served_by_type = 'service_account', served_by_id = uuid_generate_v4() WHERE id = $1`, one.ID)
	require.NoError(t, err)
	assert.True(t, on("one", "restart"), "its own runner says what is on")
}

func TestEveryNameSinceToolsWereSwitchedOnIsKept(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	s, err := schedules.CreateSchedule(ctx, "one", "toolful", nil, "", true, false, false, nil)
	require.NoError(t, err)
	names := func() []string {
		t.Helper()
		got, err := store.Get(ctx, s.ID)
		require.NoError(t, err)
		return got.Names
	}
	set := func(tools ...string) {
		t.Helper()
		_, err := store.Set(ctx, s.ID, tools, nil, nil)
		require.NoError(t, err)
	}
	rename := func(name string) {
		t.Helper()
		_, err := schedules.UpdateSchedule(ctx, s.ID, name, s.PluginID, s.Config, s.CronExpression, s.Enabled, false, false)
		require.NoError(t, err)
	}
	set("scale")
	assert.Equal(t, []string{"one"}, names())
	rename("two")
	rename("three")
	set("scale", "restart")
	rename("two")
	assert.Equal(t, []string{"one", "two", "three"}, names(), "each name once, whatever is saved in between")
	got, err := store.Get(ctx, s.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"one", "three"}, got.FormerNames("two"))

	// A rename that is rolled back leaves no name behind.
	tx, err := db.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE ingestion_schedules SET name = 'four' WHERE id = $1`, s.ID)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback(ctx))
	assert.Len(t, names(), 3)

	set()
	rename("five")
	set("scale")
	assert.Equal(t, []string{"five"}, names(), "switching everything off is what starts again")
}

func TestEachSaveRecordsWhatTheOneBeforeItLeft(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	s, err := schedules.CreateSchedule(ctx, "one", "toolful", nil, "", true, false, false, nil)
	require.NoError(t, err)

	// Appended to only while the pipeline is locked, so the order is the order of the saves.
	var changes []Change
	record := func(_ context.Context, _ pgx.Tx, c Change) error {
		changes = append(changes, c)
		return nil
	}
	sets := [][]string{{"scale"}, {"restart"}, {"restart", "scale"}, nil, {"scale"}, {"restart"}, nil, {"scale"}}
	var wg sync.WaitGroup
	for _, tools := range sets {
		wg.Go(func() {
			_, err := store.Set(ctx, s.ID, tools, nil, nil, record)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	require.Len(t, changes, len(sets))
	before := []string(nil)
	for i, c := range changes {
		assert.Equal(t, "one", c.Pipeline)
		assert.ElementsMatch(t, before, c.Was.Tools, "save %d", i)
		before = c.Now.Tools
	}
	got, err := store.Get(ctx, s.ID)
	require.NoError(t, err)
	assert.Equal(t, before, got.Tools)
}

func TestNothingIsSwitchedThatCannotBeRecorded(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	s, err := schedules.CreateSchedule(ctx, "one", "toolful", nil, "", true, false, false, nil)
	require.NoError(t, err)
	_, err = store.Set(ctx, s.ID, []string{"scale"}, nil, nil)
	require.NoError(t, err)

	full := errors.New("the log is full")
	_, err = store.Set(ctx, s.ID, []string{"restart"}, nil, nil, func(context.Context, pgx.Tx, Change) error { return full })
	require.ErrorIs(t, err, full)
	got, err := store.Get(ctx, s.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"scale"}, got.Tools)
}

func TestTooManyNamesStopToolsRatherThanDropARule(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	s, err := schedules.CreateSchedule(ctx, "name 1", "toolful", nil, "", true, false, false, nil)
	require.NoError(t, err)
	_, err = store.Set(ctx, s.ID, []string{"scale"}, nil, nil)
	require.NoError(t, err)
	for i := 2; i <= maxNames+10; i++ {
		name := fmt.Sprint("name ", i)
		_, err := db.Exec(ctx, `UPDATE ingestion_schedules SET name = $2 WHERE id = $1`, s.ID, name)
		require.NoError(t, err)
		on, err := store.ToolOn(ctx, name, "scale")
		require.NoError(t, err)
		require.Equal(t, i <= maxNames, on, name)
	}
	got, err := store.Get(ctx, s.ID)
	require.NoError(t, err)
	require.Len(t, got.Names, maxNames+1)
	assert.Equal(t, "name 1", got.Names[0])
	require.ErrorIs(t, got.CheckNames(), ErrNotEligible)

	for _, tools := range [][]string{nil, {"scale"}} {
		got, err = store.Set(ctx, s.ID, tools, nil, nil)
		require.NoError(t, err)
	}
	require.NoError(t, got.CheckNames())
}

func TestEligible(t *testing.T) {
	owner := "someone"
	for name, tc := range map[string]struct {
		schedule runs.Schedule
		reason   string
	}{
		"stored credentials":           {runs.Schedule{PluginID: "toolful", Config: map[string]any{"password": "x"}}, ""},
		"served elsewhere":             {runs.Schedule{PluginID: "toolful", ServedByType: &owner, ServedByID: &owner}, "a runner of your own"},
		"a connection":                 {runs.Schedule{PluginID: "github", Config: map[string]any{"connection": "grant"}}, ""},
		"a connection by another case": {runs.Schedule{PluginID: "github", Config: map[string]any{"Connection": "grant", "token": ""}}, ""},
		"a token beside a connection":  {runs.Schedule{PluginID: "github", Config: map[string]any{"connection": "grant", "token": "t"}}, ""},
		"Marmot's identity":            {runs.Schedule{PluginID: "toolful", Config: map[string]any{"audience": "sts.amazonaws.com"}}, ""},
		"an identity for no one":       {runs.Schedule{PluginID: "toolful", Config: map[string]any{"audience": "https://user:pw@elsewhere.example"}}, "Marmot's own identity"},
		"an identity alone":            {runs.Schedule{PluginID: "bearer", Config: map[string]any{"audience": "x", "host": "https://a.example", "client_id": "c", "api_key": ""}}, ""},
		"a token alone":                {runs.Schedule{PluginID: "bearer", Config: map[string]any{"host": "https://a.example", "api_key": "s3cret-value"}}, ""},
		"an identity and a token":      {runs.Schedule{PluginID: "bearer", Config: map[string]any{"audience": "x", "host": "https://a.example", "api_key": "s3cret-value"}}, "a setting of another sign-in, api_key,"},
		"a community plugin":           {runs.Schedule{PluginID: "alice/thing"}, "community plugins"},
		"no tools":                     {runs.Schedule{PluginID: "toolless"}, "has no tools"},
		"not installed":                {runs.Schedule{PluginID: "absent"}, "not installed"},
		"built in":                     {runs.Schedule{PluginID: "builtin"}, "cannot run outside the server"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := Eligible(&tc.schedule)
			if tc.reason == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrNotEligible)
			assert.Contains(t, err.Error(), tc.reason)
			assert.NotContains(t, err.Error(), "s3cret-value")
		})
	}
}

func TestARefusedPluginSaysWhy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "marmot-plugin-refused")
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o700)) //nolint:gosec // G306: a binary
	require.NoError(t, os.Chmod(path, 0o777))                  //nolint:gosec // G302: the fault under test
	plugin.LoadBinary(path)
	_, _, err := Eligible(&runs.Schedule{PluginID: "refused"})
	require.ErrorIs(t, err, ErrNotEligible)
	assert.Contains(t, err.Error(), "marmot-plugin-refused is world-writable")
	assert.NotContains(t, err.Error(), dir)
	assert.NotContains(t, err.Error(), "not installed")

	plugin.GetRegistry().RemoveCore("refused")
	_, _, err = Eligible(&runs.Schedule{PluginID: "refused"})
	require.ErrorContains(t, err, "its plugin refused is not installed")
}

// Watching for events lasts and a token of Marmot's identity does not, so such a pipeline has tools and no events.
func TestEventsNeedASignInThatLasts(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	ids := map[string]any{"tenant_id": "6f1c7a5e-2d4b-4c8e-9a3f-1b2c3d4e5f60", "client_id": "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}
	withSecret := maps.Clone(ids)
	withSecret["client_secret"] = "s3cret-value"
	for name, tc := range map[string]struct {
		plugin  string
		config  map[string]any
		watches bool
	}{
		"stored password": {"toolful", map[string]any{"password": "x"}, true},
		"an audience":     {"toolful", map[string]any{"audience": "sts.amazonaws.com"}, false},
		"a cloud's app":   {"azure", ids, false},
		"an app's secret": {"azure", withSecret, true},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := schedules.CreateSchedule(ctx, name, tc.plugin, tc.config, "", true, false, false, nil)
			require.NoError(t, err)
			_, err = store.Set(ctx, s.ID, []string{"scale"}, nil, nil)
			require.NoError(t, err)
			got, err := store.Set(ctx, s.ID, []string{"scale"}, map[string]Trigger{"unhealthy": {Params: map[string]any{"minutes": 5}}}, nil)
			if tc.watches {
				require.NoError(t, err)
				assert.Len(t, got.Triggers, 1)
				return
			}
			require.ErrorIs(t, err, ErrNotEligible)
			assert.Equal(t, "events cannot be switched on for this pipeline: it signs in with Marmot's own identity, which lasts 5 minutes, and watching needs a sign-in that lasts; use a stored credential to watch for events", err.Error())
			got, err = store.Get(ctx, s.ID)
			require.NoError(t, err)
			assert.Equal(t, []string{"scale"}, got.Tools)
			assert.Empty(t, got.Triggers)
		})
	}
}

func TestAConnectionReadsAndDoesNotChangeOrWatch(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	s, err := schedules.CreateSchedule(ctx, "gh", "github", map[string]any{"owner": "acme", "connection": "grant"}, "", true, false, false, nil)
	require.NoError(t, err)
	on, err := store.SetReads(ctx, s.ID, []string{"logs"}, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"logs"}, on.Tools)

	_, err = store.Set(ctx, s.ID, []string{"logs", "scale"}, nil, nil)
	require.ErrorIs(t, err, ErrNotEligible)
	assert.Contains(t, err.Error(), "connection")
	assert.NotContains(t, err.Error(), "grant")
	_, err = store.Set(ctx, s.ID, []string{"logs"}, map[string]Trigger{"unhealthy": {Params: map[string]any{"minutes": 5}}}, nil)
	require.ErrorIs(t, err, ErrNotEligible)
	assert.Contains(t, err.Error(), "events cannot be switched on")

	// One switched on while the pipeline had a token of its own is not on once it is connected.
	_, err = db.Exec(ctx, `UPDATE pipeline_tools SET tools = '{logs,scale}'`)
	require.NoError(t, err)
	for tool, want := range map[string]bool{"logs": true, "scale": false} {
		got, err := store.ToolOn(ctx, "gh", tool)
		require.NoError(t, err)
		assert.Equal(t, want, got, tool)
	}
	// Nobody but the GitHub plugin itself.
	require.ErrorContains(t, EligibleConfig("alice/github", map[string]any{"connection": "grant"}), "community plugins")
}

func TestPrivateRepositoriesAreReadOnlyOnceChosen(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	store := NewStore(db, schedules)
	config := map[string]any{"owner": "acme", "connection": "grant"}
	s, err := schedules.CreateSchedule(ctx, "gh", "github", config, "", true, false, false, nil)
	require.NoError(t, err)
	save := func(repos []int64, tools ...string) ([]int64, error) {
		got, err := store.Save(ctx, s.ID, Selection{Tools: tools, PrivateRepos: repos, ReadsOnly: true}, nil)
		if err != nil {
			return nil, err
		}
		stored, err := store.Get(ctx, s.ID)
		require.NoError(t, err)
		assert.Equal(t, got.PrivateRepos, stored.PrivateRepos)
		return got.PrivateRepos, nil
	}
	chosen, err := save(nil, "logs")
	require.NoError(t, err)
	assert.Empty(t, chosen, "none until somebody chooses")
	chosen, err = save([]int64{11, 10, 11}, "logs")
	require.NoError(t, err)
	assert.Equal(t, []int64{10, 11}, chosen)
	chosen, err = save(nil, "logs", "status")
	require.NoError(t, err)
	assert.Equal(t, []int64{10, 11}, chosen, "not said, so left as it was")
	config["connection"] = "another"
	_, err = schedules.UpdateSchedule(ctx, s.ID, "gh", "github", config, "", true, false, false)
	require.NoError(t, err)
	chosen, err = save(nil, "logs")
	require.NoError(t, err)
	assert.Equal(t, []int64{10, 11}, chosen, "connecting again adds none")
	many := make([]int64, maxRepos+1)
	for i := range many {
		many[i] = int64(i + 1)
	}
	for _, wrong := range [][]int64{{0}, {-1, 5}, many} {
		_, err = save(wrong, "logs")
		require.ErrorIs(t, err, ErrInvalid)
	}
	chosen, err = save([]int64{}, "logs")
	require.NoError(t, err)
	assert.Empty(t, chosen)
}
