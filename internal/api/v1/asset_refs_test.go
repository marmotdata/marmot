package v1

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

// Every change the assistant can ask for that takes an asset, with the asset named by its id, by its MRN and by an id nothing has. An answer that says it was made has to have made it.
func testNoAssetNoChange(t *testing.T, s *Server, db *pgxpool.Pool) {
	const (
		id     = "33333333-3333-4333-8333-333333333333"
		other  = "44444444-4444-4444-8444-444444444444"
		mrn    = "mrn://asset/table/postgres/parcels"
		target = "mrn://asset/table/postgres/vans"
		term   = "55555555-5555-4555-8555-555555555555"
		gone   = "66666666-6666-4666-8666-666666666666"
		prod   = "77777777-7777-4777-8777-777777777777"
		nobody = "88888888-8888-4888-8888-888888888888"
	)
	ctx := t.Context()
	users := user.NewService(user.NewPostgresRepository(db))
	admin, err := users.Create(ctx, user.CreateUserInput{Username: "refs-admin", Name: "Refs", Password: "a-long-password", RoleNames: []string{"admin"}})
	require.NoError(t, err)
	exec := func(sql string, args ...any) {
		_, err := db.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`UPDATE users SET must_change_password = false WHERE id = $1`, admin.ID)
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'parcels', $2, 'Table', '{postgres}', 'ada'), ($3, 'vans', $4, 'Table', '{postgres}', 'ada')`, id, mrn, other, target)
	exec(`UPDATE assets SET schema = '{"columns": "[{\"column_name\": \"wheels\", \"data_type\": \"int\"}]"}' WHERE id = $1`, other)
	exec(`INSERT INTO glossary_terms (id, name, definition, deleted_at) VALUES ($1, 'Parcel', 'A box', NULL), ($2, 'Crate', 'A bigger box', NOW())`, term, gone)
	exec(`INSERT INTO data_products (id, name) VALUES ($1, 'Delivery')`, prod)
	token, err := auth.NewService(auth.NewPostgresRepository(db), users).GenerateToken(ctx, admin, nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	call := signedIn(mux, token)

	esc := url.QueryEscape
	path := func(s string) string { return strings.ReplaceAll(url.PathEscape(s), "/", "%2F") }
	for _, c := range []struct {
		name, method, path, body string
		// made counts what the change leaves
		made string
	}{
		{"tag by id", "POST", "/api/v1/assets/tags/" + id, `{"tag":"cold"}`, `SELECT COUNT(*) FROM assets WHERE id = '` + id + `' AND 'cold' = ANY(tags)`},
		{"tag by MRN", "POST", "/api/v1/assets/tags/" + path(mrn), `{"tag":"warm"}`, `SELECT COUNT(*) FROM assets WHERE id = '` + id + `' AND 'warm' = ANY(tags)`},
		{"tag on nothing", "POST", "/api/v1/assets/tags/" + nobody, `{"tag":"cold"}`, `SELECT 0`},
		{"summary by MRN", "PUT", "/api/v1/assets/" + path(mrn), `{"user_description":"Boxes"}`, `SELECT COUNT(*) FROM assets WHERE id = '` + id + `' AND user_description = 'Boxes'`},
		{"summary on nothing", "PUT", "/api/v1/assets/" + nobody, `{"user_description":"Boxes"}`, `SELECT 0`},
		{"owner by id", "POST", "/api/v1/assets/owners/?asset_id=" + id, `{"owner_type":"user","owner_id":"` + admin.ID + `"}`, `SELECT COUNT(*) FROM asset_owners WHERE asset_id = '` + id + `'`},
		{"owner by MRN", "POST", "/api/v1/assets/owners/?asset_id=" + esc(target), `{"owner_type":"user","owner_id":"` + admin.ID + `"}`, `SELECT COUNT(*) FROM asset_owners WHERE asset_id = '` + other + `'`},
		{"owner on nothing", "POST", "/api/v1/assets/owners/?asset_id=" + nobody, `{"owner_type":"user","owner_id":"` + admin.ID + `"}`, `SELECT 0`},
		{"owner taken off nothing", "DELETE", "/api/v1/assets/owners/?asset_id=" + esc(mrn) + "&owner_type=user&owner_id=" + admin.ID, "", `SELECT 0`},
		{"term by id", "POST", "/api/v1/assets/terms/" + id, `{"term_ids":["` + term + `"]}`, `SELECT COUNT(*) FROM asset_terms WHERE asset_id = '` + id + `' AND glossary_term_id = '` + term + `'`},
		{"term by MRN", "POST", "/api/v1/assets/terms/" + path(target), `{"term_ids":["` + term + `"]}`, `SELECT COUNT(*) FROM asset_terms WHERE asset_id = '` + other + `'`},
		{"term on nothing", "POST", "/api/v1/assets/terms/" + nobody, `{"term_ids":["` + term + `"]}`, `SELECT 0`},
		{"term that was deleted", "POST", "/api/v1/assets/terms/" + id, `{"term_ids":["` + gone + `"]}`, `SELECT 0`},
		{"term taken off nothing", "DELETE", "/api/v1/assets/terms/" + path(mrn), `{"term_id":"` + term + `"}`, `SELECT 0`},
		{"column note by MRN", "PUT", "/api/v1/assets/field-annotations/" + path(mrn), `{"path":"weight","description":"In grams"}`, `SELECT COUNT(*) FROM asset_field_annotations WHERE asset_id = '` + id + `'`},
		{"column note where there is no such column", "PUT", "/api/v1/assets/field-annotations/" + other, `{"path":"wheel","description":"How many"}`, `SELECT 0`},
		{"column note with no schema named", "PUT", "/api/v1/assets/field-annotations/" + other, `{"path":"wheels","description":"How many"}`, `SELECT COUNT(*) FROM asset_field_annotations WHERE asset_id = '` + other + `' AND schema_name = 'columns'`},
		{"column note on nothing", "PUT", "/api/v1/assets/field-annotations/" + nobody, `{"path":"weight","description":"In grams"}`, `SELECT 0`},
		{"lineage by MRN", "POST", "/api/v1/lineage/direct", `{"source":"` + mrn + `","target":"` + target + `"}`, `SELECT COUNT(*) FROM lineage_edges WHERE source_mrn = '` + mrn + `' AND target_mrn = '` + target + `'`},
		{"lineage by id", "POST", "/api/v1/lineage/direct", `{"source":"` + other + `","target":"` + id + `"}`, `SELECT COUNT(*) FROM lineage_edges WHERE source_mrn = '` + target + `'`},
		{"lineage to nothing", "POST", "/api/v1/lineage/direct", `{"source":"` + mrn + `","target":"mrn://asset/table/postgres/nothing"}`, `SELECT 0`},
		{"lineage edge that is not there taken away", "DELETE", "/api/v1/lineage/direct/" + nobody, "", `SELECT 0`},
		{"lineage edge taken away by its asset's id", "DELETE", "/api/v1/lineage/direct/" + id, "", `SELECT 0`},
		{"product asset by id", "POST", "/api/v1/products/assets/" + prod, `{"asset_ids":["` + id + `"]}`, `SELECT COUNT(*) FROM data_product_memberships WHERE asset_id = '` + id + `'`},
		{"product asset by MRN", "POST", "/api/v1/products/assets/" + prod, `{"asset_ids":["` + target + `"]}`, `SELECT COUNT(*) FROM data_product_memberships WHERE asset_id = '` + other + `'`},
		{"product asset that is not there", "POST", "/api/v1/products/assets/" + prod, `{"asset_ids":["` + nobody + `"]}`, `SELECT 0`},
		{"product asset taken out that is not in", "DELETE", "/api/v1/products/assets/" + prod + "/" + other, "", `SELECT 0`},
		{"page by id", "POST", "/api/v1/docs/entity/asset/" + id + "/pages", `{"title":"Notes"}`, `SELECT COUNT(*) FROM doc_pages WHERE entity_id = '` + mrn + `' AND title = 'Notes'`},
		{"page by MRN", "POST", "/api/v1/docs/entity/asset/" + path(mrn) + "/pages", `{"title":"More"}`, `SELECT COUNT(*) FROM doc_pages WHERE entity_id = '` + mrn + `' AND title = 'More'`},
		{"page by MRN in the query", "POST", "/api/v1/docs/entity/asset/pages?entity_id=" + esc(mrn), `{"title":"Again"}`, `SELECT COUNT(*) FROM doc_pages WHERE entity_id = '` + mrn + `' AND title = 'Again'`},
		{"page on nothing", "POST", "/api/v1/docs/entity/asset/" + nobody + "/pages", `{"title":"Notes"}`, `SELECT 0`},
		{"page on a product that is not there", "POST", "/api/v1/docs/entity/data_product/" + nobody + "/pages", `{"title":"Notes"}`, `SELECT 0`},
		{"knowledge entry reviewed that is not one", "POST", "/api/v1/knowledge/entries/" + id + "/reviewed", `{}`, `SELECT 0`},
		{"knowledge entry status on nothing", "POST", "/api/v1/knowledge/entries/" + nobody + "/status", `{"status":"active"}`, `SELECT 0`},
		{"knowledge entry saved on nothing", "PUT", "/api/v1/knowledge/entries/" + nobody, `{"fields":{}}`, `SELECT 0`},
	} {
		w := call(c.method, c.path, c.body)
		var n int
		require.NoError(t, db.QueryRow(ctx, c.made).Scan(&n), c.name)
		t.Logf("%-45s %d made=%d %.90s", c.name, w.Code, n, strings.TrimSpace(w.Body.String()))
		assert.Equal(t, w.Code < 300, n > 0, "%s: answered %d and left %d", c.name, w.Code, n)
		if c.made == `SELECT 0` && !strings.HasPrefix(c.name, "column note where") {
			assert.Equal(t, http.StatusNotFound, w.Code, "%s: %s", c.name, w.Body)
		}
	}
}
