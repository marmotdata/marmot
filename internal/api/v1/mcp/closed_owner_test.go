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

// toAsk is the line of an answer that says whom to ask.
func toAsk(t *testing.T, text string) string {
	t.Helper()
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "Owners: ") || strings.Contains(line, "no owner to ask") {
			return line
		}
	}
	t.Fatalf("nobody is said to ask or not: %s", text)
	return ""
}

func TestTheLineOfWhomToAskLeavesOutOnlyTheAddressesOfClosedAccounts(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO users (username, name, active) VALUES ('gwen@x.io', 'Gwen Gone', false), ('ops', 'Olaf Ops', false), ('lea@x.io', 'Lea Live', true), ('shared@x.io', 'Sam Shared', true), ('ivo@x.io', 'Ivo Invited', false);
		INSERT INTO user_identities (user_id, provider, provider_user_id, provider_email, provider_data) SELECT id, 'github', 'g', 'Olaf@x.io', '{"login": "gonehub"}' FROM users WHERE username = 'ops';
		INSERT INTO user_identities (user_id, provider, provider_user_id, provider_email) SELECT id, 'okta', 'g', 'shared@x.io' FROM users WHERE username = 'gwen@x.io';
		INSERT INTO user_invites (user_id, token_hash, email, expires_at) SELECT id, 'h', username, NOW() + interval '7 days' FROM users WHERE username = 'ivo@x.io';
		INSERT INTO teams (name, description, tags) VALUES ('Ops', '', '{}');
		INSERT INTO glossary_terms (name, definition, metadata) VALUES ('synced', 'd', '{"owners": ["gwen@x.io"]}')`)
	require.NoError(t, err)
	for _, c := range []struct{ name, owners, made, line string }{
		{"address", `["gwen@x.io"]`, "", ""},
		{"identity", `["OLAF@x.io "]`, "", ""},
		{"with-name", `["Gwen Gone <gwen@x.io>"]`, "", ""},
		{"directory", `["Gone, Gwen <gwen@x.io>", "Gwen [DE] <Gwen@x.io>", "Gwen: Data <gwen@x.io>"]`, "", ""},
		{"directory-live", `["Live, Lea <lea@x.io>"]`, "", `"Live, Lea <lea@x.io>"`},
		{"beside", `["Gwen <gwen@x.io>", "lea@x.io"]`, "", `"lea@x.io" (the user "Lea Live" here)`},
		{"sixth", `["gwen@x.io", "a@y.io", "b@y.io", "c@y.io", "d@y.io", "e@y.io"]`, "", `"a@y.io", "b@y.io", "c@y.io", "d@y.io", "e@y.io"`},
		{"word", `["ops"]`, "", `"ops"`},
		{"full-name", `["Gwen Gone"]`, "", `"Gwen Gone"`},
		{"login", `["@gonehub"]`, "", `"@gonehub"`},
		{"several", `["lea@x.io, gwen@x.io"]`, "", `"lea@x.io, gwen@x.io"`},
		{"shared", `["shared@x.io"]`, "", `"shared@x.io"`},
		{"invited", `["ivo@x.io"]`, "", `"ivo@x.io"`},
		{"replaced", `["lea@x.io"]`, "Gwen Gone", `Named by the source: "lea@x.io"`},
		{"live-here", `["gwen@x.io"]`, "Lea Live", "Lea Live (user)"},
		{"roles", `{"technical": "gwen@x.io", "business": "lea@x.io"}`, "", ""},
	} {
		_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by, metadata) VALUES ($1::text, $1::text, 'mrn://asset/table/pg/' || $1::text, 'Table', '{GitHub}', 't', jsonb_build_object('owners', $2::jsonb))`, c.name, c.owners)
		require.NoError(t, err)
		_, err = db.Exec(t.Context(), `INSERT INTO asset_owners (asset_id, user_id) SELECT $1, id FROM users WHERE name = $2`, c.name, c.made)
		require.NoError(t, err)
		ask := asked(t, db)
		card := ask("fetch", map[string]any{"id": c.name})
		line := toAsk(t, card)
		if c.line == "" {
			assert.Contains(t, line, "none to ask about this asset", c.name)
		} else {
			assert.Contains(t, line, c.line, c.name)
		}
		if c.name != "several" {
			assert.NotContains(t, strings.ToLower(line), "gwen@x.io", c.name)
		}
		assert.NotContains(t, line, "Olaf Ops", c.name)
		if c.made != "Lea Live" {
			assert.Equal(t, line, strings.NewReplacer("It has no owner to ask in Marmot.", "Owners: none to ask in Marmot.", "It has no owner to ask. Say so rather than guessing; the owners of what feeds it may know more.", "Owners: none to ask about this asset; say so if an answer depends on it.").Replace(toAsk(t, ask("find_ownership", map[string]any{"asset_id": c.name}))), c.name)
		}
		found := ask("search", map[string]any{"query": c.name, "kinds": []string{"asset"}})
		assert.Equal(t, c.line == "", strings.Contains(found, "- "+c.name+" (asset, Table) [no owner to ask]"), "search and the card of %s differ: %s", c.name, found)

		// What the source says is shown as it says it
		var inMetadata []string
		for _, who := range []string{"gwen@x.io", "OLAF@x.io", "lea@x.io", "@gonehub"} {
			if strings.Contains(c.owners, who) {
				inMetadata = append(inMetadata, who)
			}
		}
		for _, who := range inMetadata {
			assert.Contains(t, strings.ReplaceAll(card, line, ""), who, "the metadata of %s", c.name)
		}
	}
	assert.Contains(t, asked(t, db)("lookup_term", map[string]any{"term_id": "synced"}), "gwen@x.io")
}

func TestAPersonWithAClosedAccountIsNotAddedUnsaid(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO users (username, name, active) VALUES ('gwen', 'Gwen Gone', false), ('lea@x.io', 'Lea Live', true), ('ivo@x.io', 'Ivo Invited', false);
		INSERT INTO user_invites (user_id, token_hash, email, expires_at) SELECT id, 'h', username, NOW() + interval '7 days' FROM users WHERE username = 'ivo@x.io';
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a', 'thing', 'mrn://asset/table/pg/thing', 'Table', '{PostgreSQL}', 't')`)
	require.NoError(t, err)
	ask := asked(t, db, "assets:manage")
	for who, closed := range map[string]bool{"gwen": true, "lea@x.io": false, "ivo@x.io": false} {
		for tool, args := range map[string]map[string]any{
			"manage_owners": {"id": "thing", "action": "add", "owner_type": "user", "owner": who},
			"update_entity": {"id": "thing", "add_owners": []string{who}},
		} {
			text := ask(tool, args)
			assert.Contains(t, strings.ToLower(text), "nothing has changed yet", "%s %s", tool, who)
			assert.Equal(t, closed, strings.Contains(text, "Their account is closed"), "%s %s: %s", tool, who, text)
		}
	}

	// Did you mean
	assert.NotContains(t, ask("find_ownership", map[string]any{"username": "gwe"}), `"gwen"`)
	assert.Contains(t, ask("find_ownership", map[string]any{"username": "lea"}), "lea@x.io")
}
