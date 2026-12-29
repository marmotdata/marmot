package monday

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hides are the ways a board, or the Marketing workspace it is moved to, is not for the whole account.
var hides = map[string]func(f *fake, id string){
	"private":                      func(f *fake, id string) { f.board(id)["board_kind"] = "private" },
	"shareable":                    func(f *fake, id string) { f.board(id)["board_kind"] = "share" },
	"not sent":                     func(f *fake, id string) { delete(f.board(id), "board_kind") },
	"closed workspace":             func(f *fake, id string) { f.board(id)["workspace_id"] = "1002"; f.workspaces[1]["kind"] = "closed" },
	"workspace not sent":           func(f *fake, id string) { f.board(id)["workspace_id"] = "1999" },
	"workspace of an unknown kind": func(f *fake, id string) { f.board(id)["workspace_id"] = "1002"; delete(f.workspaces[1], "kind") },
}

func TestToolsAnswerForAnItemOnAHiddenBoardAsForNone(t *testing.T) {
	for name, hide := range hides {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			hide(f, "2003")
			for tool, params := range map[string]map[string]any{toolArchiveItem: {}, toolAddUpdate: {"body": "x"}, toolChangeStatus: {"column_id": "status", "label": "Done"}} {
				plan := func(id string) error {
					params["item_id"] = id
					_, err := f.source().PlanTool(t.Context(), toolsConfig, req(tool, params, ""))
					return err
				}
				hidden, absent := plan("5003"), plan("5999")
				require.Error(t, hidden)
				assert.Equal(t, "NotFound", codeOf(hidden))
				assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see")
				assert.Equal(t, strings.ReplaceAll(absent.Error(), "5999", "5003"), hidden.Error())
			}
			named := pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"boards": []any{"2003"}}}
			_, err := f.source().PlanTool(t.Context(), named, req(toolAddUpdate, map[string]any{"item_id": "5003", "body": "x"}, ""))
			assert.NoError(t, err, "tools.boards names the board")
		})
	}
}

func TestToolsAndPreviewReadABoardOfTheMainWorkspace(t *testing.T) {
	for name, id := range mainWorkspaces {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.unlisted = mainWorkspace()
			f.board("2001")["workspace_id"], f.board("2002")["workspace_id"] = id, id
			_, err := f.source().PlanTool(t.Context(), toolsConfig, req(toolAddUpdate, map[string]any{"item_id": "5001", "body": "x"}, ""))
			require.NoError(t, err)
			cols, _, err := f.source().FetchSampleData(t.Context(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, boardAsset("2001", ""))
			require.NoError(t, err)
			assert.Contains(t, cols, "Datasets", "the column that shows items of the other board stays")
		})
	}
}

func TestPreviewLeavesOutHiddenBoards(t *testing.T) {
	config := pluginsdk.RawConfig{"token": testToken, "enable_preview": true}
	for name, hide := range hides {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			hide(f, "2001")
			_, _, hidden := f.source().FetchSampleData(t.Context(), config, boardAsset("2001", "1001"))
			_, _, absent := f.source().FetchSampleData(t.Context(), config, boardAsset("2999", "1001"))
			require.Error(t, hidden)
			assert.Equal(t, "NotFound", codeOf(hidden))
			assert.Equal(t, strings.ReplaceAll(absent.Error(), "2999", "2001"), hidden.Error())
			assert.Nil(t, f.last("MarmotPreviewItems"), "its items are not even read")

			f = newFake(t)
			hide(f, "2002")
			cols, rows, err := f.source().FetchSampleData(t.Context(), config, boardAsset("2001", "1001"))
			require.NoError(t, err)
			assert.Equal(t, []string{"Name", "Status", "Owner"}, cols, "the columns that show items of the hidden board go")
			assert.Equal(t, []any{"Orders load failed", "Working on it", "Ada Lovelace"}, rows[0])
			assert.Equal(t, []any{"status", "person"}, f.last("MarmotPreviewItems").Vars["columns"])
		})
	}
}

func TestPreviewRefusesWhenTheLinkedBoardsCannotBeRead(t *testing.T) {
	f := newFake(t)
	f.failOp["MarmotLinkedBoards"] = "no"
	_, _, err := f.source().FetchSampleData(t.Context(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, boardAsset("2001", "1001"))
	require.Error(t, err)
	assert.Nil(t, f.last("MarmotPreviewItems"))
}

func TestAMissingScopeIsNamed(t *testing.T) {
	const named = "The connection may lack a permission: it needs workspaces:read"
	f := newFake(t)
	f.noScope = map[string]bool{"MarmotToolItem": true, "MarmotPreviewColumns": true}
	_, err := f.source().PlanTool(t.Context(), toolsConfig, req(toolAddUpdate, map[string]any{"item_id": "5001", "body": "x"}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err))
	assert.ErrorContains(t, err, named)
	_, _, err = f.source().FetchSampleData(t.Context(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, boardAsset("2001", "1001"))
	assert.ErrorContains(t, err, named)
}
