package tableau

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateDefaults(t *testing.T) {
	cfg, err := parseConfig(pluginsdk.RawConfig{"server_url": "https://tableau.example.com/", "token_name": "n", "token_secret": "s"})
	require.NoError(t, err)
	assert.Equal(t, "https://tableau.example.com", cfg.ServerURL)
	assert.True(t, cfg.DiscoverLineage)
	assert.True(t, cfg.ColumnLineage)
	assert.True(t, cfg.VerifySSL)
	assert.Equal(t, "3.24", cfg.APIVersion)
	assert.Equal(t, 100, cfg.PageSize)
}

// R-PLUGIN-3: a bool defaulting to true stays false when the config says so.
func TestValidateKeepsExplicitFalse(t *testing.T) {
	cfg, err := parseConfig(pluginsdk.RawConfig{"server_url": "https://tableau.example.com", "token_name": "n", "token_secret": "s",
		"discover_lineage": false, "column_lineage": false, "verify_ssl": false})
	require.NoError(t, err)
	assert.False(t, cfg.DiscoverLineage)
	assert.False(t, cfg.ColumnLineage)
	assert.False(t, cfg.VerifySSL)
}

func TestValidateRefuses(t *testing.T) {
	for name, raw := range map[string]pluginsdk.RawConfig{
		"no credentials":         {"server_url": "https://t.example.com"},
		"half a token":           {"server_url": "https://t.example.com", "token_name": "n"},
		"half a connected app":   {"server_url": "https://t.example.com", "client_id": "c", "secret_id": "s"},
		"both methods":           {"server_url": "https://t.example.com", "token_name": "n", "token_secret": "s", "client_id": "c", "secret_id": "i", "secret_value": "v", "username": "u"},
		"bad api version":        {"server_url": "https://t.example.com", "token_name": "n", "token_secret": "s", "api_version": "3.24/../x"},
		"not a url":              {"server_url": "tableau", "token_name": "n", "token_secret": "s"},
		"empty tools project":    {"server_url": "https://t.example.com", "token_name": "n", "token_secret": "s", "tools": map[string]any{"projects": []any{" "}}},
		"page size out of range": {"server_url": "https://t.example.com", "token_name": "n", "token_secret": "s", "page_size": 5000},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseConfig(raw)
			assert.Error(t, err)
		})
	}
}

func TestConnectedAppJWT(t *testing.T) {
	cfg := &Config{ClientID: "client-1", SecretID: "secret-1", SecretValue: "value-1", Username: "marmot@example.com"}
	now := time.Unix(1_800_000_000, 0)
	signed, err := connectedAppJWT(cfg, now)
	require.NoError(t, err)

	token, err := jwt.Parse(signed, func(tk *jwt.Token) (any, error) { return []byte("value-1"), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithTimeFunc(func() time.Time { return now }), jwt.WithAudience("tableau"))
	require.NoError(t, err)
	assert.Equal(t, "secret-1", token.Header["kid"])
	assert.Equal(t, "client-1", token.Header["iss"])
	claims := token.Claims.(jwt.MapClaims)
	assert.Equal(t, "client-1", claims["iss"])
	assert.Equal(t, "marmot@example.com", claims["sub"])
	assert.Equal(t, float64(now.Add(5*time.Minute).Unix()), claims["exp"])
	assert.NotEmpty(t, claims["jti"])
	assert.Contains(t, claims["scp"], "tableau:content:read")
}

func TestSignInWithConnectedAppSendsJWT(t *testing.T) {
	f := newFake(t)
	raw := pluginsdk.RawConfig{"server_url": f.server.URL, "client_id": "c", "secret_id": "i", "secret_value": "v", "username": "u"}
	_, err := (&Source{}).Discover(t.Context(), raw)
	require.NoError(t, err)
	creds := f.lastSignIn["credentials"].(map[string]any)
	assert.NotEmpty(t, creds["jwt"])
	assert.NotContains(t, creds, "personalAccessTokenSecret")
}

func discover(t *testing.T, f *fakeTableau, overrides pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	raw := f.config()
	for k, v := range overrides {
		raw[k] = v
	}
	result, err := (&Source{}).Discover(t.Context(), raw)
	require.NoError(t, err)
	return result
}

func byMRN(t *testing.T, r *pluginsdk.DiscoveryResult, mrn string) pluginsdk.Asset {
	t.Helper()
	for _, a := range r.Assets {
		if *a.MRN == mrn {
			return a
		}
	}
	t.Fatalf("no asset %s", mrn)
	return pluginsdk.Asset{}
}

func edge(r *pluginsdk.DiscoveryResult, source, target, typ string) *pluginsdk.LineageEdge {
	for i, e := range r.Lineage {
		if e.Source == source && e.Target == target && e.Type == typ {
			return &r.Lineage[i]
		}
	}
	return nil
}

const (
	ordersMRN   = "mrn://asset/data-source/tableau/sales.orders"
	workbookMRN = "mrn://asset/workbook/tableau/sales.reporting.sales-overview"
	sheetMRN    = "mrn://asset/chart/tableau/sales.reporting.sales-overview.revenue"
	hiddenMRN   = "mrn://asset/chart/tableau/sales.reporting.sales-overview.scratch"
	dashMRN     = "mrn://asset/dashboard/tableau/sales.reporting.sales-overview.overview"
	pgOrders    = "mrn://asset/table/postgresql@host=warehouse.example.com:5432/shop.public.orders"
	pgRegions   = "mrn://asset/table/postgresql@host=warehouse.example.com:5432/shop.public.regions"
)

func TestDiscover(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, nil)

	// The proxy embedded data source is not an asset of its own.
	require.Len(t, r.Assets, 5)
	assert.Equal(t, 1, f.signIns)
	assert.Equal(t, 1, f.signOuts)

	ds := byMRN(t, r, ordersMRN)
	assert.Equal(t, "Data Source", ds.Type)
	assert.Equal(t, "Shop orders", *ds.Description)
	assert.Equal(t, []string{"finance"}, ds.Tags)
	assert.Equal(t, map[string]any{
		"kind": "published", "luid": dsID, "project": "Sales", "project_path": "Sales", "has_extracts": true, "certified": true,
		"owner": "alice", "owner_name": "Alice Smith", "url": f.server.URL + "/#/site/e2e/datasources/101",
		"created_at": "2026-11-02T09:00:00Z", "updated_at": "2026-12-01T09:00:00Z", "tableau_tags": []string{"finance"},
		"extract_refresh_schedules": []string{"FullRefresh Daily"}, "upstream_tables": []string{"[public].[orders]", "[public].[regions]"},
		"connection_types": []string{"postgres"},
	}, ds.Metadata)
	require.NotNil(t, ds.Query)
	assert.Equal(t, "SELECT region FROM regions", *ds.Query)

	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(ds.Schema["columns"]), &cols))
	assert.Equal(t, []map[string]any{
		{"column_name": "Order ID", "data_type": "integer", "is_nullable": true, "role": "dimension"},
		{"column_name": "Region", "data_type": "string", "is_nullable": true, "role": "dimension"},
		{"column_name": "Revenue", "data_type": "real", "is_nullable": true, "role": "measure", "expression": "SUM([Amount])"},
	}, cols)

	wb := byMRN(t, r, workbookMRN)
	assert.Equal(t, "Sales/Reporting", wb.Metadata["project_path"])
	assert.Equal(t, 2, wb.Metadata["sheet_count"])
	assert.Nil(t, wb.Description)

	hidden := byMRN(t, r, hiddenMRN)
	assert.NotContains(t, hidden.Metadata, "url")
	assert.Empty(t, hidden.ExternalLinks)

	e := edge(r, pgOrders, ordersMRN, "FEEDS")
	require.NotNil(t, e)
	assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"order_id"}, ToColumn: "Order ID"}}, e.ColumnLineage)
	e = edge(r, pgRegions, ordersMRN, "FEEDS")
	require.NotNil(t, e, "a table read through custom SQL feeds the data source")
	assert.Empty(t, e.ColumnLineage)

	assert.NotNil(t, edge(r, ordersMRN, workbookMRN, "FEEDS"))
	assert.NotNil(t, edge(r, ordersMRN, sheetMRN, "FEEDS"), "the proxy resolves to the published data source")
	assert.NotNil(t, edge(r, workbookMRN, sheetMRN, "CONTAINS"))
	assert.NotNil(t, edge(r, workbookMRN, dashMRN, "CONTAINS"))
	assert.NotNil(t, edge(r, dashMRN, sheetMRN, "CONTAINS"))
	assert.Len(t, r.Lineage, 8)

	require.Len(t, r.ZoneBindings, 1)
	assert.Equal(t, "Tableau", r.ZoneBindings[0].Provider)
}

func TestDiscoverIsDeterministic(t *testing.T) {
	f := newFake(t)
	first, second := discover(t, f, nil), discover(t, f, nil)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		b, _ := json.Marshal(r)
		return string(b)
	}
	assert.Equal(t, strip(first), strip(second))
}

func TestDiscoverWithoutLineage(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, pluginsdk.RawConfig{"discover_lineage": false})
	assert.Empty(t, r.Lineage)
	assert.Len(t, r.Assets, 5)
}

func TestDiscoverWithoutColumnLineage(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, pluginsdk.RawConfig{"column_lineage": false})
	e := edge(r, pgOrders, ordersMRN, "FEEDS")
	require.NotNil(t, e)
	assert.Empty(t, e.ColumnLineage)
}

// R-PLUGIN-8: a Metadata API answer with errors, partial data included, fails the run.
func TestDiscoverFailsOnGraphQLErrors(t *testing.T) {
	f := newFake(t)
	f.graphQLErrors = []map[string]any{{"message": "Showing partial results. The request exceeded the 20000 node limit.", "extensions": map[string]any{"code": "NODE_LIMIT_EXCEEDED"}}}
	_, err := (&Source{}).Discover(t.Context(), f.config())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "NODE_LIMIT_EXCEEDED")
	assert.Equal(t, 1, f.signOuts, "the session is closed even when the run fails")
}

func TestDiscoverFailsWhenAReadFails(t *testing.T) {
	f := newFake(t)
	f.failGraphQL = true
	_, err := (&Source{}).Discover(t.Context(), f.config())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
}

func TestDuplicateNamesGetDistinctMRNs(t *testing.T) {
	f := newFake(t)
	second := publishedOrders()
	second["id"] = "md-orders-2"
	second["luid"] = "d5000009-0000-4000-8000-000000000009"
	f.published = append(f.published, second)
	r := discover(t, f, nil)
	seen := map[string]bool{}
	for _, a := range r.Assets {
		assert.False(t, seen[*a.MRN], "duplicate MRN %s", *a.MRN)
		seen[*a.MRN] = true
	}
	assert.True(t, seen[ordersMRN])
	found := false
	for m := range seen {
		found = found || strings.Contains(m, "md-orders-2")
	}
	assert.True(t, found)
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	require.Len(t, m.SignIn, 2)
	for _, s := range m.AssetSchemas {
		assert.NotEmpty(t, s.Fields, s.DisplayName)
	}
	sensitive := map[string]bool{}
	for _, f := range m.ConfigSpec {
		sensitive[f.Name] = f.Sensitive
	}
	assert.True(t, sensitive["token_secret"])
	assert.True(t, sensitive["secret_value"])
}
