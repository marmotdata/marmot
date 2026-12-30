package runs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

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
	}{
		"every card":                                     {true, []string{"card"}, []plugin.MissingType{{Type: "card", Count: 3}}, []string{"card c1", "card c2", "card c3"}},
		"boards with the cards still left":               {true, []string{"board", "card c3"}, []plugin.MissingType{{Type: "board", Count: 2}, {Type: "card", Count: 1}}, []string{"board plan", "board ship", "card c3"}},
		"people, and what was in boards that came empty": {false, []string{"card", "person"}, []plugin.MissingType{{Type: "card", Count: 3}, {Type: "person", Count: 2}}, []string{"card c1", "card c2", "card c3", "person ana", "person ben"}},
		"everything":                                     {true, []string{"board", "card", "person", "tag"}, []plugin.MissingType{{Type: "board", Count: 2}, {Type: "card", Count: 3}, {Type: "person", Count: 2}, {Type: "tag", Count: 1}}, boards},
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
			assert.Equal(t, warned.Warnings, warned.Missing.Warnings)
			for _, w := range warned.Warnings {
				assert.Contains(t, w, "marmot runs remove-missing "+*warned.PluginRunID)
			}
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
			assert.Empty(t, settled.Warnings)
			assert.False(t, settled.FoundNothing)
			assert.Equal(t, len(c.gone), settled.AssetsDeleted, "the run's page counts them")

			again, err := p.service.RemoveMissing(t.Context(), *warned.PluginRunID, "ben")
			require.NoError(t, err)
			assert.Equal(t, len(c.gone), again.AssetsDeleted)
			assert.Equal(t, "ana", again.Missing.RemovedBy)

			for range 2 {
				assert.Empty(t, p.run(t, boardsWithout(c.without...)), "it was said once")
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

// cards is a source with one board and many cards.
func cards(n int) *plugin.DiscoveryResult {
	r := boardsWithout("card")
	for i := range n {
		name := fmt.Sprintf("n%04d", i)
		m := labMRN("card", name)
		r.Assets = append(r.Assets, asset.Asset{Name: &name, Type: "card", Providers: []string{"Proxmox"}, MRN: &m})
	}
	return r
}

func (p *boardPipeline) cardIDs(t *testing.T) map[string]string {
	t.Helper()
	rows, err := p.pool.Query(t.Context(), `SELECT mrn, id::text FROM assets WHERE type = 'card'`)
	require.NoError(t, err)
	out := map[string]string{}
	for rows.Next() {
		var m, id string
		require.NoError(t, rows.Scan(&m, &id))
		out[m] = id
	}
	require.NoError(t, rows.Err())
	return out
}

// Each round a run starts once the first cards are gone, and finds all of them again.
func TestARunThatStartsDuringARemovalWaitsForIt(t *testing.T) {
	t.Parallel()
	const n = 450
	p := newBoardPipeline(t, true, map[string]any{"token": "t"})
	p.run(t, cards(n))
	ids := p.cardIDs(t)
	require.Len(t, ids, n)
	for range 3 {
		p.run(t, cards(0))
		id := *p.latest(t).PluginRunID
		type end struct {
			got *RemoveMissingResponse
			err error
		}
		ended := make(chan end, 1)
		go func() {
			got, err := p.service.RemoveMissing(context.WithoutCancel(t.Context()), id, "ana")
			ended <- end{got, err}
		}()
		require.Eventually(t, func() bool {
			run, err := p.service.GetRun(t.Context(), id)
			return err == nil && run.Summary.Missing.Removed > 0 && run.Summary.Missing.Removing
		}, time.Minute, 5*time.Millisecond, "the page can show how far it is")
		assert.Empty(t, p.run(t, cards(n)))
		done := <-ended
		require.NoError(t, done.err)
		assert.Equal(t, n, done.got.AssetsDeleted)
		assert.Equal(t, ids, p.cardIDs(t), "every one is back as it was")
	}
}

// A run on a server of an earlier release does not wait, so what it found is left alone.
func TestARemovalStopsOnceALaterRunHasLooked(t *testing.T) {
	t.Parallel()
	const n = 450
	p := newBoardPipeline(t, true, map[string]any{"token": "t"})
	p.run(t, cards(n))
	p.run(t, cards(0))
	id := *p.latest(t).PluginRunID
	_, err := p.pool.Exec(t.Context(), `CREATE FUNCTION later() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		INSERT INTO runs (id, pipeline_name, source_name, run_id, status, started_at, completed_at, config, created_by, owner)
		SELECT gen_random_uuid(), pipeline_name, source_name, 'later', 'completed', now(), now(), '{}', 'x', owner FROM runs WHERE id = '`+id+`' ON CONFLICT DO NOTHING;
		RETURN OLD; END $$`)
	require.NoError(t, err)
	_, err = p.pool.Exec(t.Context(), `CREATE TRIGGER later AFTER DELETE ON assets FOR EACH STATEMENT EXECUTE FUNCTION later()`)
	require.NoError(t, err)
	got, err := p.service.RemoveMissing(t.Context(), id, "ana")
	require.NoError(t, err)
	assert.Equal(t, removedAtOnce, got.AssetsDeleted)
	assert.Len(t, p.cardIDs(t), n-removedAtOnce)
	require.Len(t, got.Warnings, 1)
	assert.Contains(t, got.Warnings[0], "350 of the assets were left to it")
	assert.NotNil(t, got.Missing.RemovedAt)
}

// Some can't go, and then a server stops halfway: whoever asks again gets the rest removed.
func TestAnotherPressFinishesARemoval(t *testing.T) {
	t.Parallel()
	p := newBoardPipeline(t, true, map[string]any{"token": "t"})
	p.run(t, boardsWithout())
	p.run(t, boardsWithout("card"))
	id := *p.latest(t).PluginRunID
	_, err := p.pool.Exec(t.Context(), `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	require.NoError(t, err)
	_, err = p.pool.Exec(t.Context(), `CREATE TRIGGER refuse BEFORE DELETE ON assets FOR EACH ROW WHEN (OLD.name = 'c2') EXECUTE FUNCTION refuse()`)
	require.NoError(t, err)
	_, err = p.service.RemoveMissing(t.Context(), id, "ana")
	require.ErrorIs(t, err, errNotAllRemoved)
	assert.Equal(t, []string{"card c1", "card c3"}, p.gone(t))
	run, err := p.service.GetRun(t.Context(), id)
	require.NoError(t, err)
	assert.False(t, run.Summary.Missing.Removing)
	assert.Nil(t, run.Summary.Missing.RemovedAt)

	_, err = p.pool.Exec(t.Context(), `DROP TRIGGER refuse ON assets`)
	require.NoError(t, err)
	got, err := p.service.RemoveMissing(t.Context(), id, "ben")
	require.NoError(t, err)
	assert.Equal(t, 3, got.AssetsDeleted, "of both presses")
	assert.Equal(t, "ben", got.Missing.RemovedBy)
	assert.Equal(t, []string{"card c1", "card c2", "card c3"}, p.gone(t))
	assert.Empty(t, p.run(t, boardsWithout("card")))
}

func TestSeveralPressesAtOnceRemoveOnce(t *testing.T) {
	t.Parallel()
	p := newBoardPipeline(t, true, map[string]any{"token": "t"})
	p.run(t, cards(120))
	p.run(t, cards(0))
	id := *p.latest(t).PluginRunID
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			_, err := p.service.RemoveMissing(t.Context(), id, "ana")
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	assert.Empty(t, p.cardIDs(t))
	assert.Equal(t, 120, p.latest(t).AssetsDeleted)
}

// What a plugin only guesses to be out of sight, as an empty answer is all it gets, one press settles as well.
func TestAPressSettlesWhatAPluginOnlyGuesses(t *testing.T) {
	t.Parallel()
	guess := func(r *plugin.DiscoveryResult) *plugin.DiscoveryResult {
		for _, kind := range []string{"board", "card"} {
			r.NotRead = append(r.NotRead, plugin.NotRead{Type: kind, Reason: "It listed people but no board. The login may have lost the right to view them."})
		}
		r.NotRead = append(r.NotRead, plugin.NotRead{Under: boardMRN("person ana"), Reason: "The things of ana could not be listed."})
		return r
	}
	p := newBoardPipeline(t, true, map[string]any{"token": "t"})
	p.run(t, boardsWithout())
	warnings := p.run(t, guess(boardsWithout("board", "card")))
	require.Len(t, warnings, 2)
	assert.Contains(t, warnings[0], "Marmot kept the 5 assets it already had from there. If they are gone from the source, remove them")
	missing := p.latest(t).Missing
	require.NotNil(t, missing)
	assert.Equal(t, warnings[:1], missing.Warnings)
	assert.Equal(t, []string{"It listed people but no board. The login may have lost the right to view them."}, missing.Reasons)
	assert.Equal(t, []plugin.MissingType{{Type: "board", Count: 2}, {Type: "card", Count: 3}}, missing.NoneOf)
	_, err := p.service.RemoveMissing(t.Context(), *p.latest(t).PluginRunID, "ana")
	require.NoError(t, err)
	assert.Equal(t, []string{"board plan", "board ship", "card c1", "card c2", "card c3"}, p.gone(t))
	assert.Equal(t, warnings[1:], p.latest(t).Warnings, "what could not be read is told as before")
	assert.Equal(t, warnings[1:], p.run(t, guess(boardsWithout("board", "card"))))
}

// A part that only came in part, or that sits under something, is not anybody's to declare gone.
func TestWhatWasReadInPartCannotBeRemoved(t *testing.T) {
	t.Parallel()
	p := newBoardPipeline(t, true, map[string]any{"token": "t"})
	p.run(t, boardsWithout())
	finds := boardsWithout("card c1", "card c2")
	finds.NotRead = []plugin.NotRead{{Type: "card", Reason: "The run stopped at 1 card."}}
	require.Len(t, p.run(t, finds), 1)
	assert.Nil(t, p.latest(t).Missing)
}

func TestAnEmptySourceIsConfirmedOnce(t *testing.T) {
	t.Parallel()
	p := newTesterPipeline(t, "shop-confirmed", shopResult(true), shopResult(false), shopResult(false), shopResult(false), shopResult(true), shopResult(false))
	p.run()
	warned := p.runs()
	require.NotNil(t, warned.Missing)
	assert.Equal(t, []plugin.MissingInside{{MRN: "mrn://asset/database/postgresql/shop", Name: "shop", Type: "Database"}}, warned.Missing.Inside)
	require.Len(t, warned.Warnings, 1)
	assert.Contains(t, warned.Warnings[0], "This run found nothing in shop. Marmot kept the 1 asset it knew from there. The login may be shut out of it.")
	_, err := p.e.service.RemoveMissing(t.Context(), *warned.PluginRunID, "ana")
	require.NoError(t, err)
	assert.False(t, p.e.has(t, "mrn://asset/table/postgresql/shop.public.orders"))
	for range 2 {
		quiet := p.runs()
		assert.Empty(t, quiet.Warnings, "that the database is empty was said")
		assert.False(t, quiet.FoundNothing)
	}
	assert.Empty(t, p.run())
	assert.Len(t, p.run(), 1, "what came since is new")
}

// A press puts away what people wrote as the run's own removal does.
func TestAPressPutsAwayWhatPeopleWrote(t *testing.T) {
	t.Parallel()
	other, otherDB, _ := writtenOn(t)
	run, err := other.service.StartRun(t.Context(), "p", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	usual, err := other.service.ProcessEntities(RemoveAll(t.Context()), run.RunID, nil, nil, nil, nil, nil, "p", "postgresql")
	require.NoError(t, err)

	env, db, _ := writtenOn(t)
	before := aboutAssets(t, db)
	warned, id := env.run(t, "p", nil, nil)
	require.Len(t, warned.Warnings, 1)
	got, err := env.service.RemoveMissing(t.Context(), id, "ana")
	require.NoError(t, err)
	assert.Equal(t, 2, got.AssetsDeleted)
	assert.Equal(t, 2, got.Missing.PutAway, "people wrote on both")
	assert.Equal(t, usual.Warnings, got.Warnings)
	assert.NotEmpty(t, wordsAway(t, db))
	assert.Equal(t, wordsAway(t, otherDB), wordsAway(t, db))

	env.run(t, "p", []CreateAssetInput{tableAt(oldTable), tableAt(newTable)}, nil)
	requireSameWords(t, before, aboutAssets(t, db))
	assert.Empty(t, wordsAway(t, db))
}

// While a run waits for a press it has written nothing, so a cancel still stops it.
func TestARunCancelledWhileItWaitsWritesNothing(t *testing.T) {
	t.Parallel()
	p := newTesterPipeline(t, "shop-waits", shopResult(false), shopResult(true))
	p.run()
	last, err := p.schedules.GetSchedule(t.Context(), p.schedule.ID)
	require.NoError(t, err)
	repo := p.e.service.(*service).repo
	hold, err := repo.HoldRuns(t.Context(), &plugin.Run{ID: "00000000-0000-0000-0000-000000000000", PipelineName: last.Name, SourceName: last.PluginID, Owner: "schedule:" + last.ID})
	require.NoError(t, err)
	require.NotNil(t, hold)
	defer hold.Release()

	job, err := p.schedules.CreateJobRun(t.Context(), &p.schedule.ID, "scheduler")
	require.NoError(t, err)
	w := newWorker(p.schedules, p.e.service, nil, plugin.GetRegistry(), false)
	w.watchInterval = 20 * time.Millisecond
	ended := make(chan error, 1)
	go func() { ended <- w.executeJob(context.WithoutCancel(t.Context()), job) }()
	require.Eventually(t, func() bool {
		job, err = p.schedules.GetJobRun(t.Context(), job.ID)
		return err == nil && job.PluginRunID != nil
	}, 20*time.Second, 10*time.Millisecond)
	select {
	case err := <-ended:
		t.Fatal("it did not wait", err)
	case <-time.After(time.Second):
	}
	require.NoError(t, CancelJobRun(t.Context(), p.e.service, p.schedules, job))
	require.NoError(t, <-ended)
	run, err := p.e.service.GetRun(t.Context(), *job.PluginRunID)
	require.NoError(t, err)
	assert.Equal(t, plugin.StatusCancelled, run.Status)
	assert.False(t, p.e.has(t, "mrn://asset/table/postgresql/shop.public.orders"))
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
	assert.Equal(t, 1, removed.Missing.StillDescribed)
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
