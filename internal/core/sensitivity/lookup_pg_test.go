package sensitivity

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// noRecorder records nothing; a call to a method it does not have would panic.
type noRecorder struct{ metrics.Recorder }

func (noRecorder) RecordDBQuery(context.Context, string, time.Duration, bool) {}

func (noRecorder) WrapDBQuery(_ context.Context, _ string, fn func() error) error { return fn() }

func TestTheCatalogueIsReadWhole(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(q string) {
		t.Helper()
		_, err := db.Exec(t.Context(), q)
		require.NoError(t, err)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by, description, user_description, tags, schema, is_stub) VALUES
		('a1', 'orders', 'mrn://table/postgresql/shop.orders', 'Table', '{postgresql}', 't', 'Daily orders', NULL, '{finance}', '{"columns":"[{\"column_name\":\"id\"},{\"column_name\":\"note\"},{\"column_name\":\"ref\"}]"}', false),
		('a2', 'prices', 'mrn://table/postgresql/shop.prices', 'Table', '{postgresql}', 't', NULL, NULL, '{}', '{}', false),
		('a3', 'plans', 'mrn://table/postgresql/shop.plans', 'Table', '{postgresql}', 't', 'Holds confidential plans', 'Plans by region', '{}', '{}', false),
		('a5', 'parcels', 'mrn://table/postgresql/shop.parcels', 'Table', '{postgresql}', 't', NULL, NULL, '{}', '{}', false),
		('a4', 'later', 'mrn://table/postgresql/shop.later', 'Table', '{postgresql}', 't', NULL, NULL, '{}', '{}', true)`)
	exec(`INSERT INTO glossary_terms (id, name, definition) VALUES
		('11111111-1111-1111-1111-111111111111', 'Personal data', 'x'), ('22222222-2222-2222-2222-222222222222', 'Confidential', 'x')`)
	exec(`INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ('a2', '22222222-2222-2222-2222-222222222222', 'user'), ('a5', '22222222-2222-2222-2222-222222222222', 'rule:33333333-3333-3333-3333-333333333333')`)
	marks := assetdetail.NewStore(db)
	yes, terms := true, []string{"11111111-1111-1111-1111-111111111111"}
	require.NoError(t, marks.SetFieldAnnotation(t.Context(), "a1", assetdetail.FieldAnnotationInput{Schema: "columns", Path: "note", PII: &yes}, "sam"))
	require.NoError(t, marks.SetFieldAnnotation(t.Context(), "a1", assetdetail.FieldAnnotationInput{Schema: "columns", Path: "ref", TermIDs: &terms}, "sam"))

	lookup := NewLookup(asset.NewService(asset.NewPostgresRepository(db, noRecorder{})), marks, nil)
	exec(`UPDATE assets SET metadata = '{"database": "Shop", "schema": "Sales", "collation": "Latin1_General_CI_AS"}' WHERE id = 'a1'`)
	exec(`UPDATE assets SET metadata = '{"project_id": "acme", "dataset_id": "Sales", "collation": 7}' WHERE id = 'a2'`)
	for table, want := range map[string][3]string{"orders": {"Shop", "Sales", "Latin1_General_CI_AS"}, "prices": {"acme", "Sales", ""}, "plans": {}} {
		a, err := lookup.Asset(t.Context(), "mrn://table/postgresql/shop."+table)
		require.NoError(t, err)
		assert.Equal(t, want, [3]string{a.Database, a.Schema, a.Collation}, table)
	}
	c := NewClassifier(lookup)
	query := func(table, column string) Held {
		return c.Classify(t.Context(), rows("SELECT "+column+" FROM "+table, []string{column}, "mrn://table/postgresql/shop."+table))
	}
	assert.Equal(t, Held{Class: Clean}, query("orders", "id"))
	assert.Equal(t, Held{Sensitive, "Read orders.note, tagged sensitive"}, query("orders", "note"), "marked as personal data by a person")
	assert.Equal(t, Held{Sensitive, "Read orders.ref, tagged sensitive"}, query("orders", "ref"), "linked to a glossary term by a person")
	assert.Equal(t, Held{Sensitive, "Read prices, marked Confidential"}, query("prices", "id"))
	assert.Equal(t, Held{Sensitive, "Read parcels, marked Confidential"}, query("parcels", "id"), "a term an asset rule added, which is how a whole source is marked")
	assert.Equal(t, Held{Sensitive, "Read plans, described as holding sensitive data"}, query("plans", "id"), "the plugin's description counts under a person's")
	assert.Equal(t, UntracedText, query("later", "id").Class, "a table only lineage has named")
	assert.Equal(t, UntracedText, query("nowhere", "id").Class)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Equal(t, Sensitive, c.Classify(cancelled, rows("SELECT id FROM orders", []string{"id"}, "mrn://table/postgresql/shop.orders")).Class)
	exec(`ALTER TABLE asset_field_annotations RENAME TO gone`)
	got := query("orders", "id")
	assert.Equal(t, Held{Sensitive, "Marmot could not read its catalog to check mrn://table/postgresql/shop.orders"}, got)
}
