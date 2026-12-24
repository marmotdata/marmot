package search

import (
	"context"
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
