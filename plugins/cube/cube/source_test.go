package cube

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{"zone": "prod", "tags": []any{"semantic"}}))
	require.NoError(t, err)

	assets := byMRN(res)
	require.Len(t, assets, 4)
	orders := assets["mrn://asset/cube/cube@prod/orders"]
	require.NotNil(t, orders.MRN)
	assert.Equal(t, "Cube", orders.Type)
	assert.Equal(t, []string{"Cube"}, orders.Providers)
	assert.Equal(t, "Orders placed in the shop, one row per order.", *orders.Description)
	assert.Equal(t, []string{"semantic"}, []string(orders.Tags))
	assert.Equal(t, map[string]any{
		"cube_name":        "orders",
		"title":            "Orders",
		"public":           true,
		"file_name":        "cubes/orders.yml",
		"joins":            []string{"customers"},
		"segments":         []string{"completed"},
		"pre_aggregations": []string{"daily_by_status (rollup)"},
		"meta":             map[string]any{"owner": "sales-analytics"},
		"sql_table":        "shop.orders",
		"data_source":      "default",
	}, orders.Metadata)

	var cols []memberColumn
	require.NoError(t, json.Unmarshal([]byte(orders.Schema["columns"]), &cols))
	require.Len(t, cols, 5)
	assert.Equal(t, memberColumn{Name: "id", DataType: "number", PrimaryKey: true, MemberKind: "dimension", Title: "ID", Hidden: true}, cols[0])
	assert.Equal(t, memberColumn{Name: "total_amount", DataType: "number", Description: "Sum of order amounts.", MemberKind: "measure", Aggregation: "sum", Title: "Total amount"}, cols[4])

	customers := assets["mrn://asset/cube/cube@prod/customers"]
	assert.Equal(t, []string{"location: country > city"}, customers.Metadata["hierarchies"])
	lineItems := assets["mrn://asset/cube/cube@prod/line_items"]
	assert.Equal(t, false, lineItems.Metadata["public"])

	sales := assets["mrn://asset/view/cube@prod/sales"]
	assert.Equal(t, "View", sales.Type)
	assert.Equal(t, map[string]any{"view_name": "sales", "title": "Sales", "public": true, "file_name": "views/sales.yml", "cubes": []string{"customers", "orders"}}, sales.Metadata)
	require.NoError(t, json.Unmarshal([]byte(sales.Schema["columns"]), &cols))
	assert.Equal(t, "customers.country", cols[2].AliasOf)

	assert.ElementsMatch(t, []string{
		"mrn://asset/table/postgresql@host=pg.internal:5432/shop.shop.customers -FEEDS-> mrn://asset/cube/cube@prod/customers",
		"mrn://asset/table/postgresql@host=pg.internal:5432/shop.shop.line_items -FEEDS-> mrn://asset/cube/cube@prod/line_items",
		"mrn://asset/table/postgresql@host=pg.internal:5432/shop.shop.orders -FEEDS-> mrn://asset/cube/cube@prod/orders",
		"mrn://asset/cube/cube@prod/customers -DEPENDS_ON-> mrn://asset/cube/cube@prod/orders",
		"mrn://asset/cube/cube@prod/orders -DEPENDS_ON-> mrn://asset/cube/cube@prod/line_items",
		"mrn://asset/cube/cube@prod/customers -FEEDS-> mrn://asset/view/cube@prod/sales",
		"mrn://asset/cube/cube@prod/orders -FEEDS-> mrn://asset/view/cube@prod/sales",
	}, edges(res))

	// The token is signed with the secret and short-lived.
	require.NotEmpty(t, f.claims)
	exp, iat := f.claims[0]["exp"].(float64), f.claims[0]["iat"].(float64)
	assert.InDelta(t, tokenLifetime.Seconds(), exp-iat, 1)
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake(t)
	a, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	b, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	assert.JSONEq(t, string(ja), string(jb))
}

func TestDiscoverWarehouseZoneAndNoType(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{"warehouse_zone": "wh"}))
	require.NoError(t, err)
	assert.Contains(t, edges(res), "mrn://asset/table/postgresql@wh/shop.shop.orders -FEEDS-> mrn://asset/cube/cube/orders")

	// Without a warehouse type, tables are still recorded but no table edge is sent.
	cfg := f.config(nil)
	delete(cfg, "db_type")
	res, err = f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Len(t, res.Lineage, 4)
	assert.Equal(t, "shop.orders", byMRN(res)["mrn://asset/cube/cube/orders"].Metadata["sql_table"])
}

func TestDiscoverWithoutLineageOrMembers(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(map[string]any{"discover_lineage": false, "include_members": false}))
	require.NoError(t, err)
	assert.Empty(t, res.Lineage)
	for _, a := range res.Assets {
		assert.Empty(t, a.Schema, *a.MRN)
		assert.NotContains(t, a.Metadata, "sql_table")
	}
	for _, r := range f.requestLog() {
		assert.NotEqual(t, "POST /sql", r)
	}
}

func TestDiscoverFailsOnAReadError(t *testing.T) {
	f := newFake(t)
	f.sqlFail["orders.id"] = http.StatusInternalServerError
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cube orders")
	assert.NotContains(t, err.Error(), "stack", "only the first line of Cube's error is kept")

	// A cube that is not public may be refused; it then gets no table, and the run goes on.
	f = newFake(t)
	f.sqlFail["line_items.id"] = http.StatusForbidden
	res, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.NotContains(t, byMRN(res)["mrn://asset/cube/cube/line_items"].Metadata, "sql_table")
	assert.Len(t, res.Lineage, 6)

	// The same refusal for a public cube fails the run.
	f = newFake(t)
	f.sqlFail["customers.id"] = http.StatusForbidden
	_, err = f.source().Discover(context.Background(), f.config(nil))
	require.Error(t, err)
}

func TestDiscoverBadSecret(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"api_secret": "wrong"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestDiscoverWithToken(t *testing.T) {
	f := newFake(t)
	token, err := signToken(testSecret, map[string]string{"tenant": "acme"}, time.Now())
	require.NoError(t, err)
	cfg := f.config(nil)
	delete(cfg, "api_secret")
	cfg["api_token"] = token
	_, err = f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, "acme", f.claims[0]["tenant"])
}

func TestSecurityContextClaims(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"security_context": map[string]any{"tenant": "acme", "exp": "never"}}))
	require.NoError(t, err)
	assert.Equal(t, "acme", f.claims[0]["tenant"])
	_, isNumber := f.claims[0]["exp"].(float64)
	assert.True(t, isNumber, "a claim never replaces the token's expiry")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	for name, cfg := range map[string]pluginsdk.RawConfig{
		"no credentials": {"base_url": "https://cube.example.com"},
		"no url":         {"api_secret": "s"},
		"ftp":            {"base_url": "ftp://cube.example.com", "api_secret": "s"},
		"credentials":    {"base_url": "https://u:p@cube.example.com", "api_secret": "s"},
		"query":          {"base_url": "https://cube.example.com/?x=1", "api_secret": "s"},
		"unknown type":   {"base_url": "https://cube.example.com", "api_secret": "s", "db_type": "oracle"},
	} {
		_, err := s.Validate(cfg)
		assert.Error(t, err, name)
	}
	_, err := s.Validate(pluginsdk.RawConfig{"base_url": "http://localhost:4000", "api_token": "t"})
	assert.NoError(t, err)
}

func TestParseBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://Example.cubecloud.dev":                "https://example.cubecloud.dev/cubejs-api/v1",
		"https://example.cubecloud.dev/":               "https://example.cubecloud.dev/cubejs-api/v1",
		"http://localhost:4000/cubejs-api":             "http://localhost:4000/cubejs-api/v1",
		"http://localhost:4000/cubejs-api/v1/":         "http://localhost:4000/cubejs-api/v1",
		"https://cube.example.com/custom/api/v1":       "https://cube.example.com/custom/api/v1",
		"https://example.cubecloud.dev/dev-mode/x/api": "https://example.cubecloud.dev/dev-mode/x/api/cubejs-api/v1",
	} {
		got, err := parseBaseURL(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
}

func TestDefaults(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{"base_url": "http://localhost:4000", "api_secret": "s"})
	require.NoError(t, err)
	assert.True(t, c.IncludeMembers)
	assert.True(t, c.DiscoverLineage)
	assert.False(t, c.AllowPreAggregationBuilds)
}

func TestViewCubes(t *testing.T) {
	v := metaCube{Measures: []metaMember{{AliasMember: "orders.count"}}, Dimensions: []metaMember{{AliasMember: "orders.customers.country"}, {AliasMember: "products.name"}, {}}}
	assert.Equal(t, []string{"customers", "orders", "products"}, viewCubes(v))
}

func TestFetchSampleData(t *testing.T) {
	f := newFake(t)
	f.load = []string{
		`{"error":"Continue wait"}`,
		`{"query":{},"data":[{"orders.status":"completed","orders.created_at":"2026-01-05T10:00:00.000","orders.count":"2","orders.total_amount":"200.50"}],"dataSource":"default","dbType":"postgres"}`,
	}
	continueWaitPause = 0
	name := "orders"
	cols, rows, err := f.source().FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Name: &name, Metadata: map[string]any{"cube_name": "orders"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"status", "created_at", "count", "total_amount"}, cols)
	assert.Equal(t, [][]any{{"completed", "2026-01-05T10:00:00.000", "2", "200.50"}}, rows)

	var sent struct {
		Query semanticQuery `json:"query"`
	}
	f.mu.Lock()
	require.NoError(t, json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &sent))
	f.mu.Unlock()
	// Only public members, at most ten rows.
	assert.Equal(t, semanticQuery{Dimensions: []string{"orders.status", "orders.created_at"}, Measures: []string{"orders.count", "orders.total_amount"}, Limit: 10}, sent.Query)

	missing := "nope"
	_, _, err = f.source().FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Name: &missing})
	assert.Error(t, err)
}
