package lineage_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
)

func twoTables(h *olHarness) []runs.CreateAssetInput {
	var out []runs.CreateAssetInput
	for _, name := range []string{"raw", "clean"} {
		m := pgMRN(name)
		out = append(out, runs.CreateAssetInput{Name: "shop.public." + name, Type: "Table", Providers: []string{"PostgreSQL"}, MRN: &m})
	}
	h.pluginRun("tables", "postgresql", out, nil)
	return out
}

// Whatever was said first, a reader that takes the first link between two assets learns what flows.
func TestWhatFlowsBetweenTwoAssetsComesFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	twoTables(h)
	source, target := pgMRN("raw"), pgMRN("clean")
	var want []string
	for _, kind := range []string{"CONTAINS", "ZZZ", "DEPLOYS", "", "REFERENCES", "FOREIGN_KEY", "DEPENDS_ON", "FEEDS"} {
		_, err := h.lineage.CreateDeclaredLineage(h.ctx, source, target, kind, "", "somebody", nil)
		require.NoError(t, err)
	}
	require.NoError(t, h.lineage.BatchObservedLineage(h.ctx, []lineage.ObservedEdge{{Source: source, Target: target, Type: "AGENT_LOOKUP"}, {Source: source, Target: target, Type: "FEEDS"}}))
	resp, err := h.lineage.GetAssetLineage(h.ctx, h.asset(source).ID, 3, "both")
	require.NoError(t, err)
	assert.Len(t, resp.Nodes, 2)
	for _, e := range resp.Edges {
		want = append(want, e.Origin+" "+e.Type)
	}
	require.Len(t, want, 10)
	assert.Equal(t, []string{"declared FEEDS", "declared DEPENDS_ON", "declared DIRECT"}, want[:3])
	assert.ElementsMatch(t, []string{"declared DEPLOYS", "declared ZZZ"}, want[3:5])
	assert.Equal(t, []string{"declared FOREIGN_KEY", "declared REFERENCES", "declared CONTAINS", "observed FEEDS", "observed AGENT_LOOKUP"}, want[5:])
}

// A job's columns go on the link that says data flows, and on one of their own beside a link that doesn't.
func TestAJobsColumnsGoOnTheLinkThatFlows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ there, want string }{{"FEEDS", "FEEDS"}, {"DEPENDS_ON", "DEPENDS_ON"}, {"DEPLOYS", "DIRECT"}, {"CONTAINS", "DIRECT"}} {
		t.Run(tc.there, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.pluginRun("links", "postgresql", twoTables(h), []runs.LineageInput{{Source: pgMRN("raw"), Target: pgMRN("clean"), Type: tc.there}})
			out := withFacets(pgTable("clean"), map[string]any{"columnLineage": facet("ColumnLineageDatasetFacet", map[string]any{"fields": map[string]any{
				"id": map[string]any{"inputFields": []any{map[string]any{"namespace": pgNS, "name": "shop.public.raw", "field": "id"}}},
			}})})
			for i := range 2 {
				h.sendJSON(runEvent("COMPLETE", fmt.Sprintf("01900000-0000-7000-8000-00000000000%d", i), "load", []ds{pgTable("raw")}, []ds{out}))
			}
			var with, all []string
			for _, row := range h.query(`SELECT type, column_lineage IS NOT NULL AS columns FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2 ORDER BY type`, pgMRN("raw"), pgMRN("clean")) {
				all = append(all, row["type"].(string))
				if row["columns"].(bool) {
					with = append(with, row["type"].(string))
				}
			}
			assert.Equal(t, []string{tc.want}, with)
			assert.Contains(t, all, tc.there)
			if tc.want == tc.there {
				assert.Len(t, all, 1)
			}
		})
	}
}
