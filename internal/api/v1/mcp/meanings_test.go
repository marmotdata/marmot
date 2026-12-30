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

func TestAWriteByNameAsksWhichOfSeveralIsMeant(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO users (username, name) VALUES ('ana', 'Ana'), ('billing', 'Bill Ing');
		INSERT INTO teams (name, description, tags) VALUES ('Sales team', '', '{}'), ('billing', '', '{}'), ('Finance', '', '{}'), ('finance', '', '{}'), ('data-eng', '', '{}');
		INSERT INTO glossary_terms (id, name, definition) VALUES ('00000000-0000-0000-0000-0000000000a0', 'Sales', 'd'), ('00000000-0000-0000-0000-0000000000b0', 'Only one', 'd');
		INSERT INTO glossary_terms (id, name, definition, parent_term_id, created_at) VALUES
			('00000000-0000-0000-0000-0000000000a1', 'Order', 'A sale.', '00000000-0000-0000-0000-0000000000a0', '2026-01-01'),
			('00000000-0000-0000-0000-0000000000a2', 'order', 'A work order.', NULL, '2026-01-02');
		INSERT INTO glossary_term_owners (glossary_term_id, team_id) SELECT '00000000-0000-0000-0000-0000000000a1', id FROM teams WHERE name = 'Sales team';
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('t', 'lines', 'mrn://asset/table/pg/lines', 'Table', '{PostgreSQL}', 't');
		INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'n' || i, 'orders archive ' || i, 'mrn://asset/table/pg/archive' || i, 'Table', '{PostgreSQL}', 't' FROM generate_series(1, 30) i;
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('o1', 'orders', 'mrn://asset/table/pg/orders', 'Table', '{PostgreSQL}', 't'), ('o2', 'orders', 'mrn://asset/table/mysql/orders', 'Table', '{MySQL}', 't'), ('m', 'acme/marmot', 'mrn://asset/repository/github/acme/marmot', 'Repository', '{GitHub}', 't')`)
	require.NoError(t, err)
	ask := asked(t, db, "assets:manage", "glossary:manage")
	const sale, work = "00000000-0000-0000-0000-0000000000a1", "00000000-0000-0000-0000-0000000000a2"
	update := func(args map[string]any) string { return ask("update_entity", args) }

	for what, args := range map[string]map[string]any{
		"a definition by name":  {"id": "Order", "definition": "New"},
		"a definition by term:": {"id": "term:ORDER", "definition": "New"},
		"a link":                {"id": "mrn://asset/table/pg/lines", "add_terms": []string{"Order"}},
	} {
		text := update(args)
		assert.NotContains(t, text, "Preview", what)
		assert.Contains(t, text, `Error (ambiguous): 2 glossary terms are called "Order". Nothing was changed. Ask which is meant, then give its id:`, what)
		assert.Contains(t, text, "- "+sale+", under Sales. Owners: Sales team (team)", what)
		assert.Contains(t, text, "- "+work+", at the top. Owners: none to ask", what)
	}
	assert.Contains(t, update(map[string]any{"id": "term:" + work, "definition": "New"}), "Preview")
	assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "add_terms": []string{sale}}), "link term Order ("+sale+", under Sales. Owners: Sales team (team))")
	assert.Contains(t, update(map[string]any{"id": "term:" + work, "definition": "New"}), "the glossary term order ("+work+", at the top.")
	assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "add_terms": []string{"only one"}}), "- link term Only one\n")

	// A term of the same name made after the preview is not taken for the one approved, nor does it let the approved one through
	approved := map[string]any{"id": "Only one", "definition": "New"}
	approved["preview_id"] = regexp.MustCompile(`preview_id "([^"]+)"`).FindStringSubmatch(update(approved))[1]
	_, err = db.Exec(t.Context(), `INSERT INTO glossary_terms (name, definition) VALUES ('Only one', 'Another')`)
	require.NoError(t, err)
	assert.Contains(t, update(approved), "Error (ambiguous)")

	// Only one of them is on the asset, so what to take off is plain
	_, err = db.Exec(t.Context(), `INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ('t', $1, 'user')`, work)
	require.NoError(t, err)
	assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "remove_terms": []string{"Order"}}), "unlink term order")
	_, err = db.Exec(t.Context(), `INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ('t', $1, 'user')`, sale)
	require.NoError(t, err)
	assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "remove_terms": []string{"Order"}}), "Error (ambiguous)")

	for _, tool := range []string{"update_entity", "manage_tags"} {
		text := ask(tool, map[string]any{"id": "orders", "add_tags": []string{"gold"}})
		assert.Contains(t, text, "Error (ambiguous)", "%s took one of two assets called orders", tool)
		assert.Contains(t, text, "mrn://asset/table/mysql/orders")
		assert.Contains(t, text, "mrn://asset/table/pg/orders")
	}

	assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "add_owners": []string{"billing"}}), `Error (ambiguous): "billing" could be any of these. Nothing was changed. Ask which is meant, then give its id:`)
	assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "add_owners": []string{"user:billing"}}), "add owner Bill Ing (user)")
	assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "add_owners": []string{"FINANCE"}}), "Error (ambiguous)")
	assert.Contains(t, ask("manage_owners", map[string]any{"id": "mrn://asset/table/pg/lines", "action": "add", "owner_type": "team", "owner": "finance"}), "Error (ambiguous)", "two teams differ in capitals only")
	var finance string
	require.NoError(t, db.QueryRow(t.Context(), `SELECT id::text FROM teams WHERE name = 'finance'`).Scan(&finance))
	assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "add_owners": []string{"team:" + finance}}), "add owner finance (team)")
	assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "add_owners": []string{"DATA-ENG"}}), "add owner data-eng (team)")
	for _, like := range []string{"data_eng", "data%", "%"} {
		assert.Contains(t, update(map[string]any{"id": "mrn://asset/table/pg/lines", "add_owners": []string{like}}), "Error (not_found)", like)
	}

	// marmot is only like acme/marmot, which reading takes it for and a change does not
	assert.Contains(t, ask("fetch", map[string]any{"id": "marmot"}), "# acme/marmot")
	assert.Contains(t, update(map[string]any{"id": "marmot", "add_tags": []string{"gold"}}), "Error (ambiguous)")
	assert.Contains(t, ask("create_knowledge", map[string]any{"kind": "guide", "title": "How it works", "summary": "s", "writeup": "w", "applies_to": []string{"marmot"}}), `Not linked to "marmot"`)
	assert.Contains(t, update(map[string]any{"id": "ACME/marmot", "add_tags": []string{"gold"}}), "Preview")

	var definitions, tagged int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM glossary_terms WHERE definition = 'New' OR user_definition = 'New'), (SELECT count(*) FROM assets WHERE cardinality(tags) > 0)`).Scan(&definitions, &tagged))
	assert.Zero(t, definitions+tagged)
}

func TestAnAssetsTermIsReadByItsOwnID(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO glossary_terms (id, name, definition, created_at) VALUES ('00000000-0000-0000-0000-0000000000a1', 'Order', 'A sale.', '2026-01-01'), ('00000000-0000-0000-0000-0000000000a2', 'Order', 'A work order.', '2026-01-02');
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('t', 'lines', 'mrn://asset/table/pg/lines', 'Table', '{PostgreSQL}', 't');
		INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ('t', '00000000-0000-0000-0000-0000000000a2', 'user')`)
	require.NoError(t, err)
	ask := asked(t, db)
	said := regexp.MustCompile(`\nGlossary terms: Order \((\S+)\) \(fetch a term by its id for the definition\)\n`).FindStringSubmatch(ask("fetch", map[string]any{"id": "lines"}))
	require.NotNil(t, said)
	text := ask("fetch", map[string]any{"id": said[1]})
	assert.Contains(t, text, "> A work order.")
	assert.NotContains(t, text, "A sale.")
}
