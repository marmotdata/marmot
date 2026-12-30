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
// commented adds an asset as a plugin sends it, with metadata and a schema of one key.
func commented(t *testing.T, db *pgxpool.Pool, id, name, description, metadata, key, doc string) {
	t.Helper()
	schema, _ := json.Marshal(map[string]string{key: doc})
	addAsset(t, db, id, name, description, string(schema))
	_, err := db.Exec(context.Background(), `UPDATE assets SET metadata = $2 WHERE id = $1`, id, metadata)
	require.NoError(t, err)
}

func TestWhatTheSourceSaysIsFound(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	commented(t, db, "s1", "inv_hdr", "PostgreSQL table public.inv_hdr", `{"comment": "Invoices, one row each"}`, "columns",
		`[{"column_name":"st","data_type":"int","comment":"1 is paid, 2 is overdue"},{"column_name":"cust","data_type":"int"}]`)
	commented(t, db, "s2", "agg_bill", "", `{"catalog_comment": "Billing by month"}`, "dbt", `[{"name":"amt","description":"Net of discounts"}]`)
	commented(t, db, "s3", "evt", "", `{"description": "Clickstream of the shop"}`, "json_schema",
		`{"type":"object","properties":{"description":{"type":"string","description":"Written by the courier"},"geo":{"type":"object","properties":{"lat":{"type":"number","description":"Latitude in degrees"}}},"n":{"type":"string","description":"Numeric value as string to preserve precision"}}}`)
	commented(t, db, "s4", "topic", "", `{"comment": {"not": "walrus"}, "row_comment_count": "walrus"}`, "value",
		`{"type":"record","name":"r","doc":"Every parcel scanned","fields":[{"name":"b","type":["null",{"type":"record","name":"g","fields":[{"name":"w","type":"double","doc":"Weight in grams"}]}]}]}`)
	commented(t, db, "s5", "odd", "", `{}`, "columns", `[{"column_name":"x","comment":7},{"column_name":"y","comment":null},"walrus"]`)
	commented(t, db, "s7", "nested", "", `{"purpose": "Announcements"}`, "columns", `[{"column_name":"x","children":[{"column_name":"y","description":"Heron"}]}]`)
	commented(t, db, "s6", "cut", "", `{}`, "columns", `[{"column_name":"x","comment":"walrus"`)

	for _, tc := range []struct{ query, want, column, comment string }{
		{"invoices", "inv_hdr", "", "Invoices, one row each"},
		{"invoice", "inv_hdr", "", "Invoices, one row each"},
		{"overdue", "inv_hdr", "st", ""},
		{"invoices overdue", "inv_hdr", "st", "Invoices, one row each"},
		{"billing", "agg_bill", "", "Billing by month"},
		{"discount", "agg_bill", "amt", ""},
		{"clickstream", "evt", "", "Clickstream of the shop"},
		{"courier", "evt", "description", ""},
		{"degrees", "evt", "geo.lat", ""},
		{"parcel", "topic", "", ""},
		{"announcement", "nested", "", "Announcements"},
		{"heron", "nested", "", ""},
		{"grams", "topic", "b.w", ""},
	} {
		resp, err := svc.Search(t.Context(), Filter{Query: tc.query})
		require.NoError(t, err)
		if assert.Equal(t, []string{tc.want}, names(resp.Results), tc.query) {
			assert.Equal(t, tc.column, resp.Results[0].MatchedColumn, tc.query)
			assert.Equal(t, tc.comment, resp.Results[0].MatchedComment, tc.query)
		}
	}
	for _, word := range []string{"walrus", "preserve"} {
		assert.Empty(t, namesOf(t, svc, Filter{Query: word}), word)
	}
}

func TestNamesAndPeoplesWordsGoBeforeTheSources(t *testing.T) {
	db := pgtest.TempDB(t)
	const nothing = `[]`
	many, _ := json.Marshal([]map[string]string{{"column_name": "a", "comment": "The customer"}, {"column_name": "b", "comment": "Another customer, a customer's customer"}, {"column_name": "c", "comment": "Customer again"}})
	commented(t, db, "o1", "column_comments", "", `{}`, "columns", string(many))
	addAsset(t, db, "o2", "column_name", "", columnsOf("customer"))
	commented(t, db, "o3", "table_comment", "", `{"comment": "Each customer"}`, "columns", nothing)
	commented(t, db, "o4", "described", "", `{}`, "columns", nothing)
	commented(t, db, "o5", "customer", "", `{}`, "columns", nothing)
	_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = 'Who a customer is' WHERE id = 'o4'`)
	require.NoError(t, err)
	// The later an asset was written the earlier it would come among equals
	for i, id := range []string{"o5", "o4", "o3", "o2", "o1"} {
		_, err := db.Exec(t.Context(), `UPDATE assets SET updated_at = now() + make_interval(hours => $2) WHERE id = $1`, id, i)
		require.NoError(t, err)
	}
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))

	assert.Equal(t, []string{"customer", "described", "table_comment", "column_name", "column_comments"}, namesOf(t, svc, Filter{Query: "customer"}))
}

func TestATableIsFoundByWhereItIs(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for i, a := range [][3]string{
		{"mrn://asset/table/postgresql@prod-eu/shop.marts.refunds", "refunds", "What went back"},
		{"mrn://asset/table/postgresql/shop.marts.payments", "payments", ""},
		{"mrn://asset/table/postgresql/shop.raw.refunds_old", "refunds_old", ""},
		{"mrn://asset/table/mysql/till.shop", "shop", ""},
		{"mrn://asset/view/bigquery/acme.sales.by_day", "sales.by_day", ""},
		{"mrn://asset/file/s3/lake/landing/parcels", "parcels", ""},
		{"mrn://asset/table/bigquery/acme-prod.sales.order-items", "order-items", ""},
		{"mrn://asset/table/pg/shop.arch.2024", "2024", ""},
		{"mrn://asset/table/pg/mention", "mention", "Copied from shop.marts.refunds with marts.refunds"},
	} {
		addAsset(t, db, a[1], a[1], a[2], `{}`)
		_, err := db.Exec(t.Context(), `UPDATE assets SET mrn = $2, updated_at = now() + make_interval(secs => $3) WHERE id = $1`, a[1], a[0], i)
		require.NoError(t, err)
	}
	for query, want := range map[string][]string{
		"shop":                            {"shop", "mention", "2024", "refunds_old", "payments", "refunds"},
		"marts":                           {"mention", "payments", "refunds"},
		"till":                            {"shop"},
		"marts refunds":                   {"refunds"},
		"refunds marts":                   {"refunds"},
		"payments shop":                   {"payments"},
		"marts.refunds":                   {"refunds", "mention"},
		"SHOP.marts.Refunds":              {"refunds", "mention"},
		"acme-prod.sales.order-items":     {"order-items"},
		"sales.order-items":               {"order-items"},
		"acme-prod.sales":                 {"order-items"},
		"arch.2024":                       {"2024"},
		"shop.marts.refunds;":             {"refunds", "mention"},
		"'marts.refunds'":                 {"refunds", "mention"},
		`"shop"."marts"."refunds"`:        {"refunds", "mention"},
		`"shop"."marts"."refunds";`:       {"refunds", "mention"},
		`shop."marts".refunds`:            {"refunds", "mention"},
		"`acme-prod`.sales.`order-items`": {"order-items"},
		"shop.marts.refunds:":             {"refunds", "mention"},
		"shop.marts.refunds.":             {"refunds", "mention"},
		"'shop.marts.refunds',":           {"refunds", "mention"},
		"shop.marts":                      {"mention", "payments", "refunds"},
		"shop.refunds":                    {"refunds_old", "refunds"},
		"acme":                            {"order-items", "sales.by_day"},
		"acme by_day":                     {"sales.by_day"},
		"sales":                           {"sales.by_day", "order-items"},
		"landing":                         {"parcels"},
		"lake parcels":                    {"parcels"},
		"landing/parcels":                 {"parcels"},
		"shop.marts.refunds payments":     {},
	} {
		resp, err := svc.Search(t.Context(), Filter{Query: query})
		require.NoError(t, err)
		assert.Equal(t, want, names(resp.Results), query)
		assert.Equal(t, len(want), resp.Total, query)
	}
}

func TestCommentsFollowTheCatalog(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	found := func(word string) []string { return namesOf(t, svc, Filter{Query: word}) }
	commented(t, db, "f1", "inv_hdr", "", `{"comment": "Invoices", "rows": 1}`, "columns", `[]`)
	require.Equal(t, []string{"inv_hdr"}, found("invoices"))

	run := func(sql string) {
		_, err := db.Exec(t.Context(), sql)
		require.NoError(t, err)
	}
	run(`UPDATE assets SET metadata = '{"comment": "Quotations", "rows": 2}'`)
	assert.Empty(t, found("invoices"))
	assert.Equal(t, []string{"inv_hdr"}, found("quotations"))
	run(`UPDATE assets SET metadata = '{}'`)
	assert.Empty(t, found("quotations"))

	run(`INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ('f1', 'st', 'Three means overdue')`)
	assert.Equal(t, []string{"inv_hdr"}, found("overdue"))
	run(`UPDATE asset_field_annotations SET description = 'Three means lapsed'`)
	assert.Empty(t, found("overdue"))
	assert.Equal(t, []string{"inv_hdr"}, found("lapsed"))
	run(`DELETE FROM asset_field_annotations`)
	assert.Empty(t, found("lapsed"))
	run(`INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ('f1', 'st', 'Three means overdue')`)
	run(`DELETE FROM assets`)
	assert.Empty(t, found("overdue"))
}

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
