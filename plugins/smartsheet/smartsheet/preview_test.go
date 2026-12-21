package smartsheet

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sheetAsset(sheetID string) *pluginsdk.Asset {
	return &pluginsdk.Asset{Type: sheetType, Metadata: map[string]any{"sheet_id": sheetID}}
}

func TestPreviewOffByDefault(t *testing.T) {
	f := newFake(t)
	_, _, err := f.source().FetchSampleData(context.Background(), base(), sheetAsset("3001"))
	assert.Equal(t, "FailedPrecondition", codeOf(err))
	assert.Empty(t, f.requestPaths())
}

func TestPreview(t *testing.T) {
	f := newFake(t)
	cols, rows, err := f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, sheetAsset("3001"))
	require.NoError(t, err)
	assert.Equal(t, []string{"Task Name", "Status", "Due", "Done", "Escalate to", "Tier"}, cols)
	require.Len(t, rows, 2)
	assert.Equal(t, []any{"Launch", "Open", nil, "false", nil, nil}, rows[0])
	assert.Equal(t, "42", rows[1][0])
	// Contact columns are never asked for.
	q := f.requests[len(f.requests)-1].Query
	assert.Equal(t, "6001,6002,6004,6005,6006,6009", q["columnIds"])
	assert.Equal(t, "10", q["pageSize"])
	raw, _ := json.Marshal(rows)
	assert.NotContains(t, string(raw), "private.example")
	assert.NotContains(t, string(raw), "Jane Roe")
}

func TestPreviewRefusesOtherAssetsAndScope(t *testing.T) {
	f := newFake(t)
	on := pluginsdk.RawConfig{"token": testToken, "enable_preview": true}
	_, _, err := f.source().FetchSampleData(context.Background(), on, &pluginsdk.Asset{Type: reportType, Metadata: map[string]any{"report_id": "4001"}})
	assert.Equal(t, "InvalidArgument", codeOf(err))
	_, _, err = f.source().FetchSampleData(context.Background(), on, sheetAsset("x"))
	assert.Equal(t, "InvalidArgument", codeOf(err))
	scoped := pluginsdk.RawConfig{"token": testToken, "enable_preview": true, "workspaces": []string{"1002"}}
	_, _, err = f.source().FetchSampleData(context.Background(), scoped, sheetAsset("3001"))
	assert.Equal(t, "PermissionDenied", codeOf(err))
	_, _, err = f.source().FetchSampleData(context.Background(), scoped, sheetAsset("3004"))
	assert.NoError(t, err)
}
