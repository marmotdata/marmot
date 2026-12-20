package airtable

import (
	"context"
	"fmt"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func tableAsset(base, table string) *pluginsdk.Asset {
	name := "Projects"
	return &pluginsdk.Asset{Name: &name, Type: tableType, Metadata: map[string]any{"base_id": base, "table_id": table}}
}

func TestPreviewIsOffByDefault(t *testing.T) {
	f := newFake(t)
	_, _, err := f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken}, tableAsset(baseOps, tblProj))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.requests)
}

func TestPreview(t *testing.T) {
	f := newFake(t)
	cols, rows, err := f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true}, tableAsset(baseOps, tblProj))
	require.NoError(t, err)
	assert.Equal(t, []string{"Name", "Status", "Tasks", "Hours", "Owner", "Is done", "Client"}, cols)
	require.Len(t, rows, 2)
	assert.Equal(t, []any{"Website rebuild", "Active", `["` + id("rec", "T1") + `"]`, float64(12), "Ada Lovelace", float64(0), nil}, rows[0])
	assert.Equal(t, "Phone: "+trapPhone, rows[1][0])
	assert.Nil(t, rows[1][1])
	for _, row := range rows {
		for _, v := range row {
			assert.NotContains(t, fmt.Sprint(v), trapEmail, "a collaborator shows by name only")
		}
	}
	last := f.requests[len(f.requests)-1]
	assert.Equal(t, "/v0/"+baseOps+"/"+tblProj, last.Path)
	assert.Contains(t, last.Query, "maxRecords=10")
}

func TestPreviewRefusesOtherAssets(t *testing.T) {
	f := newFake(t)
	config := pluginsdk.RawConfig{"token": testToken, "enable_preview": true}
	_, _, err := f.source().FetchSampleData(context.Background(), config, &pluginsdk.Asset{Type: baseType, Metadata: map[string]any{"base_id": baseOps}})
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	_, _, err = f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"token": testToken, "enable_preview": true, "bases": []any{baseCRM}}, tableAsset(baseOps, tblProj))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Empty(t, f.requests)
}
