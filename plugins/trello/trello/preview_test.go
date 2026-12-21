package trello

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boardAsset(id string) *pluginsdk.Asset {
	return &pluginsdk.Asset{Type: boardType, Metadata: map[string]any{"board_id": id}}
}

func TestPreviewIsOffByDefault(t *testing.T) {
	f := newFake(t)
	_, _, err := f.source().FetchSampleData(context.Background(), f.config(nil), boardAsset(bInc))
	assert.Equal(t, "FailedPrecondition", codeOf(err))
	assert.Empty(t, f.requests, "nothing is read while the preview is off")
}

func TestPreview(t *testing.T) {
	f := newFake(t)
	cols, rows, err := f.source().FetchSampleData(context.Background(), f.config(map[string]any{"enable_preview": true}), boardAsset(bInc))
	require.NoError(t, err)
	assert.Equal(t, []string{"Name", "List", "Labels", "Due", "Priority", "Severity"}, cols)
	require.Len(t, rows, 2)
	assert.Equal(t, []any{"Orders load failed", "Open", "Bug, green", "2026-12-24T12:00:00.000Z", "High", "2"}, rows[0])
	assert.Equal(t, "Won't fix", rows[1][1], "a card in a closed list still shows its list")

	q := f.last("GET", "/boards/"+bInc+"/cards/open").Query
	assert.Equal(t, previewCardFields, q.Get("fields"))
	assert.Equal(t, "10", q.Get("limit"))
	raw, _ := json.Marshal(rows)
	assert.NotContains(t, string(raw), "TRAP description", "a card description never reaches the preview")
	assert.NotContains(t, string(raw), "c00000000000000000000001", "members are never shown")
}

func TestPreviewScope(t *testing.T) {
	f := newFake(t)
	_, _, err := f.source().FetchSampleData(context.Background(), f.config(map[string]any{"enable_preview": true, "workspaces": []any{"marketing"}}), boardAsset(bInc))
	assert.Equal(t, "PermissionDenied", codeOf(err))
	assert.Nil(t, f.last("GET", "/boards/"+bInc+"/cards/open"))

	_, _, err = f.source().FetchSampleData(context.Background(), f.config(map[string]any{"enable_preview": true, "workspaces": []any{"dataplatform"}}), boardAsset(bInc))
	assert.NoError(t, err, "a workspace named by its short name is in scope")

	_, _, err = f.source().FetchSampleData(context.Background(), f.config(map[string]any{"enable_preview": true}), boardAsset("6a00000000000000000000ff"))
	assert.Equal(t, "NotFound", codeOf(err))
	_, _, err = f.source().FetchSampleData(context.Background(), f.config(map[string]any{"enable_preview": true}), &pluginsdk.Asset{Type: workspaceType})
	assert.Equal(t, "InvalidArgument", codeOf(err))
}
