package tasks

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/metrics"
)

// noMetrics records nothing. Only the methods the asset repository calls are there.
type noMetrics struct{ metrics.Recorder }

func (noMetrics) RecordDBQuery(context.Context, string, time.Duration, bool)     {}
func (noMetrics) RecordSearchQuery(context.Context, string, string)              {}
func (noMetrics) WrapDBQuery(_ context.Context, _ string, fn func() error) error { return fn() }

func realAssets(db *pgxpool.Pool) asset.Service {
	return asset.NewService(asset.NewPostgresRepository(db, noMetrics{}))
}

// countedAssets counts what is written to the catalog.
type countedAssets struct {
	asset.Service
	writes int
}

func (c *countedAssets) Create(ctx context.Context, in asset.CreateInput) (*asset.Asset, error) {
	c.writes++
	return c.Service.Create(ctx, in)
}

func (c *countedAssets) Contribute(ctx context.Context, id, writer, role string, f asset.ContributionFields, quiet bool) (*asset.Asset, error) {
	c.writes++
	return c.Service.Contribute(ctx, id, writer, role, f, quiet)
}

func TestATaskHasAnAgentAssetForAsLongAsItExists(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	assets := &countedAssets{Service: realAssets(h.svc.store.db)}
	h.svc.mirror = NewAssetMirror(assets)

	in := ordersTask()
	in.Description = "canary-description"
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil || task.AssetID == "" {
		t.Fatalf("created: %+v %v", task, err)
	}
	get := func() *asset.Asset {
		t.Helper()
		a, err := assets.Get(ctx, task.AssetID)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := get()
	if *a.Name != "orders" || *a.MRN != asset.MarmotAgentMRN(task.ID) || a.Type != "Agent" || !slices.Equal(a.Providers, []string{"Marmot"}) || a.IsStub || a.Description != nil {
		t.Errorf("asset: %+v", a)
	}
	for k, want := range map[string]any{asset.MarmotAgentKey: task.ID, "trigger": "schedule", "state": "active", "runs_as": "alice"} {
		if a.Metadata[k] != want {
			t.Errorf("%s: %v, want %v", k, a.Metadata[k], want)
		}
	}
	if len(a.Metadata) != 4 {
		t.Errorf("the asset says more than it should: %v", a.Metadata)
	}

	// Saving it again as it is writes nothing
	before := assets.writes
	if _, err := h.svc.Update(ctx, h.alice, task.ID, in); err != nil {
		t.Fatal(err)
	}
	if assets.writes != before {
		t.Errorf("an unchanged task wrote its asset %d more times", assets.writes-before)
	}

	// What people add stays, and the name and state follow the task
	if _, err := assets.AddTag(ctx, task.AssetID, "finance"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Rename(ctx, h.alice, task.ID, "weekly orders"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Pause(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if a = get(); *a.Name != "weekly orders" || a.Metadata["state"] != "paused" || !slices.Equal(a.Tags, []string{"finance"}) || *a.MRN != asset.MarmotAgentMRN(task.ID) {
		t.Errorf("after renaming and pausing: %s %v %v", *a.Name, a.Metadata, a.Tags)
	}

	// A name edited on the asset page gives way the next time the task changes
	other := "renamed by hand"
	if _, err := assets.Service.Contribute(ctx, task.AssetID, "ui", asset.RoleManual, asset.ContributionFields{Name: &other, Tags: []string{"finance"}}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Resume(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if a = get(); *a.Name != "weekly orders" || a.Metadata["state"] != "active" || !slices.Equal(a.Tags, []string{"finance"}) {
		t.Errorf("after a hand edit: %s %v %v", *a.Name, a.Metadata, a.Tags)
	}

	// Deleted by hand it comes back, and it goes with its task even though someone tagged it
	if err := assets.Delete(ctx, task.AssetID); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if err := h.svc.reconcileMirror(ctx, at); err != nil {
		t.Fatal(err)
	}
	again, err := h.svc.Get(ctx, task.ID)
	if err != nil || again.AssetID == "" || again.AssetID == task.AssetID {
		t.Fatalf("not made again: %+v %v", again, err)
	}
	if _, err := assets.AddTag(ctx, again.AssetID, "finance"); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Delete(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := assets.Get(ctx, again.AssetID); !errors.Is(err, asset.ErrAssetNotFound) {
		t.Errorf("the asset outlived its task: %v", err)
	}
}

func TestReconcilingRemovesTheAssetsOfTasksThatAreGone(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	assets := realAssets(h.svc.store.db)
	m := NewAssetMirror(assets)
	h.svc.mirror = m
	const gone = "6f1c1c1e-0000-4000-8000-0000000000ff"
	id, err := m.Ensure(ctx, AgentAsset{TaskID: gone, Name: "gone"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.reconcileMirror(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := assets.Get(ctx, id); !errors.Is(err, asset.ErrAssetNotFound) {
		t.Errorf("the orphan is still there: %v", err)
	}
	if _, err := assets.Get(ctx, task.AssetID); err != nil {
		t.Errorf("a live task's asset was taken: %v", err)
	}
}

func TestTheMirrorNeverTakesSomeoneElsesAsset(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	assets := realAssets(h.svc.store.db)
	m := NewAssetMirror(assets)
	const id = "6f1c1c1e-0000-4000-8000-0000000000fe"
	name, mrn := "not yours", asset.MarmotAgentMRN(id)
	theirs, err := assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &mrn, Type: "Agent", Providers: []string{"Marmot"}, CreatedBy: "bob",
		Writer: "api:user:bob", Metadata: map[string]any{asset.MarmotAgentKey: id}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Ensure(ctx, AgentAsset{TaskID: id, Name: "orders"}); !errors.Is(err, ErrAssetTaken) {
		t.Errorf("taken over: %v", err)
	}
	if err := m.Remove(ctx, id); err != nil {
		t.Errorf("removing: %v", err)
	}
	if a, err := assets.Get(ctx, theirs.ID); err != nil || *a.Name != name {
		t.Errorf("their asset: %+v %v", a, err)
	}
	if err := m.Remove(ctx, "6f1c1c1e-0000-4000-8000-0000000000fd"); err != nil {
		t.Errorf("removing one that is not there: %v", err)
	}

	// Merged into another asset, it only takes back what it said
	own, err := m.Ensure(ctx, AgentAsset{TaskID: "6f1c1c1e-0000-4000-8000-0000000000fc", Name: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := assets.Merge(ctx, own, theirs.ID); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, "6f1c1c1e-0000-4000-8000-0000000000fc"); err != nil {
		t.Fatal(err)
	}
	if a, err := assets.Get(ctx, theirs.ID); err != nil || *a.Name != name {
		t.Errorf("their asset after the merged task went: %+v %v", a, err)
	}
}

// An asset with the same name as a task belongs to whoever reported it, and an account of that name is not taken for the task.
func TestAnAgentElsewhereIsFoundBeforeATaskOfTheSameName(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	assets := realAssets(h.svc.store.db)
	if _, err := NewAssetMirror(assets).Ensure(ctx, AgentAsset{TaskID: "6f1c1c1e-0000-4000-8000-0000000000fe", Name: "orders bot"}); err != nil {
		t.Fatal(err)
	}
	name, mrn := "orders bot", "mrn://asset/agent/langchain/orders-bot"
	if _, err := assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &mrn, Type: "Agent", Providers: []string{"LangChain"}, CreatedBy: "sdk", Metadata: map[string]any{asset.MarmotAgentKey: "x"}}); err != nil {
		t.Fatal(err)
	}
	if a, err := assets.GetByTypeAndName(ctx, "Agent", name); err != nil || *a.MRN != mrn {
		t.Errorf("found %+v %v", a, err)
	}
}

// A task woken by every change in the catalog is not woken by the assets that stand for tasks, its own among them.
func TestTheAssetsOfTasksWakeNoTask(t *testing.T) {
	h := newHarness(t)
	mrn, table := asset.MarmotAgentMRN("6f1c1c1e-0000-4000-8000-0000000000fe"), "mrn://asset/table/postgresql/orders"
	name := "orders"
	mirrored := &asset.Asset{ID: "a", Name: &name, MRN: &mrn, Type: "Agent"}
	ordinary := &asset.Asset{ID: "b", Name: &name, MRN: &table, Type: "Table"}
	queued := func(do func()) int {
		t.Helper()
		h.svc.events.invalidate()
		for len(h.svc.events.queue) > 0 {
			<-h.svc.events.queue
		}
		do()
		return len(h.svc.events.queue)
	}
	all := func(a *asset.Asset, source, target string) func() {
		return func() {
			h.svc.AssetCreated(t.Context(), a)
			h.svc.AssetUpdated(t.Context(), a, "asset_change", []string{"name"})
			h.svc.AssetDeleted(t.Context(), a)
			h.svc.LineageChanged(t.Context(), source, target, true)
		}
	}
	if n := queued(all(ordinary, table, "mrn://asset/table/postgresql/customers")); n != 4 {
		t.Fatalf("ordinary changes queued %d events, so this test shows nothing", n)
	}
	if n := queued(all(mirrored, table, mrn)); n != 0 {
		t.Errorf("the asset of a task queued %d events", n)
	}
}

func TestLineageOfARunIsDrawnToItsTask(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("q", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT count(*) AS orders FROM orders"})),
		done("Done."),
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	h.runOne(t)
	if len(h.queries.inputs) != 1 || h.queries.inputs[0].Consumer != asset.MarmotAgentMRN(task.ID) {
		t.Errorf("queries: %+v", h.queries.inputs)
	}
}
