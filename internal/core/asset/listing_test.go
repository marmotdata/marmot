package asset

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The counts of a listing come from the ones that Marmot keeps or from statements of their own, and have to be what counting the rows of every page gives.
func TestAListingWithoutATextCountsWhatItsPagesHold(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	add := func(id, kind, providers, tags, metadata string, stub bool) {
		t.Helper()
		exec(`INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, created_by, is_stub) VALUES ($1::text, $1::text, 'mrn://asset/x/y/' || $1::text, $2, $3, $4, $5, 'test', $6)`, id, kind, providers, tags, metadata, stub)
	}
	add("orders", "Table", "{PostgreSQL}", "{money,gold}", `{"partition_key": "day"}`, false)
	for i := range 5 {
		add(fmt.Sprintf("orders_p%d", i), "Table", "{PostgreSQL}", "{money}", "{}", false)
		exec(`INSERT INTO asset_partitions (asset_id, tables, own) VALUES ($1, '{orders}', $2) ON CONFLICT (asset_id) DO UPDATE SET tables = EXCLUDED.tables, own = EXCLUDED.own`, fmt.Sprintf("orders_p%d", i), i == 4)
	}
	add("model", "Model", "{dbt,PostgreSQL}", "{gold}", "{}", false)
	add("bare", "Topic", "{}", "{}", "{}", false)
	add("named only", "Table", "{PostgreSQL}", "{money}", "{}", true)
	add("elsewhere", "Ghost", "{Phantom}", "{}", "{}", true)
	entry := func(id string, stub bool, confirm any, review string) {
		t.Helper()
		add(id, "Policy", "{Marmot}", "{money}", "{}", stub)
		exec(`INSERT INTO knowledge_entries (asset_id, kind, status, confirm_by, review_reason) VALUES ($1, 'policy', 'active', $2, $3)`, id, confirm, review)
	}
	entry("stands", false, nil, "")
	entry("held", false, nil, "look again")
	entry("unconfirmed", true, "2026-01-01", "")
	entry("stub and held", true, nil, "look again")
	exec(`INSERT INTO asset_owners (asset_id, user_id) SELECT a, u.id FROM users u, unnest('{orders,orders_p1,model,held,named only}'::text[]) a WHERE u.username = 'admin'`)
	var admin string
	require.NoError(t, db.QueryRow(t.Context(), `SELECT id::text FROM users WHERE username = 'admin'`).Scan(&admin))
	person := "user"

	repo := NewPostgresRepository(db, quietRecorder{})
	narrowed := map[string]SearchFilter{
		"everything":         {},
		"no types":           {Types: []string{}},
		"a type":             {Types: []string{"Table"}},
		"a type asked twice": {Types: []string{"Table", "Table", "Policy"}},
		"a type of stubs":    {Types: []string{"Ghost"}},
		"a type of nothing":  {Types: []string{"Queue"}},
		"a provider":         {Providers: []string{"PostgreSQL"}},
		"a tag":              {Tags: []string{"money"}},
		"two tags":           {Tags: []string{"money", "gold"}},
		"an owner":           {OwnerType: &person, OwnerID: &admin},
		"all at once":        {Types: []string{"Table"}, Providers: []string{"PostgreSQL"}, Tags: []string{"money"}, OwnerType: &person, OwnerID: &admin},
	}
	for name, filter := range narrowed {
		for option := range 8 {
			filter.IncludeStubs, filter.NotHeld, filter.FoldPartitions = option&1 > 0, option&2 > 0, option&4 > 0
			t.Run(fmt.Sprintf("%s, stubs %t, not held %t, folded %t", name, filter.IncludeStubs, filter.NotHeld, filter.FoldPartitions), func(t *testing.T) {
				want := AvailableFilters{Types: map[string]int{}, Providers: map[string]int{}, Tags: map[string]int{}}
				total, last := 0, ""
				filter.Limit, filter.Offset = 3, 0
				for {
					page, _, _, err := repo.Search(t.Context(), filter, false)
					require.NoError(t, err)
					for _, a := range page {
						assert.Greater(t, a.ID, last, "in the order of the ids")
						last = a.ID
						total++
						want.Types[a.Type]++
						for _, p := range a.Providers {
							want.Providers[p]++
						}
						for _, tag := range a.Tags {
							want.Tags[tag]++
						}
					}
					if len(page) < filter.Limit {
						break
					}
					filter.Offset += filter.Limit
				}
				_, n, none, err := repo.Search(t.Context(), filter, false)
				require.NoError(t, err)
				assert.Equal(t, total, n)
				assert.Empty(t, none.Types)
				_, n, got, err := repo.Search(t.Context(), filter, true)
				require.NoError(t, err)
				assert.Equal(t, total, n)
				assert.Equal(t, want, got)
				skipped := filter
				skipped.SkipTagCounts = true
				_, _, got, err = repo.Search(t.Context(), skipped, true)
				require.NoError(t, err)
				assert.Equal(t, want.Types, got.Types)
				assert.Equal(t, want.Providers, got.Providers)
			})
		}
	}
}
