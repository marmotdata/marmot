package runs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
)

// boards is a source with two boards, plan with the cards c1 and c2 and ship with c3, a tag that sits in nothing and two people.
var boards = []string{"board plan", "board ship", "card c1", "card c2", "card c3", "tag urgent", "person ana", "person ben"}

var cardsIn = map[string]string{"card c1": "board plan", "card c2": "board plan", "card c3": "board ship"}

func boardMRN(thing string) string {
	kind, name, _ := strings.Cut(thing, " ")
	return labMRN(kind, name)
}

// boardsWithout is what a run finds when some things, or all of a kind, are missing.
func boardsWithout(gone ...string) *plugin.DiscoveryResult {
	r, sent := &plugin.DiscoveryResult{}, map[string]bool{}
	for _, thing := range boards {
		kind, name, _ := strings.Cut(thing, " ")
		if slices.Contains(gone, thing) || slices.Contains(gone, kind) {
			continue
		}
		m := boardMRN(thing)
		sent[thing] = true
		r.Assets = append(r.Assets, asset.Asset{Name: &name, Type: kind, Providers: []string{"Proxmox"}, MRN: &m})
	}
	for _, card := range []string{"card c1", "card c2", "card c3"} {
		if sent[card] && sent[cardsIn[card]] {
			r.Lineage = append(r.Lineage, lineage.LineageEdge{Source: boardMRN(cardsIn[card]), Target: boardMRN(card), Type: "CONTAINS"})
		}
	}
	return r
}

func closing(r *plugin.DiscoveryResult, things ...string) *plugin.DiscoveryResult {
	for _, thing := range things {
		kind, _, _ := strings.Cut(thing, " ")
		m := boardMRN(thing)
		r.Assets = append(r.Assets, asset.Asset{Type: kind, Providers: []string{"Proxmox"}, MRN: &m, AttachOnly: true})
	}
	return r
}

type boardPipeline struct {
	*notReadEnv
	source *recordedSource
	svc    *ScheduleService
	id     string
	plugin string
	runs   int
}

func newBoardPipeline(t *testing.T, readInFull bool, config map[string]any) *boardPipeline {
	t.Helper()
	p := &boardPipeline{notReadEnv: newNotReadEnv(t), source: &recordedSource{}, plugin: "test-kind-gone-" + strings.ToLower(strings.NewReplacer("/", "-", " ", "-", "_", "-", "'", "").Replace(t.Name()))}
	p.svc = NewScheduleService(NewSchedulePostgresRepository(p.pool))
	meta := pluginsdk.Meta{ID: p.plugin, Name: "Boards", ConfigSpec: []pluginsdk.ConfigField{
		{Name: "token", Type: pluginsdk.FieldTypePassword, Sensitive: true}, {Name: "user", Type: pluginsdk.FieldTypeString},
		{Name: "include_cards", Type: pluginsdk.FieldTypeBool, Default: true}, {Name: "projects", Type: pluginsdk.FieldTypeMultiselect}, {Name: "page_size", Type: pluginsdk.FieldTypeInt},
		{Name: "sign_in", Type: pluginsdk.FieldTypeString, Group: "Authentication"},
	}}
	if readInFull {
		meta.Features = []string{plugin.FeatureNotRead}
	}
	plugin.GetRegistry().Replace(meta, p.source)
	plugin.GetLoadState().MarkReady()
	s := NewScheduler(p.svc, p.service, nil, plugin.GetRegistry(), nil, &SchedulerConfig{DB: p.pool, SchedulerInterval: 50 * time.Millisecond})
	require.NoError(t, s.Start(context.WithoutCancel(t.Context())))
	t.Cleanup(s.Stop)
	schedule, err := p.svc.CreateSchedule(t.Context(), "boards", p.plugin, config, "0 2 * * *", true, false, false, nil)
	require.NoError(t, err)
	p.id = schedule.ID
	return p
}

// run puts one more scheduled run through and gives its warnings.
func (p *boardPipeline) run(t *testing.T, finds *plugin.DiscoveryResult) []string {
	t.Helper()
	p.source.result = finds
	p.runs++
	require.NoError(t, p.svc.UpdateScheduleNextRun(t.Context(), p.id, time.Now().Add(-time.Second)))
	var last *JobRun
	require.Eventually(t, func() bool {
		// The warnings are written with the plugin's run, which ends after the job.
		ended := 0
		if err := p.pool.QueryRow(t.Context(), `SELECT count(*) FROM runs WHERE pipeline_name = 'boards' AND status = 'completed'`).Scan(&ended); err != nil || ended < p.runs {
			return false
		}
		all, _, err := p.svc.ListJobRuns(t.Context(), &p.id, nil, 20, 0)
		if err != nil || len(all) < p.runs {
			return false
		}
		for _, r := range all {
			require.NotEqual(t, JobStatusFailed, r.Status, "%v", r.ErrorMessage)
			if r.Status != JobStatusSucceeded {
				return false
			}
			if last == nil || r.CreatedAt.After(last.CreatedAt) {
				last = r
			}
		}
		return true
	}, time.Minute, 20*time.Millisecond)
	return last.Warnings
}

func (p *boardPipeline) set(t *testing.T, config map[string]any) {
	t.Helper()
	_, err := p.svc.UpdateSchedule(t.Context(), p.id, "boards", p.plugin, config, "0 2 * * *", true, false, false)
	require.NoError(t, err)
}

func (p *boardPipeline) gone(t *testing.T) []string {
	t.Helper()
	out := []string{}
	for _, thing := range boards {
		if !p.has(t, boardMRN(thing)) {
			out = append(out, thing)
		}
	}
	return out
}

func (p *boardPipeline) deleteInMarmot(t *testing.T, things ...string) {
	t.Helper()
	for _, thing := range things {
		require.NoError(t, p.assets.Delete(t.Context(), p.byMRN(t, boardMRN(thing)).ID))
	}
}

func TestAKindThatIsMissingWholeIsKept(t *testing.T) {
	for name, c := range map[string]struct {
		finds *plugin.DiscoveryResult
		gone  []string
		warns string
	}{
		"every card":                        {boardsWithout("card"), nil, "This run found no cards. Marmot kept the 3 it knew."},
		"every person, who are in nothing":  {boardsWithout("person"), nil, "This run found no people. Marmot kept the 2 it knew."},
		"boards and cards":                  {boardsWithout("board", "card"), nil, "This run found no boards or cards. Marmot kept the 5 it knew."},
		"boards, while some cards are left": {boardsWithout("board", "card c3"), nil, "This run found no boards. Marmot kept the 2 it knew and 1 more that were in them."},
		"the only tag":                      {boardsWithout("tag"), []string{"tag urgent"}, ""},
		"every card but one":                {boardsWithout("card c1", "card c2"), []string{"card c1", "card c2"}, ""},
		"a board with its cards":            {boardsWithout("board plan", "card c1", "card c2"), []string{"board plan", "card c1", "card c2"}, ""},
		"a board and every card":            {boardsWithout("board plan", "card"), []string{"board plan", "card c1", "card c2", "card c3"}, ""},
		"every card, one named as closed":   {closing(boardsWithout("card"), "card c3"), []string{"card c3"}, "This run found no cards. Marmot kept the 2 it knew."},
		"boards closed with their cards":    {closing(boardsWithout("board", "card"), "board plan", "board ship"), []string{"board plan", "board ship", "card c1", "card c2", "card c3"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newBoardPipeline(t, true, map[string]any{"token": "t"})
			require.Empty(t, p.run(t, boardsWithout()))
			require.Empty(t, p.gone(t))
			ids := map[string]string{}
			for _, thing := range boards {
				ids[thing] = p.byMRN(t, boardMRN(thing)).ID
			}
			for range 3 {
				warnings := p.run(t, c.finds)
				assert.ElementsMatch(t, c.gone, p.gone(t))
				if c.warns == "" {
					assert.Empty(t, warnings)
					continue
				}
				require.Len(t, warnings, 1)
				assert.Contains(t, warnings[0], c.warns)
				assert.Contains(t, warnings[0], "marmot runs remove-missing ")
			}
			assert.Empty(t, p.run(t, boardsWithout()), "a good run says nothing")
			for _, thing := range boards {
				if !slices.Contains(c.gone, thing) {
					assert.Equal(t, ids[thing], p.byMRN(t, boardMRN(thing)).ID, "%s is the same asset", thing)
				}
			}
		})
	}
}

// The cards sit in boards that came empty, which one warning tells already; the people sit in nothing.
func TestAKindThatIsMissingWholeIsKeptForAPluginThatDoesNotNameWhatItCouldNotRead(t *testing.T) {
	p := newBoardPipeline(t, false, map[string]any{"token": "t"})
	p.run(t, boardsWithout())
	for range 2 {
		warnings := p.run(t, boardsWithout("card", "person"))
		assert.Empty(t, p.gone(t))
		require.Len(t, warnings, 2)
		assert.Contains(t, warnings[0], "This run found nothing in plan, ship. Marmot kept the 3 assets it knew from there. The login may be shut out of them.")
		assert.Contains(t, warnings[1], "This run found no people. Marmot kept the 2 it knew.")
	}
	p.run(t, boardsWithout("tag"))
	assert.Equal(t, []string{"tag urgent"}, p.gone(t))
}

func TestAPersonSaysThatAKindIsReallyGone(t *testing.T) {
	t.Run("by deleting the assets", func(t *testing.T) {
		t.Parallel()
		p := newBoardPipeline(t, true, map[string]any{"token": "t"})
		p.run(t, boardsWithout())
		p.run(t, boardsWithout("person", "card"))
		p.deleteInMarmot(t, "person ana", "person ben")
		warnings := p.run(t, boardsWithout("person", "card"))
		assert.Equal(t, []string{"person ana", "person ben"}, p.gone(t), "the word is about the people alone")
		require.Len(t, warnings, 1)
		assert.NotContains(t, warnings[0], "person")
	})
	for name, c := range map[string]struct {
		missing, deleted, gone []string
		warns                  string
	}{
		"not by deleting what held them":       {[]string{"card"}, []string{"board plan", "board ship"}, nil, "no cards. Marmot kept the 3 it knew."},
		"one of two groups, the holders":       {[]string{"board", "card"}, []string{"board plan", "board ship"}, []string{"board plan", "board ship"}, "no cards. Marmot kept the 3 it knew."},
		"one of two groups, what is in them":   {[]string{"board", "card"}, []string{"card c1", "card c2", "card c3"}, []string{"card c1", "card c2", "card c3"}, "no boards. Marmot kept the 2 it knew."},
		"one of two of a type":                 {[]string{"person"}, []string{"person ana"}, []string{"person ana"}, "no people. Marmot kept the 1 it knew."},
		"a holder and all but one of the rest": {[]string{"board", "card"}, []string{"board plan", "card c1", "card c2"}, []string{"board plan", "card c1", "card c2"}, "no boards or cards. Marmot kept the 2 it knew."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newBoardPipeline(t, true, map[string]any{"token": "t"})
			p.run(t, boardsWithout())
			p.run(t, boardsWithout(c.missing...))
			p.deleteInMarmot(t, c.deleted...)
			for range 3 {
				warnings := p.run(t, boardsWithout(c.missing...))
				assert.ElementsMatch(t, c.gone, p.gone(t), "a deletion says nothing of the others")
				require.Len(t, warnings, 1)
				assert.Contains(t, warnings[0], c.warns)
			}
		})
	}
}

func TestAChangedSettingRemovesAKind(t *testing.T) {
	for name, c := range map[string]struct {
		before, after map[string]any
		gone          []string
	}{
		"the kind switched off":  {map[string]any{}, map[string]any{"include_cards": false}, []string{"card c1", "card c2", "card c3"}},
		"another project":        {map[string]any{"projects": []any{"a"}}, map[string]any{"projects": []any{"b"}}, []string{"card c1", "card c2", "card c3"}},
		"another token":          {map[string]any{}, map[string]any{"token": "other"}, []string{}},
		"another user":           {map[string]any{"user": "ana"}, map[string]any{"user": "ben"}, []string{}},
		"another way to sign in": {map[string]any{"sign_in": "a"}, map[string]any{"sign_in": "b"}, []string{}},
		"a smaller page":         {map[string]any{"page_size": 100}, map[string]any{"page_size": 10}, []string{}},
		"a default filled in":    {map[string]any{}, map[string]any{"include_cards": true, "projects": []any{}}, []string{}},
		"a filter for one card":  {map[string]any{}, map[string]any{"filter": map[string]any{"exclude": []any{"^c1$"}}}, []string{"card c1"}},
		"a filter for the cards": {map[string]any{}, map[string]any{"filter": map[string]any{"exclude": []any{"^c[0-9]$"}}}, []string{"card c1", "card c2", "card c3"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			with := func(settings map[string]any) map[string]any {
				config := map[string]any{"token": "t"}
				for k, v := range settings {
					config[k] = v
				}
				return config
			}
			p := newBoardPipeline(t, true, with(c.before))
			p.run(t, boardsWithout())
			p.set(t, with(c.after))
			warnings := p.run(t, boardsWithout("card"))
			assert.Equal(t, c.gone, p.gone(t))
			assert.Equal(t, len(c.gone) == 3, len(warnings) == 0, "%v", warnings)
		})
	}
	t.Run("after it was kept", func(t *testing.T) {
		t.Parallel()
		p := newBoardPipeline(t, true, map[string]any{"token": "t"})
		p.run(t, boardsWithout())
		p.run(t, boardsWithout("card"))
		require.Empty(t, p.gone(t))
		p.set(t, map[string]any{"token": "t", "include_cards": false})
		p.run(t, boardsWithout("card"))
		assert.Equal(t, []string{"card c1", "card c2", "card c3"}, p.gone(t))
	})
}

// A run of the CLI for a plugin that the server hasn't loaded, whose settings it doesn't store.
func TestTheFingerprintTellsAChangedSetting(t *testing.T) {
	t.Parallel()
	spec := []pluginsdk.ConfigField{{Name: "token", Sensitive: true}, {Name: "include_tables", Type: pluginsdk.FieldTypeBool}}
	printed := func(config plugin.RawPluginConfig) plugin.RawPluginConfig {
		return plugin.RawPluginConfig{"host": "db", plugin.SettingsFingerprint: plugin.Fingerprint(config, spec)}
	}
	all, fewer := plugin.RawPluginConfig{"token": "a"}, plugin.RawPluginConfig{"token": "a", "include_tables": false}
	for name, c := range map[string]struct {
		before, after plugin.RawPluginConfig
		kept          bool
	}{
		"the same settings":    {printed(all), printed(plugin.RawPluginConfig{"token": "b"}), true},
		"a kind switched off":  {printed(all), printed(fewer), false},
		"none before":          {plugin.RawPluginConfig{"host": "db"}, printed(fewer), true},
		"a script, never any":  {nil, nil, true},
		"something else in it": {plugin.RawPluginConfig{plugin.SettingsFingerprint: "hunter2"}, printed(fewer), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newNotReadEnv(t)
			send := func(h harvest, config plugin.RawPluginConfig) {
				ctx := context.Background()
				run, err := e.service.StartRunAs(ctx, "lab", "never-loaded", "tester", e.owner, config)
				require.NoError(t, err)
				assert.NotContains(t, fmt.Sprint(run.Config), "hunter2")
				assert.NotContains(t, run.Config, "host")
				_, err = e.service.ProcessEntities(ReadInFull(ctx), run.RunID, h.assets, h.edges, nil, nil, nil, "lab", "never-loaded")
				require.NoError(t, err)
				require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
			}
			send(server(), c.before)
			send(only(shop, public, stock, crm), c.after)
			for _, table := range []string{orders, items, contacts} {
				assert.Equal(t, c.kept, e.has(t, table), table)
			}
		})
	}
}
