package monday

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boardAsset(id, workspaceID string) *pluginsdk.Asset {
	return &pluginsdk.Asset{Type: boardType, Metadata: map[string]any{"board_id": id, "workspace_id": workspaceID}}
}

func TestPreviewIsOffByDefault(t *testing.T) {
	f := newFake(t)
	_, _, err := f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken}, boardAsset("2001", "1001"))
	assert.Equal(t, "FailedPrecondition", codeOf(err))
	assert.Empty(t, f.requests, "a preview that is off calls nothing")
}

func TestPreview(t *testing.T) {
	f := newFake(t)
	cols, rows, err := f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, boardAsset("2001", "1001"))
	require.NoError(t, err)
	assert.Equal(t, []string{"Name", "Status", "Owner", "Datasets", "Dataset tier"}, cols, "email columns and archived columns are left out")
	assert.Equal(t, []any{"status", "person", "connect_boards", "mirror"}, f.last("MarmotPreviewItems").Vars["columns"], "the email column is never asked for")
	require.Len(t, rows, 2)
	assert.Equal(t, []any{"Orders load failed", "Working on it", "Ada Lovelace", "orders", "Gold"}, rows[0])
	raw, _ := json.Marshal(rows)
	assert.NotContains(t, string(raw), "trap@private.example")
}

func TestPreviewScope(t *testing.T) {
	f := newFake(t)
	_, _, err := f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true, "workspaces": []any{"1002"}}, boardAsset("2001", "1001"))
	assert.Equal(t, "PermissionDenied", codeOf(err))
	assert.Nil(t, f.last("MarmotPreviewItems"), "no item is read from a board outside the pipeline's workspaces")

	_, _, err = f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, boardAsset("2999", "1001"))
	assert.Equal(t, "NotFound", codeOf(err))
	_, _, err = f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, &pluginsdk.Asset{Type: workspaceType})
	assert.Equal(t, "InvalidArgument", codeOf(err))
}
