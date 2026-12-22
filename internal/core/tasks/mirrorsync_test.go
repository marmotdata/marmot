package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// fakeMirror makes real asset rows, since a task's asset is a foreign key.
type fakeMirror struct {
	h     *harness
	names map[string]string
	// shown is everything the mirror was ever given, as JSON.
	shown   []string
	removed []string
	err     error
}

func (m *fakeMirror) Ensure(ctx context.Context, a AgentAsset) (string, error) {
	raw, _ := json.Marshal(a)
	m.shown = append(m.shown, string(raw))
	if m.err != nil {
		return "", m.err
	}
	m.names[a.TaskID] = a.Name
	id := "asset-" + a.TaskID
	_, err := m.h.svc.store.db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, $1::text, 'mrn://asset/agent/marmot/' || $1::text, 'Agent', '{Marmot}', 'test') ON CONFLICT (id) DO NOTHING`, id)
	return id, err
}

func (m *fakeMirror) Remove(ctx context.Context, taskID string) error {
	if m.err != nil {
		return m.err
	}
	delete(m.names, taskID)
	m.removed = append(m.removed, taskID)
	_, err := m.h.svc.store.db.Exec(ctx, `DELETE FROM assets WHERE id = $1`, "asset-"+taskID)
	return err
}

func (m *fakeMirror) TaskIDs(context.Context) ([]string, error) {
	var out []string
	for id := range m.names {
		out = append(out, id)
	}
	return out, m.err
}

func TestATasksAssetFollowsItAndIsMadeAgainWhenLost(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	m := &fakeMirror{h: h, names: map[string]string{}}
	h.svc.mirror = m
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil || task.AssetID != "asset-"+task.ID {
		t.Fatalf("created: %+v %v", task, err)
	}
	if _, err := h.svc.Rename(ctx, h.alice, task.ID, "renamed"); err != nil || m.names[task.ID] != "renamed" {
		t.Errorf("renamed: %v %v", m.names, err)
	}

	// The catalogue failing never fails the task, and the next comparison puts it right
	m.err = errors.New("the catalogue is down")
	if _, err := h.svc.Rename(ctx, h.alice, task.ID, "again"); err != nil {
		t.Errorf("a save fails with the mirror: %v", err)
	}
	if got, _ := h.svc.Get(ctx, task.ID); got.AssetID != "" {
		t.Errorf("an asset that is behind is not forgotten: %q", got.AssetID)
	}
	m.err = nil
	at := time.Now()
	if err := h.svc.reconcileMirror(ctx, at); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.svc.Get(ctx, task.ID); got.AssetID == "" || m.names[task.ID] != "again" {
		t.Errorf("not caught up: %q %v", got.AssetID, m.names)
	}

	// Someone deletes the asset by hand, and a deleted task left one behind
	if err := m.Remove(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	const orphan = "6f1c1c1e-0000-4000-8000-0000000000ff"
	m.names[orphan] = "gone"
	if err := h.svc.reconcileMirror(ctx, at.Add(time.Second)); err != nil || m.names[task.ID] != "" {
		t.Errorf("compared again at once: %v %v", m.names, err)
	}
	if err := h.svc.reconcileMirror(ctx, at.Add(mirrorInterval)); err != nil {
		t.Fatal(err)
	}
	if m.names[task.ID] != "again" || !slices.Contains(m.removed, orphan) {
		t.Errorf("after comparing: %v, removed %v", m.names, m.removed)
	}
	if err := h.svc.Delete(ctx, h.alice, task.ID); err != nil || len(m.names) != 0 {
		t.Errorf("deleted: %v %v", m.names, err)
	}
}

func TestAFinishedRunIsReportedOnceWithItsResult(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{done("Done.")}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	run := h.runOne(t)
	if len(h.report.runs) != 1 || h.report.runs[0].ID != run.ID || h.report.runs[0].Result == nil || h.report.tasks[0].ID != task.ID {
		t.Fatalf("reported: %+v", h.report.runs)
	}
	h.svc.finish(ctx, run, finish{status: StatusFailed})
	if len(h.report.runs) != 1 {
		t.Error("a run that had ended was reported again")
	}
}

// Anyone who may view assets reads the asset, so nothing the task was told, or found, may be on it.
func TestATasksAssetShowsNeitherItsInstructionsNorWhatItFound(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	m := &fakeMirror{h: h, names: map[string]string{}}
	h.svc.mirror = m
	in := ordersTask()
	in.Prompt, in.Description = "Count the canary-prompt orders", "canary-description"
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{done("canary-result")}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if run := h.runOne(t); run.Result == nil || !strings.Contains(run.Result.Summary, "canary-result") {
		t.Fatalf("the run found nothing to leak: %+v", run)
	}
	h.svc.pauseBroken(ctx, task, "canary-reason")
	if _, err := h.svc.Rename(ctx, h.alice, task.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	want := `{"task_id":"` + task.ID + `","name":"renamed","trigger":"schedule","enabled":false,"runs_as":"alice"}`
	if len(m.shown) < 3 || m.shown[len(m.shown)-1] != want {
		t.Errorf("shown %v, want the last to be %s", m.shown, want)
	}
	if all := strings.Join(m.shown, " "); strings.Contains(all, "canary") {
		t.Errorf("the asset was given private text: %s", all)
	}
}

// fakeSearch records what an index outside Postgres is told.
type fakeSearch struct{ told []string }

func (f *fakeSearch) OnEntityChanged(_ context.Context, kind, id string) {
	f.told = append(f.told, "changed "+kind+" "+id)
}

func (f *fakeSearch) OnEntityDeleted(_ context.Context, kind, id string) {
	f.told = append(f.told, "deleted "+kind+" "+id)
}

func TestAnOutsideSearchIndexHearsOfEveryChange(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	index := &fakeSearch{}
	h.svc.search = index
	var id string
	for _, step := range []struct {
		name, want string
		do         func() error
	}{
		{"create", "changed", func() error {
			task, err := h.svc.Create(ctx, h.alice, ordersTask())
			if err == nil {
				id = task.ID
			}
			return err
		}},
		{"update", "changed", func() error { _, err := h.svc.Update(ctx, h.alice, id, ordersTask()); return err }},
		{"rename", "changed", func() error { _, err := h.svc.Rename(ctx, h.alice, id, "renamed"); return err }},
		{"pause", "changed", func() error { _, err := h.svc.Pause(ctx, h.alice, id); return err }},
		{"resume", "changed", func() error { _, err := h.svc.Resume(ctx, h.alice, id); return err }},
		{"paused by a run", "changed", func() error {
			task, err := h.svc.store.getTask(ctx, id)
			if err == nil {
				h.svc.pauseBroken(ctx, task, msgModelRemoved)
			}
			return err
		}},
		{"delete", "deleted", func() error { return h.svc.Delete(ctx, h.alice, id) }},
	} {
		index.told = nil
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if want := []string{step.want + " task " + id}; !slices.Equal(index.told, want) {
			t.Errorf("%s: told %v, want %v", step.name, index.told, want)
		}
	}
	if _, err := h.svc.Rename(ctx, h.alice, id, "x"); err == nil {
		t.Fatal("renamed a deleted task")
	}
	if len(index.told) != 1 {
		t.Errorf("told of a change that failed: %v", index.told)
	}
}
