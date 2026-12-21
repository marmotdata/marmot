package clickup

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func listAsset(id string) *pluginsdk.Asset {
	return &pluginsdk.Asset{Type: listType, Metadata: map[string]any{"list_id": id}}
}

func TestPreviewOffByDefault(t *testing.T) {
	f := newFake(t)
	_, _, err := f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken}, listAsset("4001"))
	assert.Equal(t, "FailedPrecondition", codeOf(err))
	assert.Empty(t, f.paths(), "a preview that is off calls nothing")
}

func TestPreview(t *testing.T) {
	f := newFake(t)
	cols, rows, err := f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, listAsset("4001"))
	require.NoError(t, err)
	assert.Equal(t, []string{"Name", "Status", "Severity", "Root cause"}, cols, "people, email and relationship fields are left out")
	require.Len(t, rows, 2)
	assert.Equal(t, []any{"Nightly load failed", "to do", "High", "Disk full"}, rows[0])
	raw, _ := json.Marshal(rows)
	for _, trap := range []string{"private.example", "E2E-TRAP-BODY", "E2E-TRAP-UNASKED", "Grace Hopper"} {
		assert.NotContains(t, string(raw), trap)
	}
	assert.Equal(t, "0", f.requests[len(f.requests)-1].Query["page"])
}

func TestPreviewRefusesOtherAssetsAndScope(t *testing.T) {
	f := newFake(t)
	cfg := pluginsdk.RawConfig{"token": testToken, "enable_preview": true}
	_, _, err := f.source().FetchSampleData(context.Background(), cfg, &pluginsdk.Asset{Type: spaceType})
	assert.Equal(t, "InvalidArgument", codeOf(err))
	_, _, err = f.source().FetchSampleData(context.Background(), cfg, &pluginsdk.Asset{Type: listType, Metadata: map[string]any{"list_id": "../team"}})
	assert.Equal(t, "InvalidArgument", codeOf(err))

	cfg["spaces"] = []string{"90011"}
	_, _, err = f.source().FetchSampleData(context.Background(), cfg, listAsset("4001"))
	assert.Equal(t, "PermissionDenied", codeOf(err))

	cfg = pluginsdk.RawConfig{"token": testToken, "enable_preview": true, "workspaces": []string{"9001"}}
	_, _, err = f.source().FetchSampleData(context.Background(), cfg, listAsset("4001"))
	assert.NoError(t, err)
}

func TestFieldText(t *testing.T) {
	dd := &field{Type: fieldDropDown}
	dd.TypeConfig.Options = []option{{ID: "o1", Name: "Low", Orderindex: "0"}, {ID: "o2", Name: "High", Orderindex: "1"}}
	got, ok := fieldText(dd, json.RawMessage(`"o2"`))
	assert.True(t, ok)
	assert.Equal(t, "High", got)
	lb := &field{Type: fieldLabels}
	lb.TypeConfig.Options = []option{{ID: "a", Label: "Gold"}, {ID: "b", Label: "Silver"}}
	got, _ = fieldText(lb, json.RawMessage(`["b","a"]`))
	assert.Equal(t, "Silver, Gold", got)
	got, _ = fieldText(&field{Type: "date"}, json.RawMessage(`"1767225600000"`))
	assert.Equal(t, "2026-01-01T00:00:00Z", got)
	got, _ = fieldText(&field{Type: "number"}, json.RawMessage(`42.5`))
	assert.Equal(t, "42.5", got)
	_, ok = fieldText(&field{Type: "progress"}, json.RawMessage(`{"percent_completed":5}`))
	assert.False(t, ok)
}
