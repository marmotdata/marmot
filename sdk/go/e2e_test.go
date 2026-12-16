package marmot

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/sdk/go/internal/gen/client/pipelines"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/client/runs"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

// e2eTarget reads the end-to-end env file that MARMOT_E2E_TARGET names (test/e2e/README.md, Targets) and skips the test when it is unset, so a plain go test never reaches a server.
func e2eTarget(t *testing.T) map[string]string {
	t.Helper()
	path := os.Getenv("MARMOT_E2E_TARGET")
	if path == "" {
		t.Skip("MARMOT_E2E_TARGET is not set; the smoke test runs only against a real Marmot")
	}
	f, err := os.Open(path) //nolint:gosec // the caller names its own env file
	if err != nil {
		t.Fatalf("opening the target env file: %v", err)
	}
	defer f.Close()
	vars := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			vars[k] = v
		}
	}
	if vars["MARMOT_URL"] == "" || (vars["MARMOT_API_KEY"] == "" && vars["MARMOT_TOKEN"] == "") {
		t.Fatalf("%s needs MARMOT_URL and MARMOT_API_KEY or MARMOT_TOKEN", path)
	}
	return vars
}

// TestE2ESmoke drives the SDK through the calls most integrations make against a real Marmot: authenticate, create, read, search, lineage, a batch ingest through a run and deletion of everything it made. Each step is a subtest so a runner can report them one by one; a step whose input an earlier step failed to make fails rather than skips.
func TestE2ESmoke(t *testing.T) {
	env := e2eTarget(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, err := NewClient(ClientOptions{Host: env["MARMOT_URL"], APIKey: env["MARMOT_API_KEY"], Token: env["MARMOT_TOKEN"]})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	word := "sdkgo" + strings.ToLower(rand.Text()[:12])
	// The second asset's name shares no word with the first, so a search for the first must leave it out.
	table, dash := word+"_orders", "sdkgorev"+strings.ToLower(rand.Text()[:12])+"_revenue"
	tableMRN, dashMRN := "mrn://asset/table/postgresql/"+table, "mrn://asset/dashboard/metabase/"+dash
	pipeline := word + "-pipeline"
	batchMRNs := []string{"mrn://asset/table/postgresql/" + word + "_b1", "mrn://asset/topic/kafka/" + word + "_b2"}
	var tableID, dashID, edgeID string
	pipelineMade := false
	t.Cleanup(func() {
		// Best effort, for a run that stopped half way; the delete step asserts the same calls.
		bg := context.Background()
		for _, id := range []string{tableID, dashID} {
			if id != "" {
				_ = c.Assets.Delete(bg, id)
			}
		}
		if pipelineMade {
			_, _ = c.Assets.gen.Pipelines.DeletePipelinesPipelineName(pipelines.NewDeletePipelinesPipelineNameParams().WithContext(bg).WithPipelineName(pipeline), nil)
		}
	})
	need := func(t *testing.T, v string, what string) {
		t.Helper()
		if v == "" {
			t.Fatalf("an earlier step did not make %s", what)
		}
	}

	t.Run("authenticate", func(t *testing.T) {
		me, err := c.Users.Me(ctx)
		if err != nil {
			t.Fatalf("Users.Me: %v", err)
		}
		if want := env["MARMOT_ADMIN_USER"]; want != "" && me.Username != want {
			t.Fatalf("Users.Me username: got %q, want %q", me.Username, want)
		}
		if me.ID == "" {
			t.Fatalf("Users.Me returned no id")
		}
	})

	t.Run("create", func(t *testing.T) {
		a, err := c.Assets.Create(ctx, CreateAssetInput{Name: table, Type: "Table", Providers: []string{"PostgreSQL"}, Description: "Orders for " + word, Tags: []string{word + "-gold"}})
		if err != nil {
			t.Fatalf("Assets.Create: %v", err)
		}
		tableID = a.ID
		got := fmt.Sprint(a.Name, "|", a.Type, "|", a.Mrn, "|", a.Providers, "|", a.Tags)
		want := fmt.Sprint(table, "|Table|", tableMRN, "|", []string{"PostgreSQL"}, "|", []string{word + "-gold"})
		if got != want || a.ID == "" {
			t.Fatalf("created asset: got %s (id %q), want %s", got, a.ID, want)
		}
		// The second asset, the lineage target, exists before the search so the search has something it must leave out.
		d, err := c.Assets.Create(ctx, CreateAssetInput{Name: dash, Type: "Dashboard", Providers: []string{"Metabase"}})
		if err != nil {
			t.Fatalf("Assets.Create (second asset): %v", err)
		}
		dashID = d.ID
		if d.Mrn != dashMRN || d.ID == "" {
			t.Fatalf("second asset: got id=%q mrn=%q, want mrn %q", d.ID, d.Mrn, dashMRN)
		}
	})

	t.Run("read", func(t *testing.T) {
		need(t, tableID, "the asset")
		a, err := c.Assets.Get(ctx, tableID)
		if err != nil {
			t.Fatalf("Assets.Get: %v", err)
		}
		if a.ID != tableID || a.Name != table || a.Mrn != tableMRN || a.Description != "Orders for "+word || !slices.Equal(a.Tags, []string{word + "-gold"}) {
			t.Fatalf("read back: got id=%q name=%q mrn=%q description=%q tags=%v", a.ID, a.Name, a.Mrn, a.Description, a.Tags)
		}
	})

	t.Run("search", func(t *testing.T) {
		need(t, tableID, "the asset")
		res, err := c.Search.Query(ctx, table, SearchOptions{Types: []string{"asset"}})
		if err != nil {
			t.Fatalf("Search.Query: %v", err)
		}
		var got []string
		for _, r := range res.Results {
			got = append(got, string(r.Type)+" "+r.ID+" "+r.Name)
		}
		if want := []string{"asset " + tableID + " " + table}; !slices.Equal(got, want) {
			t.Fatalf("search %q: got %v, want %v", table, got, want)
		}
	})

	t.Run("lineage", func(t *testing.T) {
		need(t, tableID, "the asset")
		need(t, dashID, "the second asset")
		e, err := c.Lineage.Write(ctx, WriteEdgeInput{Source: tableMRN, Target: dashMRN})
		if err != nil {
			t.Fatalf("Lineage.Write: %v", err)
		}
		edgeID = e.ID
		if e.ID == "" || e.Source != tableMRN || e.Target != dashMRN || e.Type != "DIRECT" {
			t.Fatalf("written edge: got id=%q %s -> %s type %q", e.ID, e.Source, e.Target, e.Type)
		}
		g, err := c.Lineage.Downstream(ctx, tableID, LineageOptions{})
		if err != nil {
			t.Fatalf("Lineage.Downstream: %v", err)
		}
		var edges, nodes []string
		for _, x := range g.Edges {
			edges = append(edges, x.ID+" "+x.Source+" -> "+x.Target+" "+x.Type)
		}
		for _, n := range g.Nodes {
			nodes = append(nodes, fmt.Sprintf("%s depth %d", n.ID, n.Depth))
		}
		slices.Sort(nodes)
		if want := []string{edgeID + " " + tableMRN + " -> " + dashMRN + " DIRECT"}; !slices.Equal(edges, want) {
			t.Fatalf("lineage edges: got %v, want %v", edges, want)
		}
		if want := []string{dashMRN + " depth 1", tableMRN + " depth 0"}; !slices.Equal(nodes, want) {
			t.Fatalf("lineage nodes: got %v, want %v", nodes, want)
		}
	})

	t.Run("batch", func(t *testing.T) {
		gen := c.Assets.gen
		source := "sdk-go"
		start, err := gen.Runs.PostRunsStart(runs.NewPostRunsStartParams().WithContext(ctx).WithRequest(&models.StartRunRequest{PipelineName: &pipeline, SourceName: &source, Config: map[string]any{}}), nil)
		if err != nil {
			t.Fatalf("starting a run: %v", mapErr(err))
		}
		pipelineMade = true
		runID := start.Payload.RunID
		if runID == "" || start.Payload.Status != models.RunStatusRunning || start.Payload.PipelineName != pipeline {
			t.Fatalf("started run: got run_id=%q status=%q pipeline=%q", runID, start.Payload.Status, start.Payload.PipelineName)
		}
		req := &models.BatchCreateRequest{PipelineName: &pipeline, SourceName: &source, RunID: &runID, Assets: []*models.RunCreateAssetRequest{
			{Name: word + "_b1", Mrn: batchMRNs[0], Type: "Table", Providers: []string{"PostgreSQL"}},
			{Name: word + "_b2", Type: "Topic", Providers: []string{"Kafka"}},
		}}
		batch, err := gen.Runs.PostRunsAssetsBatch(runs.NewPostRunsAssetsBatchParams().WithContext(ctx).WithRequest(req), nil)
		if err != nil {
			t.Fatalf("batch ingest: %v", mapErr(err))
		}
		var got []string
		for _, r := range batch.Payload.Assets {
			got = append(got, r.Mrn+" "+r.Status+" "+r.Error)
		}
		if want := []string{batchMRNs[0] + " created ", batchMRNs[1] + " created "}; !slices.Equal(got, want) {
			t.Fatalf("batch results: got %q, want %q", got, want)
		}
		status := models.RunStatusCompleted
		if _, err := gen.Runs.PostRunsComplete(runs.NewPostRunsCompleteParams().WithContext(ctx).WithRequest(&models.CompleteRunRequest{RunID: &runID, Status: &status}), nil); err != nil {
			t.Fatalf("completing the run: %v", mapErr(err))
		}
		for i, m := range batchMRNs {
			ref, err := c.Assets.ResolveMRN(ctx, m)
			if err != nil {
				t.Fatalf("ResolveMRN %s: %v", m, err)
			}
			a, err := c.Assets.Get(ctx, ref.ID)
			if err != nil {
				t.Fatalf("Assets.Get %s: %v", m, err)
			}
			if want := fmt.Sprintf("%s_b%d", word, i+1); a.Name != want || a.Mrn != m {
				t.Fatalf("batch asset %d: got name=%q mrn=%q, want %q %q", i+1, a.Name, a.Mrn, want, m)
			}
		}
	})

	t.Run("delete", func(t *testing.T) {
		need(t, tableID, "the asset")
		need(t, dashID, "the second asset")
		need(t, edgeID, "the edge")
		for _, id := range []string{tableID, dashID} {
			if err := c.Assets.Delete(ctx, id); err != nil {
				t.Fatalf("Assets.Delete %s: %v", id, err)
			}
			if _, err := c.Assets.Get(ctx, id); !IsNotFound(err) {
				t.Fatalf("Assets.Get after delete %s: got %v, want a NotFoundError", id, err)
			}
		}
		tableID, dashID = "", ""
		if _, err := c.Lineage.Edge(ctx, edgeID); !IsNotFound(err) {
			t.Fatalf("Lineage.Edge after deleting both ends: got %v, want a NotFoundError", err)
		}
		if !pipelineMade {
			t.Fatalf("the batch step made no pipeline to delete")
		}
		res, err := c.Assets.gen.Pipelines.DeletePipelinesPipelineName(pipelines.NewDeletePipelinesPipelineNameParams().WithContext(ctx).WithPipelineName(pipeline), nil)
		if err != nil {
			t.Fatalf("deleting the pipeline: %v", mapErr(err))
		}
		pipelineMade = false
		got := slices.Clone(res.Payload.DeletedEntityMrns)
		slices.Sort(got)
		if res.Payload.AssetsDeleted != 2 || !slices.Equal(got, batchMRNs) {
			t.Fatalf("pipeline delete: got assets_deleted=%d mrns=%v, want 2 %v", res.Payload.AssetsDeleted, got, batchMRNs)
		}
		for _, m := range batchMRNs {
			if _, err := c.Assets.ResolveMRN(ctx, m); !IsNotFound(err) {
				t.Fatalf("ResolveMRN %s after the pipeline delete: got %v, want a NotFoundError", m, err)
			}
		}
	})
}
