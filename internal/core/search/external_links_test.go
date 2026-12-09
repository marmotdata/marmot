package search

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestAssetMetadataLeavesOutStoredNonWebLinks(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by, external_links) VALUES
		('a1', 'orders', 'mrn://table/pg/orders', 'table', '{postgresql}', 'test',
		'[{"name":"Docs","url":"https://docs.example.com"},{"name":"Run","url":"javascript:alert(1)"}]')`)
	require.NoError(t, err)

	metadata, err := NewPostgresRepository(db, quietRecorder{}).GetMetadata(ctx, ResultTypeAsset, []string{"a1"})
	require.NoError(t, err)
	links, ok := metadata["a1"]["external_links"].([]interface{})
	require.True(t, ok, "%#v", metadata["a1"]["external_links"])
	require.Len(t, links, 1)
	assert.Equal(t, "https://docs.example.com", links[0].(map[string]interface{})["url"])
}
