package lineage_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/runs"
)

// Written by a tester who did not write the change.

func olDrop(name string) ds {
	return withFacets(pgTable(name), map[string]any{"lifecycleStateChange": facet("https://openlineage.io/spec/facets/1-0-1/LifecycleStateChangeDatasetFacet.json", map[string]any{"lifecycleStateChange": "DROP"})})
}

func olRename(from, to string) ds {
	return withFacets(pgTable(to), map[string]any{"lifecycleStateChange": facet("https://openlineage.io/spec/facets/1-0-1/LifecycleStateChangeDatasetFacet.json", map[string]any{"lifecycleStateChange": "RENAME", "previousIdentifier": map[string]any{"namespace": pgNS, "name": "shop.public." + from}})})
}

func (h *olHarness) writeAll(name string) string {
	h.t.Helper()
	id := h.asset(pgMRN(name)).ID
	about := "Words on " + name
	_, err := h.assets.Update(h.ctx, id, asset.UpdateInput{UserDescription: &about})
	require.NoError(h.t, err)
	h.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ($1, $2, 'In pence')`, id, "of_"+name)
	h.exec(`INSERT INTO doc_pages (entity_type, entity_id, title) VALUES ('asset', $1, 'How it is made')`, pgMRN(name))
	return id
}

func (h *olHarness) holds(id string, names ...string) {
	h.t.Helper()
	for _, name := range names {
		assert.Len(h.t, h.query(`SELECT 1 FROM assets WHERE id = $1 AND user_description LIKE '%Words on ' || $2 || '%'`, id, name), 1, "description of "+name)
		assert.Len(h.t, h.query(`SELECT 1 FROM asset_field_annotations WHERE asset_id = $1 AND field_path = 'of_' || $2::text`, id, name), 1, "column of "+name)
	}
	assert.Len(h.t, h.query(`SELECT 1 FROM doc_pages p JOIN assets a ON a.mrn = p.entity_id WHERE a.id = $1`, id), len(names))
}

func plugged(names ...string) []runs.CreateAssetInput {
	var out []runs.CreateAssetInput
	for _, n := range names {
		m := pgMRN(n)
		out = append(out, runs.CreateAssetInput{Name: n, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}})
	}
	return out
}

func TestTester_RenamesKeepWords(t *testing.T) {
	t.Run("nothing at the new name", func(t *testing.T) {
		h := newHarness(t)
		run(h, "r1", "load", nil, []ds{pgTable("a")})
		id := h.writeAll("a")
		run(h, "r2", "rename", nil, []ds{olRename("a", "b")})
		assert.Equal(t, id, h.asset(pgMRN("b")).ID)
		h.holds(id, "a")
	})
	t.Run("words on both", func(t *testing.T) {
		h := newHarness(t)
		run(h, "r1", "load", nil, []ds{pgTable("a"), pgTable("b")})
		h.writeAll("a")
		h.writeAll("b")
		run(h, "r2", "rename", nil, []ds{olRename("a", "b")})
		h.holds(h.asset(pgMRN("b")).ID, "a", "b")
	})
	t.Run("a stub into a plugin's table", func(t *testing.T) {
		h := newHarness(t)
		run(h, "r1", "load", nil, []ds{pgTable("a")})
		h.writeAll("a")
		h.pluginRun("p", "postgresql", plugged("b"), nil)
		h.writeAll("b")
		run(h, "r2", "rename", nil, []ds{olRename("a", "b")})
		h.holds(h.asset(pgMRN("b")).ID, "a", "b")
	})
}

func TestTester_DropsBeforeAndAfterThePipeline(t *testing.T) {
	h := newHarness(t)
	h.pluginRun("p", "postgresql", plugged("kept", "plain", "stays"), nil)
	id := h.writeAll("kept")
	for i, step := range []func(){
		func() { run(h, "r1", "drop", nil, []ds{olDrop("kept")}) },
		func() { run(h, "r2", "load", nil, []ds{pgTable("kept")}) },
		func() { run(h, "r3", "drop", nil, []ds{olDrop("kept")}) },
	} {
		step()
		h.holds(id, "kept")
		assert.False(t, h.asset(pgMRN("kept")).IsStub, "step %d hides it from search", i)
	}
	// Events describe it too, so it goes with the last of the two.
	_, err := h.assets.Withdraw(h.ctx, id, "openlineage")
	require.NoError(t, err)
	h.pluginRun("p", "postgresql", plugged("stays"), nil)
	for _, drop := range []string{"r4", "r5"} {
		run(h, drop, "drop", nil, []ds{olDrop("kept"), olDrop("plain")})
		assert.NotContains(t, h.allMRNs(), pgMRN("kept"))
		assert.NotContains(t, h.allMRNs(), pgMRN("plain"))
	}
	h.pluginRun("p", "postgresql", plugged("kept", "stays"), nil)
	h.holds(id, "kept")
}

func TestTester_RepeatedDropsLeaveNothingNobodyWroteOn(t *testing.T) {
	h := newHarness(t)
	for _, id := range []string{"r1", "r2", "r3"} {
		run(h, id, "load", nil, []ds{pgTable("tmp")})
		run(h, id+"d", "drop", nil, []ds{olDrop("tmp")})
		run(h, id+"e", "drop", nil, []ds{olDrop("tmp")})
		assert.NotContains(t, h.allMRNs(), pgMRN("tmp"))
	}
}

func TestTester_ADropAfterTheWordsAreTakenBack(t *testing.T) {
	h := newHarness(t)
	run(h, "r1", "load", nil, []ds{pgTable("tmp")})
	about := "mine"
	id := h.asset(pgMRN("tmp")).ID
	_, err := h.assets.Update(h.ctx, id, asset.UpdateInput{UserDescription: &about})
	require.NoError(t, err)
	run(h, "r2", "drop", nil, []ds{olDrop("tmp")})
	about = ""
	_, err = h.assets.Update(h.ctx, id, asset.UpdateInput{UserDescription: &about})
	require.NoError(t, err)
	run(h, "r3", "drop", nil, []ds{olDrop("tmp")})
	assert.NotContains(t, h.allMRNs(), pgMRN("tmp"))
}
