package tasks

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
)

func aTable(i int) *asset.Asset {
	name := fmt.Sprintf("t%d", i)
	return &asset.Asset{MRN: ptr("mrn://asset/table/postgresql/" + name), Name: &name, Type: "Table", Providers: []string{"PostgreSQL"}}
}

func onCatalog(name string, filter Filters, events ...string) Input {
	in := ordersTask()
	in.Name = name
	in.Trigger = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: events, Filter: filter}}
	return in
}

// A first ingestion of 10,000 assets, split over two servers, is one run and a flood somebody decides about. It costs the ingestion next to nothing.
func TestAFirstIngestionIsOneRun(t *testing.T) {
	a := newActionHarness(t)
	task := a.mustCreate(t, onCatalog("new tables", Filters{}, EventAssetCreated))
	views := a.mustCreate(t, onCatalog("new views", Filters{AssetTypes: []string{"View"}}, EventAssetCreated))
	const assets, servers = 10_000, 2

	var routers []*eventRouter
	for range servers {
		r := newEventRouter(a.svc)
		routers = append(routers, r)
	}
	began := time.Now()
	for i := range assets {
		a.svc.events = routers[i%servers]
		a.svc.AssetCreated(t.Context(), aTable(i))
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("telling agents of %d assets took the ingestion %v", assets, took)
	}
	pool := a.svc.store.db
	queries := pool.Stat().AcquireCount()
	var wg sync.WaitGroup
	for _, r := range routers {
		// Not flush, which gives up after five seconds: how fast this machine is is not the question
		wg.Go(func() { r.drain(t.Context()) })
	}
	wg.Wait()
	// Each batch records, decides one event and holds the rest, besides the events of the one run decided one by one
	if n, most := pool.Stat().AcquireCount()-queries, int64(3*FloodThreshold+8*assets/eventBatch); n > most {
		t.Errorf("%d assets took %d trips to the database, want at most %d", assets, n, most)
	}

	want := map[string]int{matchStarted: 1, matchCoalesced: FloodThreshold - 1, matchHeld: assets - FloodThreshold}
	if got := a.outcomes(t, task.ID); !maps.Equal(got, want) {
		t.Errorf("outcomes %v, want %v", got, want)
	}
	if got := a.eventRuns(t, task.ID, StatusPending); got != 1 {
		t.Errorf("%d runs wait, want one", got)
	}
	if got := a.outcomes(t, views.ID); len(got) != 0 {
		t.Errorf("a task for views has %v", got)
	}
	if !slices.Equal(a.report.titles, []string{"Agent events held"}) {
		t.Errorf("its owner is told once that events are held: %q", a.report.titles)
	}
}

// Holding a flood together decides each event as deciding it alone would.
func TestAFloodHeldTogetherKeepsTheRepeatControl(t *testing.T) {
	a := newActionHarness(t)
	in := onCatalog("new tables", Filters{}, EventAssetCreated)
	in.Trigger.Repeat = RepeatAfterCooldown
	task := a.mustCreate(t, in)
	var batch []*incoming
	for i := range FloodThreshold + 20 {
		batch = append(batch, assetCandidate(EventAssetCreated, aTable(i), a.clock))
	}
	// The first five again
	for i := range 5 {
		batch = append(batch, assetCandidate(EventAssetCreated, aTable(i), a.clock))
	}
	a.svc.events.record(t.Context(), batch...)
	want := map[string]int{matchStarted: 1, matchCoalesced: FloodThreshold - 1, matchHeld: 20, matchCooldown: 5}
	if got := a.outcomes(t, task.ID); !maps.Equal(got, want) {
		t.Errorf("outcomes %v, want %v", got, want)
	}
}

// Whatever state agents are in, a catalog write goes on: with nothing taking events off the queue it fills, and the rest are counted and dropped.
func TestACatalogWriteNeverWaitsForAgents(t *testing.T) {
	s := NewService(Config{}, Deps{})
	began := time.Now()
	const over = 100
	for i := range eventBuffer + over {
		s.AssetCreated(t.Context(), aTable(i))
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("it took %v", took)
	}
	if n := s.events.dropped.Load(); n != over {
		t.Errorf("%d dropped, want %d", n, over)
	}
}

func TestEventsQueuedWhenMarmotStopsAreRecorded(t *testing.T) {
	a := newActionHarness(t)
	task := a.mustCreate(t, onCatalog("new tables", Filters{}, EventAssetCreated))
	a.svc.Start(t.Context())
	a.svc.AssetCreated(t.Context(), aTable(1))
	a.svc.Stop()
	if got := a.outcomes(t, task.ID); got[matchStarted] != 1 {
		t.Errorf("outcomes %v", got)
	}
}

func TestEventsAfterAgentsStoppedAreRecordedToo(t *testing.T) {
	a := newActionHarness(t)
	task := a.mustCreate(t, onCatalog("new tables", Filters{}, EventAssetCreated))
	a.svc.Start(t.Context())
	a.svc.Stop()
	a.svc.AssetCreated(t.Context(), aTable(1))
	a.svc.FlushEvents()
	if got := a.outcomes(t, task.ID); got[matchStarted] != 1 {
		t.Errorf("outcomes %v", got)
	}
}

// An edge has two ends, and a trigger narrowed to one type or system hears of an edge at either.
func TestLineageEventsAreNarrowedByEitherEnd(t *testing.T) {
	a := newActionHarness(t)
	for _, as := range []struct{ name, typ, provider string }{{"orders", "Table", "PostgreSQL"}, {"revenue", "Dashboard", "Metabase"}} {
		a.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, $1::text, $2, $3, $4, 'test')`, as.name, "mrn://asset/x/y/"+as.name, as.typ, []string{as.provider})
	}
	heard := map[string]Filters{
		"any":        {},
		"tables":     {AssetTypes: []string{"Table"}},
		"dashboards": {AssetTypes: []string{"Dashboard"}},
		"metabase":   {Providers: []string{"Metabase"}},
	}
	not := map[string]Filters{
		"topics":             {AssetTypes: []string{"Topic"}},
		"tables in metabase": {AssetTypes: []string{"Table"}, Providers: []string{"Metabase"}},
	}
	ids := map[string]string{}
	for name, f := range heard {
		ids[name] = a.mustCreate(t, onCatalog(name, f, EventLineageChanged)).ID
	}
	for name, f := range not {
		ids[name] = a.mustCreate(t, onCatalog(name, f, EventLineageChanged)).ID
	}
	back := a.away(t, "task_action_bindings")
	a.exec(t, `UPDATE tasks SET actions_paused = true WHERE name = 'dashboards'`)
	a.svc.LineageChanged(t.Context(), "mrn://asset/x/y/orders", "mrn://asset/x/y/revenue", true)
	a.svc.events.flush(t.Context())
	if got := a.outcomes(t, ids["dashboards"]); got["waiting"] != 1 {
		t.Fatalf("dashboards: %v, so this does not show an event read back", got)
	}
	back()
	a.exec(t, `UPDATE tasks SET actions_paused = false`)
	a.retry(t, eventRetryEvery)
	for name := range heard {
		if got := a.outcomes(t, ids[name]); got[matchStarted] != 1 {
			t.Errorf("%s: %v", name, got)
		}
	}
	for name := range not {
		if got := a.outcomes(t, ids[name]); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}
