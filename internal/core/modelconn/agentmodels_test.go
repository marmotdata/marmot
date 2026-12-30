package modelconn

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func TestWhatAnAgentCouldUse(t *testing.T) {
	f := newFleet(t, `{"continue_on":"safe"}`, member("run", LocationExternal), priced(member("plan", LocationExternal), 1, 1), member("back", LocationLocal), member("safe", LocationLocal))
	ids := func(m AgentModels) []string {
		out := []string{}
		for _, c := range []*Connection{&m.Run, m.Planning, m.Fallback, m.ContinueOn} {
			if c == nil {
				out = append(out, "")
				continue
			}
			out = append(out, c.ID)
		}
		return out
	}
	m, err := f.svc.ForAgent(t.Context(), "run", "plan", "back")
	require.NoError(t, err)
	assert.Equal(t, []string{"run", "plan", "back", "safe"}, ids(m))
	unpriced := []string{}
	for _, c := range m.Unpriced() {
		unpriced = append(unpriced, c.ID)
	}
	assert.Equal(t, []string{"run", "back", "safe"}, unpriced)

	m, err = f.svc.ForAgent(t.Context(), "back", "", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"back", "", "", ""}, ids(m), "one that may have everything never goes on elsewhere")

	f.settings.values[SettingsKey] = `{"chat_model_id":"run","tasks_model_id":"back","planning_model_id":"plan"}`
	m, err = f.svc.ForAgent(t.Context(), "", "", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"back", "plan", "", "safe"}, ids(m), "the defaults")
	f.settings.values[SettingsKey] = `{"planning_model_id":"gone"}`
	m, err = f.svc.ForAgent(t.Context(), "run", "", "")
	require.NoError(t, err)
	assert.Nil(t, m.Planning)

	for slot, named := range map[Slot][3]string{SlotRun: {"gone", "", ""}, SlotPlanning: {"run", "gone", ""}, SlotFallback: {"run", "", "gone"}} {
		_, err := f.svc.ForAgent(t.Context(), named[0], named[1], named[2])
		var gone *SlotError
		require.ErrorAs(t, err, &gone)
		assert.Equal(t, slot, gone.Slot)
	}
}

func TestWhetherAModelMayHaveSomething(t *testing.T) {
	f := newFleet(t, "", member("outside", LocationExternal), member("inside", LocationLocal), member("unsaid", ""))
	sensitive := sensitivity.Held{Class: sensitivity.Sensitive}
	assert.True(t, f.svc.MayHave(t.Context(), "outside", sensitivity.Held{Class: sensitivity.Clean}))
	assert.True(t, f.svc.MayHave(t.Context(), "inside", sensitive))
	for _, id := range []string{"outside", "unsaid", "gone"} {
		assert.False(t, f.svc.MayHave(t.Context(), id, sensitive), id)
		assert.False(t, f.svc.MayHave(t.Context(), id, sensitivity.Held{}), "%s: what nobody recorded", id)
	}
	f.settings.err = errors.New("down")
	assert.False(t, f.svc.MayHave(t.Context(), "inside", sensitive), "a rule that cannot be read")
}

func TestWhetherAChatMayGoOnWithSomething(t *testing.T) {
	sensitive := sensitivity.Held{Class: sensitivity.Sensitive}
	for name, c := range map[string]struct {
		behind string
		may    bool
	}{"nothing": {"", false}, "a local model": {"inside", true}, "another that may not have it": {"far", false}, "itself": {"outside", false}, "one that is gone": {"gone", false}} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, `{"continue_on":"`+c.behind+`"}`, member("outside", LocationExternal), member("far", LocationExternal), member("inside", LocationLocal))
			assert.Equal(t, c.may, f.svc.MayGoOn(t.Context(), "outside", sensitive))
			assert.True(t, f.svc.MayGoOn(t.Context(), "outside", sensitivity.Held{Class: sensitivity.Clean}))
			assert.True(t, f.svc.MayGoOn(t.Context(), "inside", sensitive))
			f.settings.err = errors.New("down")
			assert.False(t, f.svc.MayGoOn(t.Context(), "outside", sensitive), "a rule that cannot be read")
		})
	}
}

func TestWhichModelsStopAtSomething(t *testing.T) {
	s := newService(t, false)
	ctx := t.Context()
	untraced := sensitivity.Held{Class: sensitivity.UntracedText}
	from := func(h sensitivity.Held) Withheld {
		t.Helper()
		held, err := s.WithheldFrom(ctx, h)
		require.NoError(t, err)
		return held
	}
	in := ollamaInput("Outside")
	in.Location = LocationExternal
	outside, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)
	held := from(untraced)
	assert.Equal(t, []string{outside.ID}, held.IDs)
	require.NotNil(t, held.Agents, "agents run on the only model")
	assert.Equal(t, "Outside", held.Agents.Name)
	assert.False(t, held.Fixed)

	in.Name, in.Location = "Inside", LocationLocal
	_, err = s.Create(ctx, in, "admin")
	require.NoError(t, err)
	assert.Equal(t, []string{outside.ID}, from(untraced).IDs, "only the one outside")

	s.fixedRule = SensitiveData{Untraced: UntracedSensitive}
	assert.True(t, from(untraced).Fixed)
	assert.False(t, from(sensitivity.Held{Class: sensitivity.Sensitive}).Fixed, "that is another part of the rule")
	s.fixedRule = SensitiveData{Untraced: UntracedAllowed}
	assert.Empty(t, from(untraced).IDs)
}
