package runs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// latest gives the job of the last run, as the pages read it, with the ID its removal goes by.
func (p *boardPipeline) latest(t *testing.T) *JobRun {
	t.Helper()
	all, _, err := p.svc.ListJobRuns(t.Context(), &p.id, nil, 1, 0)
	require.NoError(t, err)
	require.NotEmpty(t, all)
	require.NotNil(t, all[0].PluginRunID)
	return all[0]
}

func (p *boardPipeline) statuses(t *testing.T, runID string) map[string]string {
	t.Helper()
	entities, _, err := p.service.ListRunEntities(t.Context(), runID, "asset", "", 100, 0)
	require.NoError(t, err)
	out := map[string]string{}
	for _, e := range entities {
		out[e.EntityMRN] = e.Status
	}
	return out
}

func TestOnePressRemovesWhatTheWarningCounted(t *testing.T) {
	for name, c := range map[string]struct {
		readInFull bool
		without    []string
		types      []plugin.MissingType
		gone       []string
		still      []string
	}{
		"every card":                       {true, []string{"card"}, []plugin.MissingType{{Type: "card", Count: 3}}, []string{"card c1", "card c2", "card c3"}, nil},
		"boards with the cards still left": {true, []string{"board", "card c3"}, []plugin.MissingType{{Type: "board", Count: 2}, {Type: "card", Count: 1}}, []string{"board plan", "board ship", "card c3"}, nil},
		// The cards are missing from boards that came empty, which another warning tells.
		"people, while boards came empty": {false, []string{"card", "person"}, []plugin.MissingType{{Type: "person", Count: 2}}, []string{"person ana", "person ben"}, []string{"so Marmot kept the 3 assets it had from there"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newBoardPipeline(t, c.readInFull, map[string]any{"token": "t"})
			p.run(t, boardsWithout())
			before := map[string]string{}
			for _, thing := range c.gone {
				before[thing] = p.byMRN(t, boardMRN(thing)).ID
			}
			p.run(t, boardsWithout(c.without...))
			warned := p.latest(t)
			require.NotNil(t, warned.Missing)
			assert.Equal(t, c.types, warned.Missing.Types)
			assert.Contains(t, warned.Warnings[warned.Missing.Warning], "marmot runs remove-missing "+*warned.PluginRunID)
			assert.Empty(t, p.gone(t))
			for _, thing := range c.gone {
				assert.Equal(t, StatusKept, p.statuses(t, *warned.PluginRunID)[boardMRN(thing)])
			}

			removed, err := p.service.RemoveMissing(t.Context(), *warned.PluginRunID, "ana")
			require.NoError(t, err)
			assert.Equal(t, len(c.gone), removed.AssetsDeleted)
			assert.Equal(t, c.gone, p.gone(t))
			for _, thing := range c.gone {
				assert.Equal(t, StatusDeleted, p.statuses(t, *warned.PluginRunID)[boardMRN(thing)])
			}
			settled := p.latest(t)
			require.NotNil(t, settled.Missing)
			assert.Equal(t, "ana", settled.Missing.RemovedBy)
			assert.NotNil(t, settled.Missing.RemovedAt)
			assert.Equal(t, c.types, settled.Missing.Types)
			assert.Equal(t, -1, settled.Missing.Warning)
			require.Len(t, settled.Warnings, len(c.still))
			assert.Equal(t, len(c.still) > 0, settled.FoundNothing)

			again, err := p.service.RemoveMissing(t.Context(), *warned.PluginRunID, "ben")
			require.NoError(t, err)
			assert.Zero(t, again.AssetsDeleted)
			assert.Equal(t, "ana", again.Missing.RemovedBy)

			next := p.run(t, boardsWithout(c.without...))
			require.Len(t, next, len(c.still))
			for i, w := range c.still {
				assert.Contains(t, next[i], w)
			}
			assert.Equal(t, c.gone, p.gone(t))
			assert.Nil(t, p.latest(t).Missing)

			p.run(t, boardsWithout())
			assert.Empty(t, p.gone(t))
			for thing, id := range before {
				assert.Equal(t, id, p.byMRN(t, boardMRN(thing)).ID, "%s is back as it was", thing)
			}
		})
	}
}

func TestNothingIsRemovedOnceALaterRunLooked(t *testing.T) {
	kept := func(t *testing.T) (*boardPipeline, string) {
		t.Parallel()
		p := newBoardPipeline(t, true, map[string]any{"token": "t"})
		p.run(t, boardsWithout())
		p.run(t, boardsWithout("card"))
		return p, *p.latest(t).PluginRunID
	}
	refused := func(t *testing.T, p *boardPipeline, id string) {
		t.Helper()
		_, err := p.service.RemoveMissing(t.Context(), id, "ana")
		require.ErrorIs(t, err, ErrNotLatest)
		assert.Empty(t, p.gone(t))
		run, err := p.service.GetRun(t.Context(), id)
		require.NoError(t, err)
		assert.Nil(t, run.Summary.Missing.RemovedAt)
	}
	t.Run("and found them", func(t *testing.T) {
		p, id := kept(t)
		p.run(t, boardsWithout())
		refused(t, p, id)
	})
	t.Run("and did not find them either", func(t *testing.T) {
		p, id := kept(t)
		p.run(t, boardsWithout("card"))
		refused(t, p, id)
		_, err := p.service.RemoveMissing(t.Context(), *p.latest(t).PluginRunID, "ana")
		require.NoError(t, err)
		assert.Equal(t, []string{"card c1", "card c2", "card c3"}, p.gone(t))
	})
	t.Run("and is still going", func(t *testing.T) {
		p, id := kept(t)
		run, err := p.service.StartRunAs(t.Context(), "boards", p.plugin, "scheduler", "schedule:"+p.id, plugin.RawPluginConfig{})
		require.NoError(t, err)
		refused(t, p, id)
		require.NoError(t, p.service.CompleteRun(t.Context(), run.RunID, plugin.StatusFailed, nil, "no answer"))
		_, err = p.service.RemoveMissing(t.Context(), id, "ana")
		require.NoError(t, err, "a run that failed before it wrote found nothing")
		assert.Equal(t, []string{"card c1", "card c2", "card c3"}, p.gone(t))
	})
	t.Run("and found one before it failed", func(t *testing.T) {
		p, id := kept(t)
		run, err := p.service.StartRunAs(t.Context(), "boards", p.plugin, "scheduler", "schedule:"+p.id, plugin.RawPluginConfig{})
		require.NoError(t, err)
		name, m := "c1", boardMRN("card c1")
		_, err = p.service.ProcessAssets(ReadInFull(t.Context()), run.RunID, []CreateAssetInput{{Name: name, Type: "card", Providers: []string{"Proxmox"}, MRN: &m}}, "boards", p.plugin)
		require.NoError(t, err)
		require.NoError(t, p.service.CompleteRun(t.Context(), run.RunID, plugin.StatusFailed, nil, "cut short"))
		var left []string
		for _, thing := range p.gone(t) {
			left = append(left, thing)
		}
		_, err = p.service.RemoveMissing(t.Context(), id, "ana")
		require.ErrorIs(t, err, ErrNotLatest)
		assert.ElementsMatch(t, left, p.gone(t))
	})
}

func TestWhatNoRunKeptCannotBeRemoved(t *testing.T) {
	t.Parallel()
	p := newBoardPipeline(t, true, map[string]any{"token": "t"})
	p.run(t, boardsWithout())
	_, err := p.service.RemoveMissing(t.Context(), *p.latest(t).PluginRunID, "ana")
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = p.service.RemoveMissing(t.Context(), "6f1c1d2e-8a5b-4c3d-9e7f-0a1b2c3d4e5f", "ana")
	require.ErrorIs(t, err, ErrNotFound)
	assert.Empty(t, p.gone(t))
}

// A client sends the summary of its own run, so what it says is missing counts for nothing.
func TestWhatIsMissingIsReadFromTheRecord(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	run, err := e.service.StartRunAs(t.Context(), "mine", "files", "ana", "user:ana", plugin.RawPluginConfig{})
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{Missing: &plugin.MissingAssets{Types: []plugin.MissingType{{Type: "table", Count: 9}}}}, ""))
	got, err := e.service.GetByRunID(t.Context(), run.RunID)
	require.NoError(t, err)
	assert.Nil(t, got.Summary.Missing)
}

// Another pipeline describes one of the cards, so only what this one said of it goes, and no later run brings the warning back.
func TestWhatAnotherPipelineDescribesStays(t *testing.T) {
	t.Parallel()
	p := newBoardPipeline(t, true, map[string]any{"token": "t"})
	p.run(t, boardsWithout())
	name, m := "c1", boardMRN("card c1")
	other, err := p.service.StartRunAs(t.Context(), "other", "files", "ana", "user:ana", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = p.service.ProcessAssets(t.Context(), other.RunID, []CreateAssetInput{{Name: name, Type: "card", Providers: []string{"Proxmox"}, MRN: &m}}, "other", "files")
	require.NoError(t, err)
	require.NoError(t, p.service.CompleteRun(t.Context(), other.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))

	p.run(t, boardsWithout("card"))
	removed, err := p.service.RemoveMissing(t.Context(), *p.latest(t).PluginRunID, "ana")
	require.NoError(t, err)
	assert.Equal(t, 2, removed.AssetsDeleted)
	assert.Equal(t, []string{"card c2", "card c3"}, p.gone(t))
	contributions, err := p.assets.Contributions(context.Background(), p.byMRN(t, m).ID)
	require.NoError(t, err)
	for _, c := range contributions {
		assert.False(t, strings.HasPrefix(c.Writer, writerPrefix("boards")), c.Writer)
	}
	assert.Empty(t, p.run(t, boardsWithout("card")))
}

// Someone wrote on a card, so it is treated as in any other removal, and the answer says so.
func TestAPressKeepsWhatARemovalKeeps(t *testing.T) {
	t.Parallel()
	p := newBoardPipeline(t, true, map[string]any{"token": "t"})
	p.run(t, boardsWithout())
	words := "Ask Ben first"
	card := p.byMRN(t, boardMRN("card c1"))
	_, err := p.assets.Update(t.Context(), card.ID, asset.UpdateInput{UserDescription: &words})
	require.NoError(t, err)
	p.run(t, boardsWithout("card"))
	removed, err := p.service.RemoveMissing(t.Context(), *p.latest(t).PluginRunID, "ana")
	require.NoError(t, err)

	q := newBoardPipeline(t, true, map[string]any{"token": "t"})
	q.run(t, boardsWithout())
	other := q.byMRN(t, boardMRN("card c1"))
	_, err = q.assets.Update(t.Context(), other.ID, asset.UpdateInput{UserDescription: &words})
	require.NoError(t, err)
	usual := q.run(t, boardsWithout("card c1", "card c2"))
	assert.Equal(t, q.has(t, boardMRN("card c1")), p.has(t, boardMRN("card c1")))
	swap := func(ws []string) string {
		return strings.NewReplacer(card.ID, "ID", other.ID, "ID").Replace(fmt.Sprint(ws))
	}
	assert.Equal(t, swap(usual), swap(removed.Warnings))
	assert.Equal(t, removed.Warnings, p.latest(t).Warnings)
}
