package mcp

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataproduct"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/mcp"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

type quietRecorder struct{}

func (quietRecorder) RecordSearchQuery(context.Context, string, string)               {}
func (quietRecorder) RecordAssetView(context.Context, string, string, string, string) {}
func (quietRecorder) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (quietRecorder) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
func (quietRecorder) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }

// asked calls the tools a model is offered over the catalogue in db.
func asked(t *testing.T, db *pgxpool.Pool, more ...string) func(tool string, args map[string]any) string {
	t.Helper()
	assets := asset.NewService(asset.NewPostgresRepository(db, quietRecorder{}))
	entries, pages, teams := knowledge.NewService(knowledge.NewPostgresRepository(db)), docs.NewService(docs.NewPostgresRepository(db)), team.NewService(team.NewPostgresRepository(db))
	server := mcp.NewServer(assets, glossary.NewService(glossary.NewPostgresRepository(db, quietRecorder{})), user.NewService(user.NewPostgresRepository(db)),
		&teamServiceAdapter{teamService: teams}, dataproduct.NewService(dataproduct.NewPostgresRepository(db, quietRecorder{})),
		lineage.NewService(lineage.NewPostgresRepository(db), assets), search.NewService(search.NewPostgresRepository(db, quietRecorder{})), nil, &config.Config{}, nil,
		entries, pages).WithNotes(notes.New(assets, entries, pages, teams))
	reader := auth.NewServiceAccountPrincipal("sa-1", "reader", []string{"agent"}, append([]string{"assets:view", "glossary:view", "teams:view", "users:view", "knowledge:view"}, more...))
	here, there := mcpsdk.NewInMemoryTransports()
	_, err := server.CreateMCPServer(t.Context(), reader, "").Connect(t.Context(), there, nil)
	require.NoError(t, err)
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), here, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return func(tool string, args map[string]any) string {
		t.Helper()
		res, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tool, Arguments: args})
		require.NoError(t, err)
		require.NotEmpty(t, res.Content)
		return res.Content[0].(*mcpsdk.TextContent).Text
	}
}

func TestNobodyWhoseAccountIsClosedIsOfferedAsAnOwner(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO users (username, name, active) VALUES ('gwen@x.io', 'Gwen Gone', false), ('gil@x.io', 'Gil Gone', false), ('lea@x.io', 'Lea Live', true), ('ivo@x.io', 'Ivo Invited', false)`)
	exec(`INSERT INTO user_identities (user_id, provider, provider_user_id, provider_email) SELECT id, 'google', username, username FROM users`)
	exec(`INSERT INTO user_invites (user_id, token_hash, email, expires_at) SELECT id, 'h', username, NOW() + interval '7 days' FROM users WHERE username = 'ivo@x.io'`)
	exec(`INSERT INTO teams (name, description, tags) VALUES ('Finance', '', '{}'), ('Emptied', '', '{}')`)
	exec(`INSERT INTO team_members (team_id, user_id, role, source) SELECT t.id, u.id, 'member', 'manual' FROM teams t, users u WHERE t.name = 'Finance' AND u.name IN ('Gwen Gone', 'Lea Live') OR t.name = 'Emptied' AND u.name = 'Gwen Gone'`)
	// Each thing is named after who owns it
	for name, owners := range map[string][]string{"onlyclosed": {"Gwen Gone"}, "bothclosed": {"Gwen Gone", "Gil Gone"}, "oneleft": {"Gwen Gone", "Lea Live"}, "teamleft": {"Gwen Gone", "Finance"}, "invited": {"Ivo Invited"}, "nobody": nil} {
		exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, $1::text, 'mrn://asset/table/pg/' || $1::text, 'Table', '{PostgreSQL}', 't'), ('policy-' || $1::text, 'policy-' || $1::text, 'mrn://asset/policy/marmot/' || $1::text, 'Policy', '{Marmot}', 't')`, name)
		exec(`INSERT INTO glossary_terms (name, definition) VALUES ('term-' || $1::text, 'd')`, name)
		exec(`INSERT INTO data_products (name) VALUES ('product-' || $1::text)`, name)
		for _, owner := range owners {
			who := `(SELECT id FROM users WHERE name = $2), (SELECT id FROM teams WHERE name = $2)`
			exec(`INSERT INTO asset_owners (asset_id, user_id, team_id) VALUES ($1::text, `+who+`), ('policy-' || $1::text, `+who+`)`, name, owner)
			exec(`INSERT INTO glossary_term_owners (glossary_term_id, user_id, team_id) SELECT id, `+who+` FROM glossary_terms WHERE name = 'term-' || $1::text`, name, owner)
			exec(`INSERT INTO data_product_owners (data_product_id, user_id, team_id) SELECT id, `+who+` FROM data_products WHERE name = 'product-' || $1::text`, name, owner)
		}
	}
	ask := asked(t, db)

	look := func(name string) map[string]string {
		return map[string]string{
			"fetch":            ask("fetch", map[string]any{"id": name}),
			"discover_data":    ask("discover_data", map[string]any{"id": "mrn://asset/table/pg/" + name}),
			"find_ownership":   ask("find_ownership", map[string]any{"asset_id": "mrn://asset/table/pg/" + name}),
			"search":           ask("search", map[string]any{"query": name, "kinds": []string{"asset"}}),
			"a term":           ask("lookup_term", map[string]any{"term_id": "term-" + name}),
			"a term found":     ask("search", map[string]any{"query": "term-" + name, "kinds": []string{"term"}}),
			"a product":        ask("explore_data_products", map[string]any{"name": "product-" + name}),
			"a product found":  ask("search", map[string]any{"query": "product-" + name, "kinds": []string{"data_product"}}),
			"read_knowledge":   ask("read_knowledge", map[string]any{"id": "policy-" + name}),
			"search_knowledge": ask("search_knowledge", map[string]any{"query": "policy-" + name}),
		}
	}
	ids := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f-]{27}`)
	like := func(text, name string) string {
		return ids.ReplaceAllString(strings.ReplaceAll(text, name, "it"), "id")
	}
	nobody := look("nobody")
	for name, want := range map[string]string{"onlyclosed": "", "bothclosed": "", "oneleft": "Lea Live", "teamleft": "Finance", "invited": "Ivo Invited"} {
		for told, text := range look(name) {
			assert.NotContains(t, text, "Gone", "%s of %s names someone who left", told, name)
			assert.NotContains(t, text, "gwen@x.io", "%s of %s", told, name)
			assert.Contains(t, text, want, "%s of %s", told, name)
			if want == "" {
				assert.Equal(t, like(nobody[told], "nobody"), like(text, name), "%s of %s gives away that there was an owner", told, name)
			}
		}
	}
	for told, text := range nobody {
		for _, never := range []string{"Nobody is accountable", "Nobody owns", "unowned", "Nobody was made"} {
			assert.NotContains(t, text, never, "%s says of a thing with a closed owner that it never had one", told)
		}
	}

	members := ask("explore_teams", map[string]any{"team_name": "Finance"})
	assert.Contains(t, members, "Members (1):")
	assert.NotContains(t, members, "Gwen")
	assert.Contains(t, ask("explore_teams", map[string]any{"team_name": "Emptied"}), "Members (0):\nNobody to ask.")

	// The page of the asset still has them all
	owners, err := team.NewPostgresRepository(db).ListAssetOwners(t.Context(), "bothclosed")
	require.NoError(t, err)
	require.Len(t, owners, 2)
	assert.Equal(t, "Gil Gone", owners[0].Name)
}

func TestAClosedAccountASourceNamesIsNotOffered(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO users (username, name, active) VALUES ('gwen@x.io', 'Gwen Gone', false), ('lea@x.io', 'Lea Live', true);
		INSERT INTO assets (id, name, mrn, type, providers, created_by, metadata) VALUES
			('a', 'left', 'mrn://asset/table/pg/left', 'Table', '{PostgreSQL}', 't', '{"owners": ["gwen@x.io"], "owners_from": "dbt"}'),
			('b', 'mixed', 'mrn://asset/table/pg/mixed', 'Table', '{PostgreSQL}', 't', '{"owners": ["gwen@x.io", "lea@x.io"]}'),
			('c', 'replaced', 'mrn://asset/table/pg/replaced', 'Table', '{PostgreSQL}', 't', '{"owners": ["lea@x.io"]}');
		INSERT INTO asset_owners (asset_id, user_id) SELECT 'c', id FROM users WHERE name = 'Gwen Gone'`)
	require.NoError(t, err)
	ask := asked(t, db)
	for name, want := range map[string]string{"left": "to ask", "mixed": `"lea@x.io" (the user "Lea Live" here)`, "replaced": `Named by the source: "lea@x.io"`} {
		for tool, arg := range map[string]string{"fetch": "id", "find_ownership": "asset_id"} {
			text := ask(tool, map[string]any{arg: "mrn://asset/table/pg/" + name})
			assert.Contains(t, text, want, "%s of %s", tool, name)
			assert.NotContains(t, strings.ToLower(text), "gwen", "%s of %s", tool, name)
		}
	}
}

func TestTheOwnerSettingsOfASourceNameNoClosedAccount(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO users (username, name, active) VALUES ('gwen', 'Gwen Gone', false), ('lea@x.io', 'Lea Live', true), ('shared@x.io', 'Sam Shared', true);
		INSERT INTO user_identities (user_id, provider, provider_user_id, provider_email) SELECT id, 'google', 'g', 'Gwen@x.io' FROM users WHERE username = 'gwen';
		INSERT INTO user_identities (user_id, provider, provider_user_id, provider_email) SELECT id, 'okta', 'g', 'shared@x.io' FROM users WHERE username = 'gwen';
		INSERT INTO glossary_terms (name, definition, metadata) VALUES ('synced', 'd', '{"owners": ["gwen@x.io"], "tier": "one"}')`)
	require.NoError(t, err)
	for name, metadata := range map[string]string{
		"beside":  `{"owners": ["gwen@x.io", "lea@x.io"]}`,
		"sixth":   `{"owners": ["a@y.io", "b@y.io", "c@y.io", "d@y.io", "e@y.io", "gwen"]}`,
		"single":  `{"owner": "gwen", "owner_name": "Gwen Gone"}`,
		"objects": `{"owners": [{"name": "Gwen", "email": "gwen@x.io"}], "owners_from": "dbt"}`,
		"shared":  `{"owners": ["shared@x.io"]}`,
	} {
		_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by, metadata) VALUES ($1::text, $1::text, 'mrn://asset/table/pg/' || $1::text, 'Table', '{PostgreSQL}', 't', $2::jsonb)`, name, metadata)
		require.NoError(t, err)
	}
	_, err = db.Exec(t.Context(), `INSERT INTO asset_owners (asset_id, user_id) SELECT 'beside', id FROM users WHERE name = 'Lea Live'`)
	require.NoError(t, err)
	ask := asked(t, db, "assets:manage")
	flag := func(name string) bool {
		return strings.Contains(ask("search", map[string]any{"query": name, "kinds": []string{"asset"}}), "no owner to ask")
	}
	for name, unowned := range map[string]bool{"beside": false, "sixth": false, "single": true, "objects": true, "shared": false} {
		card := ask("fetch", map[string]any{"id": name})
		assert.NotContains(t, strings.ToLower(card), "gwen", name)
		assert.NotContains(t, card, "owners_from", name)
		assert.Equal(t, unowned, strings.Contains(card, "none to ask about this asset"), card)
		assert.Equal(t, unowned, flag(name), "search and the card of %s differ", name)
	}
	assert.Contains(t, ask("fetch", map[string]any{"id": "shared"}), `Named by the source: "shared@x.io"`, "an address a live account has too stays")
	term := ask("lookup_term", map[string]any{"term_id": "synced"})
	assert.NotContains(t, term, "gwen")
	assert.Contains(t, term, "tier: one")

	// Did you mean
	assert.NotContains(t, ask("find_ownership", map[string]any{"username": "gwe"}), `"gwen"`)
	assert.Contains(t, ask("find_ownership", map[string]any{"username": "lea"}), "lea@x.io")

	adding := func(who string) string {
		return ask("manage_owners", map[string]any{"id": "single", "action": "add", "owner_type": "user", "owner": who})
	}
	assert.Contains(t, adding("gwen"), "Their account is closed")
	assert.NotContains(t, adding("lea@x.io"), "closed")
}
