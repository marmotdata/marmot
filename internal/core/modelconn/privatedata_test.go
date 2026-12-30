package modelconn

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/pkg/config"
)

var held = []sensitivity.Class{sensitivity.UntracedText, sensitivity.Unknown, sensitivity.Sensitive}

func TestTheStricterOfTheRuleAndTheModelWins(t *testing.T) {
	places := []Location{LocationLocal, LocationPrivate, LocationExternal, ""}
	near := map[Location]bool{LocationLocal: true, LocationPrivate: true}
	for _, l := range places {
		for allowed, want := range map[string]map[PrivateData]bool{
			AllowedPerModel:     {"": near[l], PrivateDataAllowed: true, PrivateDataWithheld: false, "odd": false},
			AllowedLocalPrivate: {"": near[l], PrivateDataAllowed: near[l], PrivateDataWithheld: false, "odd": false},
			AllowedLocal:        {"": l == LocationLocal, PrivateDataAllowed: l == LocationLocal, PrivateDataWithheld: false, "odd": false},
			AllowedAny:          {"": true, PrivateDataAllowed: true, PrivateDataWithheld: false, "odd": false},
			"odd":               {"": false, PrivateDataAllowed: false, PrivateDataWithheld: false},
		} {
			for private, may := range want {
				c := Connection{Location: l, PrivateData: private}
				for _, class := range held {
					assert.Equal(t, may, SensitiveData{Allowed: allowed, Untraced: UntracedSensitive}.Permits(c, sensitivity.Held{Class: class}), "%s, %+v, %s", allowed, c, class)
				}
				assert.True(t, SensitiveData{Allowed: allowed}.Permits(c, sensitivity.Held{Class: sensitivity.Clean}))
				untraced := SensitiveData{Allowed: allowed, Untraced: UntracedAllowed}.Permits(c, sensitivity.Held{Class: sensitivity.UntracedText})
				assert.Equal(t, private == "" || private == PrivateDataAllowed, untraced, "allowing untraced text opens every model but those it is withheld from: %s, %+v", allowed, c)
			}
		}
	}
}

func TestThePrivateDataOfAConnection(t *testing.T) {
	s := newService(t, false)
	ctx := t.Context()
	say := func(p PrivateData) *PrivateData { return &p }
	in := ollamaInput("Hosted")
	in.BaseURL, in.Location = "https://api.example.com/v1", LocationExternal
	c, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)
	assert.Empty(t, c.PrivateData, "nobody said")

	in.PrivateData = say("everything")
	_, err = s.Update(ctx, c.ID, in)
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, "private_data", verr.Field)

	for name, tc := range map[string]struct {
		stored PrivateData
		change func(*Input)
		want   PrivateData
	}{
		"allowed, renamed":                     {PrivateDataAllowed, func(in *Input) { in.Name = "Other" }, PrivateDataAllowed},
		"allowed, another address":             {PrivateDataAllowed, func(in *Input) { in.BaseURL = "https://api.example.org/v1" }, ""},
		"allowed, another protocol":            {PrivateDataAllowed, func(in *Input) { in.Protocol = ProtocolAnthropic }, ""},
		"withheld, another address":            {PrivateDataWithheld, func(in *Input) { in.BaseURL = "https://api.example.org/v1" }, PrivateDataWithheld},
		"allowed again for the other address":  {PrivateDataAllowed, func(in *Input) { in.BaseURL, in.PrivateData = "https://api.example.org/v1", say(PrivateDataAllowed) }, PrivateDataAllowed},
		"withheld for the other address":       {PrivateDataAllowed, func(in *Input) { in.BaseURL, in.PrivateData = "https://api.example.org/v1", say(PrivateDataWithheld) }, PrivateDataWithheld},
		"taken back":                           {PrivateDataAllowed, func(in *Input) { in.PrivateData = say("") }, ""},
		"nothing said before, another address": {"", func(in *Input) { in.BaseURL = "https://api.example.org/v1" }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			in := ollamaInput("Hosted")
			in.BaseURL, in.Location, in.PrivateData = "https://api.example.com/v1", LocationExternal, say(tc.stored)
			before, err := s.Update(ctx, c.ID, in)
			require.NoError(t, err)
			require.Equal(t, tc.stored, before.PrivateData)
			in.PrivateData = nil
			tc.change(&in)
			after, err := s.Update(ctx, c.ID, in)
			require.NoError(t, err)
			assert.Equal(t, tc.want, after.PrivateData)
			got, err := s.Get(ctx, c.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.PrivateData)
		})
	}
}

func TestTheRulePerModelIsStoredAsTheReleaseBeforeReadsIt(t *testing.T) {
	s := newService(t, false)
	st, err := s.SetSensitiveData(t.Context(), SensitiveData{Allowed: AllowedPerModel, Untraced: UntracedSensitive}, "")
	require.NoError(t, err)
	assert.Equal(t, AllowedPerModel, st.Allowed)
	assert.True(t, st.Chosen)
	var stored SensitiveData
	_, err = s.settings.Get(t.Context(), SensitiveDataKey, &stored)
	require.NoError(t, err)
	assert.Empty(t, stored.Allowed)
}

func TestTheConfigurationSaysWhatAModelMayHave(t *testing.T) {
	hosted := configuredAt("Hosted", LocationExternal)
	hosted.PrivateData = " allowed "
	s := newService(t, false)
	use(t, s, modelsConfig(hosted))
	assert.True(t, s.MayHave(t.Context(), "config:hosted", sensitivity.Held{Class: sensitivity.Sensitive}))

	hosted.PrivateData = "some"
	_, err := FromConfig(modelsConfig(hosted))
	require.ErrorContains(t, err, "private_data")

	near := configuredAt("NAS", LocationLocal)
	near.PrivateData = string(PrivateDataWithheld)
	cfg := modelsConfig(near)
	cfg.SensitiveData = config.SensitiveDataConfig{Allowed: AllowedAny, ContinueOn: "NAS"}
	_, err = FromConfig(cfg)
	require.ErrorContains(t, err, "continue_on")
}

// Ticked and unticked, for the model a run starts on, the one that plans, the one to fall back to and the one to go on with.
func TestEveryModelOfARunIsHeldToItsOwnChoice(t *testing.T) {
	at := func(name string, p PrivateData) Connection {
		c := member(name, LocationExternal)
		c.PrivateData = p
		return c
	}
	for _, p := range []PrivateData{"", PrivateDataAllowed, PrivateDataWithheld} {
		may := p == PrivateDataAllowed
		t.Run(fmt.Sprintf("the run's own, %q", p), func(t *testing.T) {
			for _, use := range []Use{UseChat, UseAgent, UseDraft} {
				f := newFleet(t, "", at("run", p))
				_, err := f.run(t, func(o *Opening) { o.Use, o.Scope = use, "s" }).Send(t.Context(), piece(canary, sensitivity.Untraced), nil)
				assert.Equal(t, may, err == nil, "%s: %v", use, err)
				assert.Equal(t, may, len(f.models["run"].Find(canary)) > 0)
			}
		})
		t.Run(fmt.Sprintf("the planning one, %q", p), func(t *testing.T) {
			f := newFleet(t, "", member("run", LocationLocal), at("plan", p))
			s := f.run(t, func(o *Opening) { o.Planning = "plan" })
			_, err := s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
			require.NoError(t, err)
			again, err := s.Planning(t.Context())
			require.NoError(t, err)
			assert.Equal(t, may, again)
		})
		t.Run(fmt.Sprintf("the fallback, %q", p), func(t *testing.T) {
			f := newFleet(t, "", member("run", LocationLocal), at("spare", p))
			f.models["run"].Answer = func(llmtest.Request) (*llm.Reply, error) { return nil, broken(503) }
			_, err := f.run(t, func(o *Opening) { o.Fallback = "spare" }).Send(t.Context(), piece(canary, sensitivity.Rows), nil)
			assert.Equal(t, may, err == nil, "%v", err)
			assert.Equal(t, may, len(f.models["spare"].Find(canary)) > 0)
		})
		t.Run(fmt.Sprintf("the one to go on with, %q", p), func(t *testing.T) {
			f := newFleet(t, `{"continue_on":"next"}`, at("run", PrivateDataWithheld), at("next", p))
			_, err := f.run(t, nil).Send(t.Context(), piece(canary, sensitivity.Rows), nil)
			assert.Equal(t, may, err == nil, "%v", err)
			assert.Equal(t, may, len(f.models["next"].Find(canary)) > 0)
			f.noCanaryAt(t, "run")
		})
	}
}

// What a run holds may never reach a model that was told not to have it while the run was open, or one it is forbidden for again afterwards.
func TestAModelKeptFromWhileARunIsOpenStaysSo(t *testing.T) {
	c := member("run", LocationExternal)
	c.PrivateData = PrivateDataAllowed
	f := newFleet(t, "", c)
	s := f.run(t, nil)
	_, err := s.Send(t.Context(), piece("Hello.", sensitivity.Marmot), nil)
	require.NoError(t, err)
	put := func(p PrivateData) {
		f.svc.mu.Lock()
		defer f.svc.mu.Unlock()
		f.svc.provided[0].Connection.PrivateData = p
	}
	for _, p := range []PrivateData{PrivateDataWithheld, PrivateDataAllowed} {
		put(p)
		_, err = s.Send(t.Context(), piece(canary, sensitivity.Rows), nil)
		require.ErrorIs(t, err, ErrSensitiveData, "%s", p)
		assert.Contains(t, ExplainRefusal(err, true), "untick Don't send private data to this model")
	}
	f.noCanaryAt(t, "run")
}

// What Marmot found of a model before any choice of its own is as it was.
func TestAModelNobodySaidAnythingOfGoesByItsLocation(t *testing.T) {
	for l, may := range map[Location]bool{LocationLocal: true, LocationPrivate: true, LocationExternal: false, "": false} {
		f := newFleet(t, "", member("run", l))
		_, err := f.run(t, nil).Send(t.Context(), piece(canary, sensitivity.Rows), nil)
		assert.Equal(t, may, err == nil, l)
		assert.Equal(t, may, len(f.models["run"].Find(canary)) > 0, l)
	}
}
