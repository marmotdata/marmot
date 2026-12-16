package assetrule

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/enrichment"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestRuleWritesRefuseNonWebLinks(t *testing.T) {
	// No store is needed because the links are refused before anything is saved.
	svc := NewService(nil, nil, nil, nil)
	q := "type:table"
	links := []ExternalLink{{Name: "Guide", URL: "https://example.com"}, {Name: "Run", URL: "javascript:alert(1)"}}

	_, err := svc.Create(context.Background(), CreateInput{Name: "Tables", RuleType: enrichment.RuleTypeQuery, QueryExpression: &q, Links: links}, nil)
	require.ErrorIs(t, err, ErrInvalidInput)
	assert.Contains(t, err.Error(), "http or https")

	_, err = svc.Update(context.Background(), "rule-1", UpdateInput{Links: links})
	require.ErrorIs(t, err, ErrInvalidInput)
}

func TestStoredNonWebRuleLinksAreLeftOutWhenRead(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	repo := NewPostgresRepository(db, quietRecorder{})
	members := NewPostgresMembershipRepository(db, quietRecorder{})

	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a1', 'orders', 'mrn://table/pg/orders', 'table', '{postgresql}', 'test')`)
	require.NoError(t, err)
	q := "type:table"
	now := time.Now().UTC()
	rule := &AssetRule{Name: "Tables", RuleType: enrichment.RuleTypeQuery, QueryExpression: &q, TermIDs: []string{}, IsEnabled: true, CreatedAt: now, UpdatedAt: now,
		Links: []ExternalLink{{Name: "Guide", URL: "https://example.com/guide"}, {Name: "Run", URL: "javascript:alert(1)"}}}
	require.NoError(t, repo.Create(ctx, rule))
	require.NoError(t, members.CreateMemberships(ctx, rule.ID, []string{"a1"}))

	links, err := repo.GetRuleManagedLinks(ctx, "a1")
	require.NoError(t, err)
	require.Len(t, links, 1)
	assert.Equal(t, "https://example.com/guide", links[0].URL)
}

func TestStoredNonWebRuleLinksAreLeftOutOfRules(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	repo := NewPostgresRepository(db, quietRecorder{})

	q := "type:table"
	now := time.Now().UTC()
	rule := &AssetRule{Name: "Tables", RuleType: enrichment.RuleTypeQuery, QueryExpression: &q, TermIDs: []string{}, IsEnabled: true, CreatedAt: now, UpdatedAt: now,
		Links: []ExternalLink{{Name: "Guide", URL: "https://example.com/guide"}, {Name: "Run", URL: "javascript:alert(1)"}}}
	require.NoError(t, repo.Create(ctx, rule))
	want := []ExternalLink{{Name: "Guide", URL: "https://example.com/guide"}}

	got, err := repo.Get(ctx, rule.ID)
	require.NoError(t, err)
	assert.Equal(t, want, got.Links)

	list, err := repo.List(ctx, 0, 10)
	require.NoError(t, err)
	require.NotEmpty(t, list.AssetRules)
	assert.Equal(t, want, list.AssetRules[0].Links)
}
