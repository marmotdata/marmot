package trello

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const absentID = "ab00000000000000000000ff"

var privatePrefs = map[string]any{
	"private":        map[string]any{"permissionLevel": "private"},
	"unknown level":  map[string]any{"permissionLevel": "something new"},
	"no level":       map[string]any{},
	"no preferences": nil,
}

func TestToolsAnswerForAPrivateBoardAsForNone(t *testing.T) {
	for name, prefs := range privatePrefs {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.board(bCal)["prefs"] = prefs
			plans := map[string]func(id string) error{
				"comment on a card": func(id string) error {
					_, err := f.source().PlanTool(t.Context(), toolsConfig(f), req(toolAddComment, map[string]any{"card_id": id, "text": "x"}, ""))
					return err
				},
				"move a card": func(id string) error {
					_, err := f.source().PlanTool(t.Context(), toolsConfig(f), req(toolMoveCard, map[string]any{"card_id": id, "list_id": lDone}, ""))
					return err
				},
				"archive a card": func(id string) error {
					_, err := f.source().PlanTool(t.Context(), toolsConfig(f), req(toolArchiveCard, map[string]any{"card_id": id, "receipt": receipt(testToken, id)}, ""))
					return err
				},
				"create in a list": func(id string) error {
					_, err := f.source().PlanTool(t.Context(), toolsConfig(f), req(toolCreateCard, map[string]any{"board_id": bInc, "list_id": id, "name": "x"}, ""))
					return err
				},
				"move to a list": func(id string) error {
					_, err := f.source().PlanTool(t.Context(), toolsConfig(f), req(toolMoveCard, map[string]any{"card_id": cardOne, "list_id": id}, ""))
					return err
				},
			}
			for what, plan := range plans {
				id := cardCal
				if strings.HasSuffix(what, "list") {
					id = lCal
				}
				hidden, absent := plan(id), plan(absentID)
				require.Error(t, hidden, what)
				assert.Equal(t, "NotFound", codeOf(hidden), what)
				assert.Equal(t, strings.ReplaceAll(absent.Error(), absentID, id), hidden.Error(), what)
			}
			named := f.config(map[string]any{"tools": map[string]any{"boards": []any{bCal}}})
			_, err := f.source().PlanTool(t.Context(), named, req(toolAddComment, map[string]any{"card_id": cardCal, "text": "x"}, ""))
			assert.NoError(t, err, "tools.boards names the board")
		})
	}
}

func TestToolsNameNothingWhenTheBoardCannotBeRead(t *testing.T) {
	f := newFake(t)
	f.fail["/boards/"+bCal] = http.StatusForbidden
	_, err := f.source().PlanTool(t.Context(), toolsConfig(f), req(toolAddComment, map[string]any{"card_id": cardCal, "text": "x"}, ""))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "is on board")
}

func TestPreviewLeavesOutPrivateBoards(t *testing.T) {
	for name, prefs := range privatePrefs {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.board(bInc)["prefs"] = prefs
			for _, config := range []map[string]any{{"enable_preview": true}, {"enable_preview": true, "workspaces": []any{"marketing"}}} {
				_, _, hidden := f.source().FetchSampleData(t.Context(), f.config(config), boardAsset(bInc))
				_, _, absent := f.source().FetchSampleData(t.Context(), f.config(config), boardAsset(absentID))
				require.Error(t, hidden)
				assert.Equal(t, "NotFound", codeOf(hidden))
				assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see")
				assert.Equal(t, strings.ReplaceAll(absent.Error(), absentID, bInc), hidden.Error())
			}
			assert.Nil(t, f.last("GET", "/boards/"+bInc+"/cards/open"), "its cards are not even read")
		})
	}
}
