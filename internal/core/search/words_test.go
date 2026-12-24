package search

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func namesOf(t *testing.T, svc Service, in Filter) []string {
	t.Helper()
	resp, err := svc.Search(context.Background(), in)
	require.NoError(t, err)
	names := []string{}
	for _, r := range resp.Results {
		names = append(names, r.Name)
	}
	if in.Limit == 0 {
		assert.Equal(t, len(names), resp.Total, "the count agrees with the list for %q", in.Query)
	}
	return names
}

func seedWords(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	_, err := db.Exec(context.Background(), `
		INSERT INTO assets (id, name, mrn, type, providers, tags, description, metadata, schema, created_by, updated_at) VALUES
			('w1', 'voucher_log', 'mrn://asset/table/pg/voucher_log', 'table', '{postgresql}', '{raw}', 'Each time one is used.', '{}', '{}', 'test', now()),
			('w2', 'voucher', 'mrn://asset/table/pg/voucher', 'table', '{postgresql}', '{gold}', NULL, '{}', '{}', 'test', now() - interval '1 year'),
			('w3', 'gift_cards', 'mrn://asset/table/pg/gift_cards', 'table', '{postgresql}', '{gold}', 'Vouchers sold and what is left on them.', '{}', '{}', 'test', now()),
			('w4', 'payroll', 'mrn://asset/table/pg/payroll', 'table', '{postgresql}', '{}', 'Wages paid each month, by HR.', '{}', '{}', 'test', now() - interval '1 year'),
			('w5', 'outages_weekly', 'mrn://asset/table/pg/outages_weekly', 'table', '{postgresql}', '{}', NULL, '{}', '{}', 'test', now())`)
	require.NoError(t, err)
}

func TestOneWordMatchesTheTextToo(t *testing.T) {
	db := pgtest.TempDB(t)
	seedWords(t, db)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))

	for _, tc := range []struct {
		name string
		in   Filter
		want []string
	}{
		{"names go first, the closest before the newest, then descriptions", Filter{Query: "voucher"}, []string{"voucher", "voucher_log", "gift_cards"}},
		{"a word still being typed", Filter{Query: "vouch"}, []string{"voucher", "voucher_log", "gift_cards"}},
		{"another case and number", Filter{Query: "SOLD"}, []string{"gift_cards"}},
		{"a word in the text goes before a name that shares part of it", Filter{Query: "wages"}, []string{"payroll", "outages_weekly"}},
		{"two letters as a whole word", Filter{Query: "hr"}, []string{"payroll"}},
		{"two letters that begin a word in the text only", Filter{Query: "le"}, []string{}},
		{"a word too common to be indexed", Filter{Query: "the"}, []string{}},
		{"with a filter", Filter{Query: "voucher", Tags: []string{"gold"}}, []string{"voucher", "gift_cards"}},
		{"with a filter in the text", Filter{Query: `voucher AND @name: "gift_cards"`}, []string{"gift_cards"}},
		{"another kind only", Filter{Query: "vouchers", Types: []ResultType{ResultTypeGlossary}}, []string{}},
		{"sorted by name", Filter{Query: "voucher", Sort: SortName}, []string{"gift_cards", "voucher", "voucher_log"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, namesOf(t, svc, tc.in))
		})
	}
}

// A page that better matches fill does not look for the rest, which must not change what the pages hold together.
func TestPagesOfOneWordJoinUp(t *testing.T) {
	db := pgtest.TempDB(t)
	seedWords(t, db)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for _, word := range []string{"voucher", "wages", "weekly"} {
		var paged []string
		all := namesOf(t, svc, Filter{Query: word})
		for i := range all {
			resp, err := svc.Search(context.Background(), Filter{Query: word, Limit: 1, Offset: i})
			require.NoError(t, err)
			require.Len(t, resp.Results, 1)
			assert.Equal(t, len(all), resp.Total)
			paged = append(paged, resp.Results[0].Name)
		}
		assert.Equal(t, all, paged)
	}
}

// columnsOf writes a schema as a table plugin does.
func columnsOf(names ...string) string {
	list := []map[string]string{}
	for _, n := range names {
		list = append(list, map[string]string{"column_name": n, "data_type": "text"})
	}
	columns, _ := json.Marshal(list)
	schema, _ := json.Marshal(map[string]string{"columns": string(columns)})
	return string(schema)
}

func addAsset(t *testing.T, db *pgxpool.Pool, id, name, description, schema string, tags ...string) {
	t.Helper()
	if tags == nil {
		tags = []string{}
	}
	_, err := db.Exec(context.Background(), `INSERT INTO assets (id, name, mrn, type, providers, tags, description, metadata, schema, created_by, updated_at)
		VALUES ($1, $2, 'mrn://asset/table/pg/' || $2, 'table', '{postgresql}', $5, NULLIF($3, ''), '{}', $4, 'test', now())`, id, name, description, schema, tags)
	require.NoError(t, err)
}

func TestColumnsTagsAndPagesAreFound(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	inDocument := func(key, doc string) string {
		b, _ := json.Marshal(map[string]string{key: doc})
		return string(b)
	}
	addAsset(t, db, "c1", "people", "", columnsOf("id", "email_verified", "work_email"))
	addAsset(t, db, "c2", "bounces", "Email we could not deliver.", columnsOf("id"))
	addAsset(t, db, "c3", "email_log", "", columnsOf("id"))
	addAsset(t, db, "c4", "contacts", "", columnsOf("ContactId", "MobilePhone"))
	addAsset(t, db, "c5", "clicks", "", inDocument("value", `{"type":"record","name":"click","fields":[{"name":"geo","type":["null",{"type":"record","name":"g","fields":[{"name":"latitude","type":"double"}]}]}]}`))
	addAsset(t, db, "c6", "payments", "", inDocument("json_schema", `{"type":"object","properties":{"card":{"type":"object","properties":{"last4":{"type":"string"}}}}}`), "psd2")
	addAsset(t, db, "c7", "broken", "", inDocument("columns", `[{"column_name": "iban"`))
	addAsset(t, db, "c8", "keyed", "", `{"iban":"VARCHAR(34)","indexes":"[{\"name\":\"swift\"}]"}`)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))

	for _, tc := range []struct {
		word   string
		want   []string
		column string
	}{
		{"email", []string{"email_log", "bounces", "people"}, "work_email"},
		{"emails", []string{"email_log", "bounces", "people"}, "work_email"},
		{"email_verified", []string{"people"}, "email_verified"},
		{"people email", []string{"people"}, "work_email"},
		{"phone", []string{"contacts"}, "MobilePhone"},
		{"mobilephone", []string{"contacts"}, "MobilePhone"},
		{"latitude", []string{"clicks"}, "geo.latitude"},
		{"last4", []string{"payments"}, "card.last4"},
		{"psd2", []string{"payments"}, ""},
		{"iban", []string{"keyed"}, "iban"},
		{"swift", []string{}, ""},
	} {
		t.Run(tc.word, func(t *testing.T) {
			resp, err := svc.Search(ctx, Filter{Query: tc.word})
			require.NoError(t, err)
			got := names(resp.Results)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, len(got), resp.Total)
			for i, r := range resp.Results {
				if i < len(resp.Results)-1 {
					assert.Empty(t, r.MatchedColumn, "%s shows the word itself", r.Name)
				} else {
					assert.Equal(t, tc.column, r.MatchedColumn)
				}
			}
		})
	}
}

// Whatever writes to the catalog, what an asset is found by follows it.
func TestWordsFollowTheCatalog(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	run := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	found := func(word string) []string {
		t.Helper()
		return namesOf(t, svc, Filter{Query: word})
	}
	const mrn = "mrn://asset/table/pg/people"
	addAsset(t, db, "p1", "people", "", columnsOf("iban"))
	assert.Equal(t, []string{"people"}, found("iban"))

	run(`UPDATE assets SET schema = $1 WHERE id = 'p1'`, columnsOf("postcode"))
	assert.Empty(t, found("iban"), "a column that is gone")
	assert.Equal(t, []string{"people"}, found("postcode"))

	run(`UPDATE assets SET tags = '{payroll}' WHERE id = 'p1'`)
	assert.Equal(t, []string{"people"}, found("payroll"))
	assert.Equal(t, []string{"people"}, found("postcode"))

	run(`INSERT INTO doc_pages (entity_type, entity_id, title, content) VALUES ('asset', $1, 'Notes', 'Beware of accruals.')`, mrn)
	assert.Equal(t, []string{"people"}, found("accruals"))
	run(`UPDATE assets SET mrn = mrn || '_v2' WHERE id = 'p1'`)
	run(`UPDATE doc_pages SET entity_id = entity_id || '_v2'`)
	assert.Equal(t, []string{"people"}, found("accruals"), "a page moves along with its asset")
	run(`UPDATE doc_pages SET content = 'Beware of provisions.'`)
	assert.Empty(t, found("accruals"))
	assert.Equal(t, []string{"people"}, found("provisions"))
	run(`DELETE FROM doc_pages`)
	assert.Empty(t, found("provisions"))

	run(`INSERT INTO data_products (name) VALUES ('Trading')`)
	run(`INSERT INTO doc_pages (entity_type, entity_id, title, content) SELECT 'data_product', id::text, 'Notes', 'Beware of accruals.' FROM data_products`)
	assert.Equal(t, []string{"Trading"}, found("accruals"))

	run(`UPDATE assets SET is_stub = TRUE WHERE id = 'p1'`)
	assert.Empty(t, found("postcode"), "a stub is no result")
	run(`UPDATE assets SET is_stub = FALSE WHERE id = 'p1'`)
	assert.Equal(t, []string{"people"}, found("postcode"))
	run(`DELETE FROM assets`)
	var left int
	require.NoError(t, db.QueryRow(ctx, `SELECT count(*) FROM search_words WHERE of_type = 'asset'`).Scan(&left))
	assert.Zero(t, left)
}

func TestAnAssetWithTooManyWordsIsStillSaved(t *testing.T) {
	db := pgtest.TempDB(t)
	many := make([]string, 1000)
	for i := range many {
		many[i] = fmt.Sprintf("feature_%d", i)
	}
	addAsset(t, db, "wide", "wide", "", columnsOf(append(many, "_feature_1001", "$feature_1002")...))
	addAsset(t, db, "wordy", "wordy", "", columnsOf("iban"))
	for i := range 4 {
		page := make([]string, 40000)
		for j := range page {
			page[j] = fmt.Sprintf("w%dx%d", i, j)
		}
		_, err := db.Exec(context.Background(), `INSERT INTO doc_pages (entity_type, entity_id, title, content) VALUES ('asset', 'mrn://asset/table/pg/wordy', 'Long', $1)`, strings.Join(page, " "))
		require.NoError(t, err)
	}
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for _, column := range []string{"feature_1", "feature_256", "feature_999", "_feature_1001", "$feature_1002", "feature_1002"} {
		assert.Equal(t, []string{"wide"}, namesOf(t, svc, Filter{Query: column}))
	}
	assert.Equal(t, []string{"wordy"}, namesOf(t, svc, Filter{Query: "wordy"}))
}

// Two pages of one asset saved at the same moment must both be found.
func TestSavesAtOnceKeepTheirWords(t *testing.T) {
	db := pgtest.TempDB(t)
	const rounds = 50
	for i := range rounds {
		addAsset(t, db, fmt.Sprint(i), fmt.Sprintf("table%d", i), "", columnsOf("id"))
		var wg sync.WaitGroup
		for w := range 2 {
			wg.Go(func() {
				_, err := db.Exec(context.Background(), `INSERT INTO doc_pages (entity_type, entity_id, title, content) VALUES ('asset', $1, 'p', $2)`, fmt.Sprintf("mrn://asset/table/pg/table%d", i), fmt.Sprintf("writer%dx%03d", w, i))
				assert.NoError(t, err)
			})
		}
		wg.Wait()
	}
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for i := range rounds {
		for w := range 2 {
			assert.Equal(t, []string{fmt.Sprintf("table%d", i)}, namesOf(t, svc, Filter{Query: fmt.Sprintf("writer%dx%03d", w, i)}))
		}
	}
}

// A result names a column only when the search matches that column.
func TestTheMatchedColumnIsOneTheSearchMatches(t *testing.T) {
	db := pgtest.TempDB(t)
	addAsset(t, db, "1", "press", "", columnsOf("new_price"), "news")
	addAsset(t, db, "2", "trips", "Where a van went.", columnsOf("in_transit", "is_open", "for_hire"))
	addAsset(t, db, "3", "ships", "The cat sleeps.", columnsOf("category"))
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for query, want := range map[string]string{"news": "press", "where is a van": "trips", "trips -airport": "trips", "cat sleeps": "ships"} {
		resp, err := svc.Search(context.Background(), Filter{Query: query})
		require.NoError(t, err)
		require.Equal(t, []string{want}, names(resp.Results), query)
		assert.Empty(t, resp.Results[0].MatchedColumn, query)
	}
}

// More rows match than a search looks at, and which of them it looks at must not change from page to page. Postgres is made to read tables with parallel workers wherever it may, as it does for a filter on a large catalog.
func TestPagesOfACommonWordAreCutFromTheSameRows(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, description, schema, created_by, updated_at)
		SELECT md5(g::text), 't' || g, 'mrn://asset/view/pg/t' || g, CASE WHEN g % 3 = 0 THEN 'View' ELSE 'Table' END, '{pg}', CASE WHEN g % 2 = 0 THEN 'Loaded nightly.' END, $1, 't', now() - g * interval '1 minute'
		FROM generate_series(1, 9000) g`, columnsOf("status"))
	require.NoError(t, err)
	_, err = db.Exec(ctx, `ANALYZE`)
	require.NoError(t, err)

	cfg := db.Config().Copy()
	for _, setting := range []string{"min_parallel_table_scan_size", "min_parallel_index_scan_size", "parallel_setup_cost", "parallel_tuple_cost"} {
		cfg.ConnConfig.RuntimeParams[setting] = "0"
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()
	svc := NewService(NewPostgresRepository(pool, quietRecorder{}))
	walk := func(in Filter, size int) []string {
		var ids []string
		in.Limit = size
		for in.Offset = 0; in.Offset < 1000; in.Offset += size {
			resp, err := svc.Search(ctx, in)
			require.NoError(t, err)
			for _, r := range resp.Results {
				ids = append(ids, r.ID)
			}
		}
		return ids
	}
	for _, in := range []Filter{
		{Query: "status"},
		{Query: "status", AssetTypes: []string{"View"}},
		{Query: "status", AssetTypes: []string{"View"}, Sort: SortUpdated},
		{Query: "nightly"},
		{Query: "nightly", Providers: []string{"pg"}},
	} {
		large := walk(in, 100)
		require.Len(t, large, 1000)
		assert.Equal(t, large, walk(in, 50), "%+v", in)
	}
}

// The table a person means by a word may be named in the other number. A table named by the very word still goes first.
func TestSingularAndPluralAreOneName(t *testing.T) {
	db := pgtest.TempDB(t)
	for i, name := range []string{"stg_order", "order_item", "orders", "category", "category_map", "boxes", "box_size", "cities", "city", "city_map", "news", "new_customers", "po", "raw_pos"} {
		addAsset(t, db, fmt.Sprint(i), name, "", columnsOf("id"))
	}
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for query, want := range map[string][]string{
		"order":      {"orders"},
		"ORDER":      {"orders"},
		"categories": {"category"},
		"box":        {"boxes"},
		"city":       {"city", "cities"},
		"cities":     {"cities", "city"},
		"news":       {"news"},
		"pos":        {"raw_pos"},
	} {
		got := namesOf(t, svc, Filter{Query: query})
		require.GreaterOrEqual(t, len(got), len(want), query)
		assert.Equal(t, want, got[:len(want)], query)
	}
	assert.Subset(t, namesOf(t, svc, Filter{Query: "order"}), []string{"stg_order", "order_item"})
}

// Serial is not the singular of series, so it does not show why the table was found.
func TestAColumnIsNamedWhenOnlyAnotherWordIsShown(t *testing.T) {
	db := pgtest.TempDB(t)
	addAsset(t, db, "1", "engines", "Serial numbers.", columnsOf("series"))
	resp, err := NewService(NewPostgresRepository(db, quietRecorder{})).Search(context.Background(), Filter{Query: "series"})
	require.NoError(t, err)
	require.Equal(t, []string{"engines"}, names(resp.Results))
	assert.Equal(t, "series", resp.Results[0].MatchedColumn)
}

func TestWordsSideBySideGoBeforeWordsApart(t *testing.T) {
	db := pgtest.TempDB(t)
	addAsset(t, db, "1", "apart", "Payments in and payments out, with those that are late or very late.", columnsOf("id"))
	addAsset(t, db, "2", "dunning", "Late payments we remind customers of.", columnsOf("id"))
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	assert.Equal(t, []string{"dunning", "apart"}, namesOf(t, svc, Filter{Query: "late payments"}))
}
