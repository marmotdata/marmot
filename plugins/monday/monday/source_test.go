package monday

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	mrnIncidents = "mrn://asset/board/monday/2001"
	mrnDatasets  = "mrn://asset/board/monday/2002"
	mrnCalendar  = "mrn://asset/board/monday/2003"
	mrnDataWS    = "mrn://asset/workspace/monday/1001"
	mrnMarketWS  = "mrn://asset/workspace/monday/1002"
)

func assetByMRN(t *testing.T, r *pluginsdk.DiscoveryResult, mrn string) pluginsdk.Asset {
	t.Helper()
	for _, a := range r.Assets {
		if *a.MRN == mrn {
			return a
		}
	}
	t.Fatalf("no asset %s", mrn)
	return pluginsdk.Asset{}
}

func columnsOf(t *testing.T, a pluginsdk.Asset) []map[string]any {
	t.Helper()
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &cols))
	return cols
}

func edgeSet(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.LineageEdge {
	out := map[string]pluginsdk.LineageEdge{}
	for _, e := range r.Lineage {
		out[e.Source+" -> "+e.Target+" "+e.Type] = e
	}
	return out
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"token": testToken, "workspaces": []any{"1001"}, "tools": map[string]any{"boards": []any{"2001"}}})
	require.NoError(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"token": testToken, "workspaces": []any{"Data Platform"}})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"boards": []any{"incidents"}}})
	assert.Error(t, err)

	config, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	assert.False(t, config.EnablePreview, "the preview defaults to off")
}

func TestCredential(t *testing.T) {
	_, err := (&Config{Connection: "conn"}).credential()
	assert.ErrorIs(t, err, errConnectionNotExchanged)
	_, err = (&Config{}).credential()
	assert.Error(t, err)
	tok, err := (&Config{Connection: "conn", Token: "oauth"}).credential()
	require.NoError(t, err)
	assert.Equal(t, "oauth", tok)
}

func TestMetaConfigFields(t *testing.T) {
	spec := map[string]pluginsdk.ConfigField{}
	for _, f := range Meta().ConfigSpec {
		spec[f.Name] = f
	}
	assert.True(t, spec["token"].Sensitive)
	assert.True(t, spec["connection"].Sensitive)
	assert.True(t, spec["connection"].Hidden)
	assert.NotNil(t, spec["token"].ShowWhen, "the token is asked for only without a connection")
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, pluginsdk.RawConfig{"token": testToken, "tags": []any{"monday"}})

	assert.Equal(t, []string{"MarmotWorkspaces", "MarmotBoards"}, f.ops())
	first := f.last("MarmotBoards")
	assert.Equal(t, testToken, first.Auth, "the token goes as the bare Authorization header")
	assert.Equal(t, apiVersion, first.Version)
	assert.Equal(t, "marmot-plugin-monday", first.Agent)

	// 2 workspaces and 3 boards; the subitems board and the document are not catalogued.
	require.Len(t, r.Assets, 5)

	ws := assetByMRN(t, r, mrnDataWS)
	assert.Equal(t, "Data Platform", *ws.Name)
	assert.Equal(t, "Pipelines and datasets.", *ws.Description)
	assert.Equal(t, map[string]any{"workspace_id": "1001", "kind": "open", "created_at": "2025-03-01"}, ws.Metadata)
	assert.Equal(t, []string{"monday"}, ws.Tags)
	assert.Nil(t, assetByMRN(t, r, mrnMarketWS).Description)

	inc := assetByMRN(t, r, mrnIncidents)
	assert.Equal(t, "Board", inc.Type)
	assert.Equal(t, "Pipeline incidents", *inc.Name)
	assert.Equal(t, "Every pipeline incident. One item per incident.", *inc.Description)
	assert.Equal(t, map[string]any{
		"board_id": "2001", "workspace": "Data Platform", "workspace_id": "1001", "board_kind": "public", "state": "active",
		"board_folder": "Operations", "board_folder_id": "3001", "item_terminology": "Incident", "url": "https://example.monday.com/boards/2001",
		"owners": []string{"Ada Lovelace"}, "groups": []string{"Open", "Resolved"},
		"connected_boards": []string{"2002"}, "mirrored_boards": []string{"2002"},
	}, inc.Metadata)
	require.Len(t, inc.ExternalLinks, 1)
	assert.Equal(t, "https://example.monday.com/boards/2001", inc.ExternalLinks[0].URL)

	cols := columnsOf(t, inc)
	require.Len(t, cols, 6, "the archived column is left out")
	assert.Equal(t, map[string]any{"column_name": "Name", "data_type": "name", "is_nullable": true, "column_id": "name"}, cols[0])
	assert.Equal(t, map[string]any{
		"column_name": "Status", "data_type": "status", "is_nullable": true, "description": "Where the incident stands", "column_id": "status",
		"labels": []any{"Working on it", "Done", "Stuck"},
	}, cols[1], "a deactivated label is left out")
	assert.Equal(t, map[string]any{"column_name": "Datasets", "data_type": "board_relation", "is_nullable": true, "column_id": "connect_boards", "connected_boards": []any{"2002"}}, cols[4])
	assert.Equal(t, map[string]any{"column_name": "Dataset tier", "data_type": "mirror", "is_nullable": true, "column_id": "mirror", "connected_boards": []any{"2002"}, "relation_columns": []any{"Datasets"}}, cols[5])

	cal := assetByMRN(t, r, mrnCalendar)
	assert.NotContains(t, cal.Metadata, "owners")
	assert.NotContains(t, cal.Metadata, "groups")
	assert.Equal(t, []string{"9999"}, cal.Metadata["connected_boards"], "a link to a board outside the run is kept as metadata")
	calCols := columnsOf(t, cal)
	assert.Len(t, calCols[1]["labels"], maxLabels)
	assert.Equal(t, true, calCols[1]["labels_truncated"])
	assert.Equal(t, "Notes (text)", calCols[2]["column_name"], "duplicate titles are told apart by column ID")
	assert.Equal(t, "Notes (text0)", calCols[3]["column_name"])

	edges := edgeSet(r)
	assert.Len(t, edges, 5)
	assert.Contains(t, edges, mrnDataWS+" -> "+mrnIncidents+" CONTAINS")
	assert.Contains(t, edges, mrnDataWS+" -> "+mrnDatasets+" CONTAINS")
	assert.Contains(t, edges, mrnMarketWS+" -> "+mrnCalendar+" CONTAINS")
	assert.Contains(t, edges, mrnIncidents+" -> "+mrnDatasets+" REFERENCES")
	dep, ok := edges[mrnDatasets+" -> "+mrnIncidents+" DEPENDS_ON"]
	require.True(t, ok, "the mirror column depends on its source board")
	assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"Tier"}, ToColumn: "Dataset tier", Transform: "mirror"}}, dep.ColumnLineage)
	assert.NotContains(t, edges, mrnDatasets+" -> "+mrnIncidents+" REFERENCES", "the two-way link is shadowed by the mirror's DEPENDS_ON")

	require.Len(t, r.Documentation, 1)
	assert.Equal(t, mrnIncidents, r.Documentation[0].MRN)
	assert.Equal(t, "Every pipeline incident.\nOne item per incident.", r.Documentation[0].Content)
}

// TestDiscoveryReadsNoContent is the privacy check: discovery asks only for structure, so item values, updates and people's emails cannot reach the catalog.
func TestDiscoveryReadsNoContent(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, pluginsdk.RawConfig{"token": testToken})
	for _, req := range f.requests {
		for _, banned := range []string{"items", "column_values", "updates", "email", "phone", "activity_logs"} {
			assert.NotRegexp(t, `\b`+banned+`\b`, req.Query, "%s asks for %s", req.Operation, banned)
		}
	}
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "trap@private.example")
	assert.NotContains(t, string(raw), "Orders load failed")
}

func TestDiscoverWorkspaceFilter(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, pluginsdk.RawConfig{"token": testToken, "workspaces": []any{"1002"}})
	assert.Equal(t, []string{"MarmotWorkspacesByID", "MarmotBoardsIn"}, f.ops())
	assert.Equal(t, []any{"1002"}, f.last("MarmotBoardsIn").Vars["workspaceIds"])
	require.Len(t, r.Assets, 2)

	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "workspaces": []any{"1009"}})
	assert.ErrorContains(t, err, "workspace 1009 is not one the monday.com token can see")
}

func TestDiscoverPagesBoards(t *testing.T) {
	f := newFake(t)
	// The plugin asks for 25 boards a page, so 35 boards take two pages.
	for i := range 30 {
		id := strconv.Itoa(6000 + i)
		f.boards = append(f.boards, map[string]any{"id": id, "name": "Board " + id, "board_kind": "public", "type": "board", "state": "active", "workspace_id": "1001", "columns": []any{}, "groups": []any{}, "owners": []any{}})
	}
	r := discover(t, f, pluginsdk.RawConfig{"token": testToken})
	assert.Equal(t, []string{"MarmotWorkspaces", "MarmotBoards", "MarmotBoards"}, f.ops())
	assert.Len(t, r.Assets, 2+3+30)
}

func TestDiscoverFailsOnAnyRead(t *testing.T) {
	f := newFake(t)
	f.failOp["MarmotBoards"] = "User unauthorized to perform action"
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken})
	assert.ErrorContains(t, err, "User unauthorized to perform action")

	f = newFake(t)
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": "wrong"})
	assert.Error(t, err)
	assert.Equal(t, 401, statusOf(err))
	assert.NotContains(t, err.Error(), "wrong", "the token never appears in an error")
}
