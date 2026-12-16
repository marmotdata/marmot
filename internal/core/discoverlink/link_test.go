package discoverlink

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/search"
)

func TestBuildFilters(t *testing.T) {
	l, err := Build(Input{Kind: "assets", Types: []string{" Table ", ""}, Providers: []string{"PostgreSQL"}, Tags: []string{"pii", "a,b"}, Owners: []string{"u1", "t1"}})
	require.NoError(t, err)
	u, err := url.Parse(l.Path)
	require.NoError(t, err)
	assert.Equal(t, "/discover", u.Path)
	q := u.Query()
	assert.Equal(t, "asset", q.Get("kind"))
	assert.Equal(t, "Table", q.Get("types"))
	assert.Equal(t, "PostgreSQL", q.Get("providers"))
	assert.Equal(t, "pii", q.Get("tags"), "a value with a comma would split, so it is dropped")
	assert.Equal(t, "u1,t1", q.Get("owner"))
	assert.True(t, l.Countable)
	assert.Empty(t, l.Note)
}

func TestBuildKnowledgeNamesItsTypes(t *testing.T) {
	l, err := Build(Input{Kind: "knowledge"})
	require.NoError(t, err)
	assert.Equal(t, "asset", l.Params.Get("kind"))
	assert.Contains(t, l.Params.Get("types"), "Policy")
}

func TestBuildQuery(t *testing.T) {
	l, err := Build(Input{Query: `@type: "table"  AND @provider: "kafka"`})
	require.NoError(t, err)
	assert.Equal(t, `@type: "table" AND @provider: "kafka"`, l.Params.Get("q"), "whitespace is collapsed")
	assert.True(t, l.Countable, "a query of fields only is counted")

	words, err := Build(Input{Query: "orders"})
	require.NoError(t, err)
	assert.False(t, words.Countable, "word searches are not counted")
}

func TestBuildLeavesOutAnUnreadableQuery(t *testing.T) {
	for _, q := range []string{`@nosuchfield: "x"`, `"unclosed`, `(a OR b`, strings.Repeat("a ", 200)} {
		l, err := Build(Input{Query: q, Tags: []string{"pii"}})
		require.NoError(t, err, q)
		assert.Empty(t, l.Params.Get("q"), q)
		assert.Contains(t, l.Note, "could not be read", q)
	}
	_, err := Build(Input{Query: `"unclosed`})
	assert.ErrorIs(t, err, ErrNoFilters, "a link with nothing left would list everything")
}

func TestBuildRefusesBadInput(t *testing.T) {
	_, err := Build(Input{})
	assert.ErrorIs(t, err, ErrNoFilters)
	_, err = Build(Input{Kind: "pipeline"})
	assert.Error(t, err)
	many := make([]string, 40)
	for i := range many {
		many[i] = strings.Repeat("x", 20)
	}
	_, err = Build(Input{Tags: many})
	assert.Error(t, err, "too long a link")
}

func TestSearchFilterCountsWhatDiscoverLists(t *testing.T) {
	l, err := Build(Input{Kind: "asset", Types: []string{"Table"}, Owners: []string{"u1"}, Query: `@provider: "kafka"`})
	require.NoError(t, err)
	f := l.SearchFilter()
	assert.Equal(t, []search.ResultType{search.ResultTypeAsset}, f.Types)
	assert.Equal(t, []string{"Table"}, f.AssetTypes)
	assert.Equal(t, []string{"u1"}, f.Owners)
	assert.Equal(t, `@provider: "kafka"`, f.Query)
	assert.Equal(t, 1, f.Limit)

	terms, err := Build(Input{Kind: "term", Tags: []string{"pii"}})
	require.NoError(t, err)
	assert.Empty(t, terms.SearchFilter().Tags, "asset filters do not narrow other kinds, as in Discover")
}

func TestLabel(t *testing.T) {
	assert.Equal(t, "See all 12 in Discover", Label(12))
	assert.Equal(t, "See all in Discover", Label(0))
}
