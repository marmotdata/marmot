package tasks

import (
	"context"
	"slices"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// seedPipeline adds a pipeline of a plugin and returns its id.
func seedPipeline(t *testing.T, h *harness, name, pluginID string) string {
	t.Helper()
	var id string
	err := h.svc.store.db.QueryRow(context.Background(), `
		INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled)
		VALUES ($1, $2, '{}', '0 * * * *', true) RETURNING id::text`, name, pluginID).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func plugins(ss []System) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		out = append(out, s.Plugin)
	}
	return out
}

func TestTasksShowTheSystemsTheyTouch(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	// Plugin ids no code knows, so nothing can be special-cased
	seedPipeline(t, h, "warehouse", "acme-lakehouse")
	streams := seedPipeline(t, h, "clicks", "zz-private-streams")

	limited, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	free := Input{Name: "free", Prompt: "List the tables there are.", Trigger: Trigger{Type: TriggerSchedule, Cron: "0 9 * * 1"}}
	open, err := h.svc.Create(ctx, h.alice, free)
	if err != nil {
		t.Fatal(err)
	}
	ghost := ordersTask()
	ghost.Name, ghost.Sources = "ghost", []string{"no-such-pipeline"}
	gone, err := h.svc.Create(ctx, h.alice, ghost)
	if err != nil {
		t.Fatal(err)
	}

	// The unrestricted task's last run queried the clicks pipeline
	var runID string
	if err := h.svc.store.db.QueryRow(ctx, `INSERT INTO task_runs (task_id, status, triggered_by) VALUES ($1, 'succeeded', 'manual') RETURNING id::text`, open.ID).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	var queryID string
	if err := h.svc.store.db.QueryRow(ctx, `
		INSERT INTO data_queries (principal_type, principal_id, audit_subject, client, source_id, source_name, statement, decision, status)
		VALUES ('user', 'u', 'alice', 'task', $1, 'clicks', 'SELECT 1', 'allowed', 'succeeded') RETURNING id::text`, streams).Scan(&queryID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.store.db.Exec(ctx, `INSERT INTO task_run_steps (run_id, seq, kind, tool, query_id) VALUES ($1, 1, 'tool', 'run_query', $2)`, runID, queryID); err != nil {
		t.Fatal(err)
	}

	byID := func(viewer auth.Principal) map[string][]string {
		list, _, _, err := h.svc.ListCounted(ctx, ListFilter{Viewer: viewer})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, task := range list {
			out[task.ID] = plugins(task.Systems)
		}
		return out
	}
	got := byID(reader)
	if !slices.Equal(got[limited.ID], []string{"acme-lakehouse"}) {
		t.Errorf("a task limited to a source shows that source's plugin: %v", got[limited.ID])
	}
	if !slices.Equal(got[open.ID], []string{"zz-private-streams"}) {
		t.Errorf("a task shows the plugins its runs queried: %v", got[open.ID])
	}
	if len(got[gone.ID]) != 0 {
		t.Errorf("a source with no pipeline resolves to nothing: %v", got[gone.ID])
	}
	if got := byID(stranger); len(got[open.ID]) != 0 || !slices.Equal(got[limited.ID], []string{"acme-lakehouse"}) {
		t.Errorf("without tasks:read only the definition counts, never what runs did: %v", got)
	}

	one, err := h.svc.GetWithResult(ctx, open.ID, reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Systems) != 1 || one.Systems[0] != (System{Plugin: "zz-private-streams", Logo: "zz-private-streams"}) {
		t.Errorf("an unregistered plugin keeps its id as its logo: %+v", one.Systems)
	}
	if one, _ = h.svc.GetWithResult(ctx, open.ID, stranger); len(one.Systems) != 0 {
		t.Errorf("getTask without tasks:read leaves runs out too: %+v", one.Systems)
	}
}
