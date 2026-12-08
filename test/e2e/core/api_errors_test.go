//go:build e2e

package core

import (
	"net/http"
	"testing"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// TestAPIMalformedRunIDIsNotFound asks for, cancels and lists the entities of a job run by an id that is not a UUID, which must answer 404 like any other id that names no run, not 500.
func TestAPIMalformedRunIDIsNotFound(t *testing.T) {
	c := harness.NewClient(t)
	for _, req := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/ingestion/runs/not-a-uuid"},
		{http.MethodPost, "/api/v1/ingestion/runs/not-a-uuid/cancel"},
		{http.MethodGet, "/api/v1/ingestion/runs/not-a-uuid/entities"},
	} {
		if r := c.Do(t, req.method, req.path, nil); r.Status != http.StatusNotFound {
			t.Errorf("%s %s answered %d, want 404: %s", req.method, req.path, r.Status, r.Body)
		}
	}
}

// TestAPILineageBatchReportsFailedEdges sends a lineage batch in which one edge's source is an asset that does not exist; the response must carry a result for every edge sent, with the bad one marked failed, so a caller can tell a failed edge from one it never sent.
func TestAPILineageBatchReportsFailedEdges(t *testing.T) {
	c := harness.NewClient(t)
	up := createAsset(t, c, map[string]any{"name": uniq("lbup"), "type": "Table", "providers": []string{"E2E"}})
	down := createAsset(t, c, map[string]any{"name": uniq("lbdown"), "type": "Table", "providers": []string{"E2E"}})
	missing := "mrn://asset/table/e2e/" + uniq("lbmissing")

	var results []struct {
		Edge struct {
			Source string `json:"source"`
			Target string `json:"target"`
		} `json:"edge"`
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/lineage/batch", []map[string]any{
		{"source": *up.MRN, "target": *down.MRN, "type": "DIRECT"},
		{"source": missing, "target": *down.MRN, "type": "DIRECT"},
	}, http.StatusOK, &results)

	if len(results) != 2 {
		t.Fatalf("got %d results for 2 edges: %+v", len(results), results)
	}
	if results[0].Status != "created" {
		t.Errorf("edge between existing assets: status %q, want created", results[0].Status)
	}
	if results[1].Edge.Source != missing || results[1].Status != "failed" || results[1].Error == "" {
		t.Errorf("edge from a missing asset: %+v, want status failed with an error", results[1])
	}
}
