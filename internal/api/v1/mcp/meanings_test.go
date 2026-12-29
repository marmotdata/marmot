package mcp

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestEveryMeaningOfANameIsTold(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO teams (name, description, tags) VALUES ('Sales team', '', '{}'), ('Support team', '', '{}');
		INSERT INTO glossary_terms (name, definition) VALUES ('Sales', 'd'), ('Support', 'd'), ('Gross margin', 'Revenue less costs.');
		INSERT INTO glossary_terms (name, definition, parent_term_id, created_at, updated_at, deleted_at)
			SELECT 'Active customer', 'Bought in 30 days.', id, '2026-01-01'::timestamptz, '2026-02-03'::timestamptz, NULL::timestamptz FROM glossary_terms WHERE name = 'Sales' UNION ALL
			SELECT 'active customer', 'Has an open ticket.', id, '2026-01-02', '2026-03-04', NULL FROM glossary_terms WHERE name = 'Support' UNION ALL
			SELECT 'Active Customer', 'A meaning nobody uses any more.', NULL, '2025-01-01', '2025-01-01', now();
		INSERT INTO glossary_term_owners (glossary_term_id, team_id) SELECT g.id, t.id FROM glossary_terms g, teams t WHERE g.definition = 'Bought in 30 days.' AND t.name = 'Sales team' OR g.definition = 'Has an open ticket.' AND t.name = 'Support team';
		INSERT INTO glossary_term_writers (term_id, writer) SELECT id, 'run:nightly/dbt#schedule:1' FROM glossary_terms WHERE definition = 'Bought in 30 days.' UNION ALL SELECT id, 'ui' FROM glossary_terms WHERE definition = 'Has an open ticket.';
		-- Names that hold the one asked for, before it in the alphabet
		INSERT INTO glossary_terms (name, definition) SELECT 'A gross margin ' || i, 'd' FROM generate_series(10, 30) i;
		INSERT INTO glossary_terms (name, definition, created_at) SELECT 'Order', 'Meaning ' || i || '.', now() + i * interval '1 second' FROM generate_series(1, 12) i;
		INSERT INTO glossary_terms (name, definition) VALUES ('Wild', 'd'), ('W%', 'Only this.')`)
	require.NoError(t, err)
	ask := asked(t, db)
	both := func(name string) []string {
		return []string{ask("lookup_term", map[string]any{"term_id": name}), ask("fetch", map[string]any{"id": name}), ask("fetch", map[string]any{"id": "term:" + name})}
	}

	for _, text := range both("active customer") {
		assert.Contains(t, text, `2 glossary terms are called "Active customer". Give each meaning and whose it is; don't pick one.`)
		sales, support, ok := strings.Cut(text, "# active customer (glossary term)")
		require.True(t, ok, text)
		for _, want := range []string{"Owners: Sales team (team)", "Under: Sales", "Source: dbt", "(2026-02-03)", "> Bought in 30 days."} {
			assert.Contains(t, sales, want)
		}
		for _, want := range []string{"Owners: Support team (team)", "Under: Support", "Source: written in Marmot", "(2026-03-04)", "> Has an open ticket."} {
			assert.Contains(t, support, want)
		}
		assert.NotContains(t, text, "nobody uses")
		assert.NotContains(t, text, "nightly", "a pipeline's name is not a glossary reader's to know")
	}

	var id string
	require.NoError(t, db.QueryRow(t.Context(), `SELECT id::text FROM glossary_terms WHERE name = 'Gross margin'`).Scan(&id))
	for _, text := range both("gross margin") {
		assert.Equal(t, ask("lookup_term", map[string]any{"term_id": id}), text, "one of a name is read as it is by its id")
		assert.Contains(t, text, "Assets linked to it")
	}

	for _, text := range both("Order") {
		assert.Contains(t, text, `12 glossary terms are called "Order"; the first 10 are here.`)
		assert.Len(t, regexp.MustCompile(`(?m)^> Meaning \d+\.$`).FindAllString(text, -1), 10)
	}
	assert.Contains(t, both("W%")[0], "Only this.")
	assert.Contains(t, both("Nothing like it")[0], "not_found")
}
