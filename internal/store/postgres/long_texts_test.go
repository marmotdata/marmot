package postgres_test

import (
	"context"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type noMetrics struct{}

func (noMetrics) RecordSearchQuery(context.Context, string, string)               {}
func (noMetrics) RecordAssetView(context.Context, string, string, string, string) {}
func (noMetrics) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (noMetrics) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
func (noMetrics) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }

// variedText is text that hardly gets smaller when Postgres compresses it, unlike a letter or a sentence repeated. A word of its own in the middle is there to search for.
func variedText(r *rand.Rand, letters int, middle string) string {
	var b strings.Builder
	for b.Len() < letters {
		if middle != "" && b.Len() > letters/2 {
			b.WriteString(middle + " ")
			middle = ""
		}
		for range 3 + r.IntN(9) {
			b.WriteByte("abcdefghijklmnopqrstuvwxyz"[r.IntN(26)])
		}
		b.WriteByte(' ')
	}
	return b.String()[:letters]
}

// An index entry holds about 2,700 bytes, so an index that carries a text of any length refuses the row it is in.
func TestLongTextsAreSavedAndFound(t *testing.T) {
	pool := pgtest.TempDB(t)
	ctx := context.Background()
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the same text in every run
	const letters = 100_000
	assets := asset.NewService(asset.NewPostgresRepository(pool, noMetrics{}))
	save := func(name, kind, mrn, description string) *asset.Asset {
		t.Helper()
		a, err := assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &mrn, Type: kind, Providers: []string{"PostgreSQL"}, CreatedBy: "test", Description: &description})
		require.NoError(t, err)
		return a
	}

	table := save("orders", "Table", "mrn://asset/table/postgresql/shop.orders", variedText(r, letters, "walrus"))
	again := variedText(r, letters, "ptarmigan")
	_, err := assets.Update(ctx, table.ID, asset.UpdateInput{UserDescription: &again})
	require.NoError(t, err)

	policy := save("Retention", "Policy", "mrn://asset/policy/marmot/retention", variedText(r, letters, "narwhal"))
	_, err = knowledge.NewService(knowledge.NewPostgresRepository(pool)).Save(ctx, policy.ID, knowledge.SaveInput{Status: "active"}, "Alice")
	require.NoError(t, err)

	term := &glossary.GlossaryTerm{Name: "Churn", Definition: variedText(r, letters, "axolotl"), Tags: []string{"sales"}}
	require.NoError(t, glossary.NewPostgresRepository(pool, noMetrics{}).Create(ctx, term, nil))

	page := variedText(r, letters, "quokka")
	documented := save("customers", "Table", "mrn://asset/table/postgresql/shop.customers", "")
	_, err = docs.NewService(docs.NewPostgresRepository(pool)).CreatePage(ctx, docs.EntityTypeAsset, documented.ID, docs.CreatePageInput{Title: "Runbook", Content: &page}, nil)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `INSERT INTO teams (name, description, tags) VALUES ('Growth', $1, '{}')`, variedText(r, letters, "okapi"))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO data_products (name, description) VALUES ('Sales', $1)`, variedText(r, letters, "pangolin"))
	require.NoError(t, err)

	svc := search.NewService(search.NewPostgresRepository(pool, noMetrics{}))
	for word, want := range map[string]string{"ptarmigan": "orders", "narwhal": "Retention", "axolotl": "Churn", "quokka": "customers", "okapi": "Growth", "pangolin": "Sales", "cu": "customers", "ch": "Churn"} {
		found, err := svc.Search(ctx, search.Filter{Query: word, Limit: 5})
		require.NoError(t, err)
		if assert.NotEmpty(t, found.Results, word) {
			assert.Equal(t, want, found.Results[0].Name, word)
		}
	}

	for _, m := range migrateTo(t, pool, 0) {
		if strings.Contains(m.Name, "search_index_without_texts") {
			migrateTo(t, pool, m.Sequence-1)
		}
	}
	migrateTo(t, pool, 0)
	var indexes string
	require.NoError(t, pool.QueryRow(ctx, `SELECT string_agg(indexname, ',') FROM pg_indexes WHERE indexname LIKE 'idx_search_index_name_%' AND indexname NOT LIKE '%trgm'`).Scan(&indexes))
	assert.Equal(t, "idx_search_index_name_start", indexes, "the way back and forward again is open with long texts stored")
}
