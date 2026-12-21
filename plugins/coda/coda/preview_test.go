package coda

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPreview(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	asset := &pluginsdk.Asset{Type: tableType, Metadata: map[string]any{"doc_id": "docA1", "table_id": "grid-Projects"}}

	_, _, err := s.FetchSampleData(ctx, pluginsdk.RawConfig{"token": testToken}, asset)
	assert.Equal(t, "FailedPrecondition", codeOf(err))
	assert.Empty(t, f.paths(), "a preview that is off calls nothing")

	cols, rows, err := s.FetchSampleData(ctx, pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, asset)
	require.NoError(t, err)
	assert.Equal(t, []string{"Name", "Status", "Team", "Open tasks", "Budget"}, cols, "person and email columns are left out")
	assert.Equal(t, [][]any{{"Migration", "Planned", "Data", float64(3), 1200.5}}, rows)
	raw, _ := json.Marshal(rows)
	assert.NotContains(t, string(raw), "row-trap")
	for _, r := range f.requests {
		if r.Path == "/apis/v1/docs/docA1/tables/grid-Projects/rows" {
			assert.Equal(t, "simple", r.Query["valueFormat"])
			assert.Equal(t, "10", r.Query["limit"])
		}
	}

	_, _, err = s.FetchSampleData(ctx, pluginsdk.RawConfig{"token": testToken, "enable_preview": true, "docs": []string{"docB2"}}, asset)
	assert.Equal(t, "PermissionDenied", codeOf(err))
	_, _, err = s.FetchSampleData(ctx, pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, &pluginsdk.Asset{Type: pageType})
	assert.Equal(t, "InvalidArgument", codeOf(err))

	// A view reads its table's columns and its own rows.
	f.rows["docA1/table-Active"] = []map[string]any{{"id": "i-1", "values": map[string]any{"c-TName": "Data", "c-TLead": "Lead Trap"}}}
	cols, rows, err = s.FetchSampleData(ctx, pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, &pluginsdk.Asset{Type: viewType, Metadata: map[string]any{"doc_id": "docA1", "table_id": "grid-Teams", "view_id": "table-Active"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"Name"}, cols)
	assert.Equal(t, [][]any{{"Data"}}, rows)
}
