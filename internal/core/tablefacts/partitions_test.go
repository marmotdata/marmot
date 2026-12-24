package tablefacts

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestATableOfManyPartitionsIsReadQuickly(t *testing.T) {
	b := newBench(t)
	columns := []string{"status text", "stage text"}
	for i := range 40 {
		columns = append(columns, "c"+string(rune('a'+i/26))+string(rune('a'+i%26))+" text")
	}
	whole := b.table("events", columns...)
	odd := b.table("events_odd", append(columns, "patient_name text")...)
	b.source.tables = b.source.tables[:1]
	b.part(whole, odd)
	b.exec(`INSERT INTO shop.events (status, stage) SELECT 'open', 'late' FROM generate_series(1, 60)`)
	b.exec(`INSERT INTO assets (id, name, mrn, type, providers, schema, created_by, created_at, updated_at)
		SELECT 'part-' || n, 'events_' || n, 'mrn://asset/table/postgresql/db.shop.events_' || n, 'Table', '{PostgreSQL}', a.schema, 'test', now(), now() FROM generate_series(1, 3650) n, assets a WHERE a.id = $1`, whole.ID)
	b.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type)
		SELECT $1, 'mrn://asset/table/postgresql/db.shop.events_' || n, '00000000-0000-0000-0000-000000000001', 'CONTAINS' FROM generate_series(1, 3650) n`, *whole.MRN)
	b.check()

	a, err := b.assets.Get(context.Background(), whole.ID)
	require.NoError(t, err)
	about, err := b.reader.describe(context.Background(), a)
	require.NoError(t, err)
	assert.Len(t, about.Marked, 1, "only the column that the table itself does not have")
	start := time.Now()
	assert.NotEmpty(t, b.facts(whole))
	t.Logf("read in %s", time.Since(start))

	b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ('part-3650', 'stage', true)`)
	assert.NotContains(t, b.facts(whole), "stage")
	assert.Contains(t, b.facts(whole), "status")
}
