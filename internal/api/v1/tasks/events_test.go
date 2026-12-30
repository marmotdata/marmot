package tasks_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	core "github.com/marmotdata/marmot/internal/core/tasks"
)

type body = map[string]any

// hearsEveryEvent makes each of Marmot's own events happen in every way it can, on a whole server through its API, and requires agents to hear exactly what happened. It fails when an event the docs and the editor offer has nothing that raises it.
func hearsEveryEvent(t *testing.T, r *rig, admin caller, adminID string) {
	r.t = t
	table := func(name string) string { return mrn.New("Table", "PostgreSQL", name) }
	listen := func(kind string, events []string) *core.EventTrigger {
		return &core.EventTrigger{SourceKind: kind, Events: events}
	}
	var listeners []string
	for _, on := range []*core.EventTrigger{listen(core.SourceCatalogue, core.CatalogueEvents), listen(core.SourcePipelines, core.PipelineEvents)} {
		it := r.agent(admin, func(in *core.Input) { in.Sources, in.Trigger = nil, core.Trigger{Type: core.TriggerEvent, On: on} })
		listeners = append(listeners, it.ID)
	}
	t.Cleanup(func() {
		for _, id := range listeners {
			r.call(admin, http.MethodDelete, "/api/v1/tasks/"+id, "")
		}
	})

	raised := map[string]bool{}
	seen := []string{}
	hears := func(what string, do func(), want ...string) {
		t.Helper()
		do()
		slices.Sort(want)
		var got []string
		all := func() bool {
			rows, err := r.db.Query(r.ctx, `
				SELECT id::text, event, concat_ws(' ', event, nullif(payload->>'name', ''), nullif(payload->>'pipeline', ''), payload->>'result',
					(SELECT name FROM assets WHERE mrn = payload->>'source_mrn'), CASE WHEN event = 'lineage.changed' THEN (SELECT name FROM assets WHERE mrn = payload->>'mrn') END, CASE WHEN payload->>'detail' LIKE '%no-such-plugin%' THEN 'and why' ELSE payload->>'detail' END)
				FROM task_trigger_events WHERE NOT id::text = ANY($1) ORDER BY 3`, seen)
			require.NoError(t, err)
			defer rows.Close()
			got = got[:0]
			var ids []string
			for rows.Next() {
				var id, event, text string
				require.NoError(t, rows.Scan(&id, &event, &text))
				ids, got = append(ids, id), append(got, text)
				raised[event] = true
			}
			require.NoError(t, rows.Err())
			if len(got) < len(want) {
				return false
			}
			seen = append(seen, ids...)
			return true
		}
		// One too many shows here or in what the next change is heard as
		if !assert.Eventually(t, all, 20*time.Second, 100*time.Millisecond, what) {
			t.Fatalf("%s: heard %q, want %q", what, got, want)
		}
		slices.Sort(got)
		assert.Equal(t, want, got, what)
	}
	id := func(name string) string { return r.id(`SELECT id FROM assets WHERE mrn = $1`, table(name)) }
	post := func(path string, in any) func() {
		return func() { r.ok(admin, http.StatusOK, http.MethodPost, path, in, nil) }
	}
	do := func(status int, method, path string, in any) func() {
		return func() { r.ok(admin, status, method, path, in, nil) }
	}

	// Through the API.
	create := func(name string) func() {
		return do(http.StatusCreated, http.MethodPost, "/api/v1/assets", body{"name": name, "mrn": table(name), "type": "Table", "providers": []string{"PostgreSQL"}, "user_description": "Mine."})
	}
	hears("an asset added", create("orders"), "asset.created orders")
	hears("another", create("customers"), "asset.created customers")
	hears("a tag", do(http.StatusOK, http.MethodPost, "/api/v1/assets/tags/"+id("orders"), body{"tag": "pii"}), "asset.updated orders changed: tags")
	hears("an owner", do(http.StatusCreated, http.MethodPost, "/api/v1/assets/owners?asset_id="+id("orders"), body{"asset_id": id("orders"), "owner_type": "user", "owner_id": adminID}), "asset.updated orders changed: owners")
	hears("a description", do(http.StatusOK, http.MethodPut, "/api/v1/assets/"+id("orders"), body{"description": "Every order."}), "asset.updated orders changed: description")
	hears("an edge", post("/api/v1/lineage/direct", body{"source": table("orders"), "target": table("customers"), "type": "DEPENDS_ON"}), "lineage.changed orders customers edge added")
	hears("the edge removed", func() {
		edge := r.id(`SELECT id::text FROM lineage_edges WHERE source_mrn = $1`, table("orders"))
		r.call(admin, http.MethodDelete, "/api/v1/lineage/direct/"+edge, "")
	}, "lineage.changed orders customers edge removed")
	hears("edges in a batch", post("/api/v1/lineage/batch", []body{
		{"source": table("orders"), "target": table("customers"), "type": "DEPENDS_ON"},
		{"source": table("orders"), "target": table("customers"), "type": "DEPENDS_ON"},
	}), "lineage.changed orders customers edge added")

	// Through a pipeline's runs.
	const pipeline = "nightly"
	start := func() string {
		var run struct {
			RunID string `json:"run_id"`
		}
		r.ok(admin, http.StatusOK, http.MethodPost, "/api/v1/runs/start", body{"pipeline_name": pipeline, "source_name": "postgresql"}, &run)
		return run.RunID
	}
	ingest := func(assets []body, lineage []body) func() {
		return func() {
			run := start()
			post("/api/v1/runs/assets/batch", body{"pipeline_name": pipeline, "source_name": "postgresql", "run_id": run, "assets": assets, "lineage": lineage})()
			post("/api/v1/runs/complete", body{"run_id": run, "status": "completed"})()
		}
	}
	found := func(name, column string, rows int, tags ...string) body {
		return body{"name": name, "mrn": table(name), "type": "Table", "providers": []string{"PostgreSQL"}, "schema": body{"columns": column}, "metadata": body{"row_count": rows}, "tags": tags}
	}
	edge := []body{{"source": table("raw"), "target": table("clean"), "type": "FEEDS"}}
	const finished = "ingestion.finished postgresql nightly succeeded"
	hears("a first run", ingest([]body{found("raw", "id int", 1), found("clean", "id int", 1)}, edge),
		"asset.created raw", "asset.created clean", "lineage.changed raw clean edge added", finished)
	hears("a run that finds nothing new", ingest([]body{found("raw", "id int", 1), found("clean", "id int", 1)}, edge), finished)
	hears("a run that only counts more rows", ingest([]body{found("raw", "id int", 2), found("clean", "id int", 1)}, edge), finished)
	hears("a run that finds a new column", ingest([]body{found("raw", "id bigint", 2), found("clean", "id int", 1)}, edge), "asset.schema_changed raw changed: schema", finished)
	hears("a run that finds a new column and a tag", ingest([]body{found("raw", "id text", 2, "raw"), found("clean", "id int", 1)}, edge),
		"asset.schema_changed raw changed: schema", "asset.updated raw changed: tags", finished)
	hears("a run that no longer finds the edge", ingest([]body{found("raw", "id text", 2, "raw"), found("clean", "id int", 1)}, nil), "lineage.changed raw clean edge removed", finished)
	hears("a run that no longer finds an asset", ingest([]body{found("raw", "id text", 2, "raw")}, nil), "asset.deleted clean", finished)
	hears("a run that fails", func() {
		post("/api/v1/runs/complete", body{"run_id": start(), "status": "failed", "error": "no such host"})()
	}, "ingestion.finished postgresql nightly failed no such host")
	hears("a run that stopped reporting", func() {
		run := start()
		r.exec(`UPDATE runs SET started_at = now() - interval '2 hours' WHERE run_id = $1`, run)
		post("/api/v1/runs/cleanup", nil)()
		assert.Equal(t, http.StatusOK, r.call(admin, http.MethodPost, "/api/v1/runs/cleanup", "").Code, "and only once")
	}, "ingestion.finished postgresql nightly failed Run timed out - CLI may have been terminated")
	hears("a cancelled run, and a pipeline deleted with its assets", func() {
		post("/api/v1/runs/complete", body{"run_id": start(), "status": "cancelled"})()
		r.ok(admin, http.StatusOK, http.MethodDelete, "/api/v1/pipelines/"+pipeline, nil, nil)
	}, "asset.deleted raw")
	hears("a scheduled run whose plugin cannot start", func() {
		schedule := r.id(`INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, enabled) VALUES ('hourly', 'no-such-plugin', '', true) RETURNING id::text`)
		w := r.call(admin, http.MethodPost, "/api/v1/ingestion/schedules/"+schedule+"/trigger", "")
		require.Less(t, w.Code, 300, w.Body.String())
		require.Eventually(t, func() bool {
			return r.id(`SELECT status FROM ingestion_job_runs WHERE schedule_id = $1`, schedule) == "failed"
		}, 30*time.Second, 100*time.Millisecond)
	}, "ingestion.finished no-such-plugin hourly failed and why")

	// Through OpenLineage, whose datasets are only mentions until something describes them.
	dataset := func(name string) body {
		return body{"namespace": "postgres://db.example.com:5432", "name": "shop.public." + name}
	}
	job := func(kind string) func() {
		return post("/api/v1/lineage", body{
			"eventType": kind, "eventTime": "2026-12-22T09:00:00Z", "producer": "https://example.com", "schemaURL": "https://openlineage.io/spec/2-0-2/OpenLineage.json",
			"run": body{"runId": "0193f1c0-0000-7000-8000-000000000001"}, "job": body{"namespace": "shop", "name": "load"},
			"inputs": []body{dataset("landed")}, "outputs": []body{dataset("loaded")},
		})
	}
	hears("an OpenLineage event", job("START"), "asset.created load", "lineage.changed landed load edge added", "lineage.changed load loaded edge added")
	hears("the next one, which says the same, and a dataset its own pipeline describes", func() {
		job("COMPLETE")()
		mentioned := r.id(`SELECT mrn FROM assets WHERE is_stub AND name = 'landed'`)
		in := found("landed", "id int", 1)
		in["mrn"] = mentioned
		ingest([]body{in}, nil)()
	}, "asset.created landed", finished)

	// Through what reads the catalog's data.
	reader := mrn.New("Agent", "LangChain", "reader")
	hears("a reader's asset", do(http.StatusCreated, http.MethodPost, "/api/v1/assets", body{"name": "reader", "mrn": reader, "type": "Agent", "providers": []string{"LangChain"}}), "asset.created reader")
	hears("a read, seen twice", func() {
		for range 2 {
			w := r.call(admin, http.MethodPost, "/api/v1/agents/runs", encode(t, body{
				"agent_mrn": reader, "run_id": uuid.NewString(), "started_at": "2026-12-22T09:00:00Z", "status": "success", "observed_assets": []string{table("orders")},
			}))
			require.Less(t, w.Code, 300, w.Body.String())
		}
	}, "lineage.changed orders reader edge added")

	hears("an asset removed, with its edges", do(http.StatusNoContent, http.MethodDelete, "/api/v1/assets/"+url.PathEscape(id("orders")), nil), "asset.deleted orders")
	// The agents themselves are assets, so changing one changes the catalog
	hears("an agent paused, and then an asset removed", func() {
		require.Equal(t, http.StatusOK, r.call(admin, http.MethodPost, "/api/v1/tasks/"+listeners[1]+"/pause", "").Code)
		require.Eventually(t, func() bool {
			return r.id(`SELECT count(*)::text FROM assets WHERE mrn = $1`, asset.MarmotAgentMRN(listeners[1])) == "1"
		}, 10*time.Second, 100*time.Millisecond)
		r.ok(admin, http.StatusNoContent, http.MethodDelete, "/api/v1/assets/"+id("customers"), nil, nil)
	}, "asset.deleted customers")

	for _, event := range core.Events {
		assert.True(t, raised[event], "agents are offered %s, and nothing in Marmot raises it", event)
	}
}
