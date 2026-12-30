package knowledge

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestALongFactAboutWideTablesIsSavedInTime(t *testing.T) {
	svc, ctx, db := seed(t)
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, providers, created_by, schema)
		SELECT 'wide' || i, 'wide' || i, 'mrn://asset/table/postgresql/wide' || i, 'Table', '{PostgreSQL}', 'test',
		       jsonb_build_object('columns', (SELECT jsonb_agg(jsonb_build_object('name', 'column_' || c, 'type', 'text'))::text FROM generate_series(1, 200) c))
		FROM generate_series(1, 10) i`)
	fact(t, svc, db, "long", "what every column means")
	// As many pages as an asset may have, each as long as is read of one
	exec(t, db, `INSERT INTO doc_pages (entity_type, entity_id, title, content, position) SELECT 'asset', (SELECT mrn FROM assets WHERE id = 'long'), 'page ' || i, $1, i FROM generate_series(1, 99) i`,
		strings.Repeat("words of a page ", 1250))
	var links []LinkInput
	for _, id := range []string{"wide1", "wide2", "wide3", "wide4", "wide5", "wide6", "wide7", "wide8", "wide9", "wide10"} {
		links = append(links, LinkInput{TargetID: id})
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := svc.Save(ctx, "long", SaveInput{Status: "active", Fields: map[string]any{"as_of": "2026-12-24"}, Links: &links}, "Alice")
	require.NoError(t, err)
}
