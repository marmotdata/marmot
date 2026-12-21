package gravitino

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pgCatalog() map[string]any {
	return catalogOf("pg", "relational", "jdbc-postgresql", map[string]string{
		"jdbc-url":      "jdbc:postgresql://postgres:5432/shop",
		"jdbc-database": "shop",
		"jdbc-user":     "reader",
		"jdbc-password": "******",
		"in-use":        "true",
	})
}

const ordersMRN = "mrn://asset/table/postgresql@z/shop.sales.orders"

func zoned() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"catalog_zones": map[string]any{"pg": "z"}}
}

func TestDiscover_TagsPoliciesAndOwners(t *testing.T) {
	f := newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales", simpleTable("orders"))
	f.on("/metalakes/lake/objects/table/pg.sales.orders/tags", map[string]any{"code": 0, "tags": []any{
		map[string]any{"name": "pii", "assignmentValues": []string{}, "inherited": false},
		map[string]any{"name": "tier", "assignmentValues": []string{"gold", "silver"}, "inherited": false},
		map[string]any{"name": "domain", "assignmentValues": []string{"sales"}, "inherited": true},
	}})
	f.on("/metalakes/lake/objects/table/pg.sales.orders/policies", map[string]any{"code": 0, "policies": []any{
		map[string]any{"name": "retain_7y", "policyType": "custom", "enabled": true, "inherited": false},
		map[string]any{"name": "draft", "policyType": "custom", "enabled": false, "inherited": false},
		map[string]any{"name": "from_catalog", "policyType": "custom", "enabled": true, "inherited": true},
	}})
	f.on("/metalakes/lake/owners/table/pg.sales.orders", map[string]any{"code": 0, "owner": map[string]any{"name": "ana", "type": "user"}})
	f.on("/metalakes/lake/owners/catalog/pg", map[string]any{"code": 0, "owner": map[string]any{"name": "finance", "type": "group"}})

	result := discover(t, f, zoned())

	orders := findAsset(result, ordersMRN)
	require.NotNil(t, orders, "%v", mrns(result))
	// Inherited tags and policies stay on the catalog or schema they were assigned to.
	assert.Equal(t, []string{"pii", "tier:gold", "tier:silver"}, orders.Tags)
	assert.Equal(t, []string{"retain_7y"}, orders.Metadata["policies"])
	assert.Equal(t, []string{"ana"}, orders.Metadata["owners"])
	assert.Equal(t, []string{"finance"}, findAsset(result, "mrn://asset/catalog/gravitino/lake.pg").Metadata["owners"])
	assert.Equal(t, []string{"PostgreSQL"}, orders.Providers)
	assert.Equal(t, "Table", orders.Type)
	assert.Equal(t, map[string]any{"metalake": "lake", "catalog": "pg", "catalog_provider": "jdbc-postgresql", "full_name": "pg.sales.orders"}, orders.Metadata["gravitino"])
}

// With authorization off Gravitino answers every owner request with code 1006. That is the server's answer, not a failed read, so the run carries on without owners and stops asking.
func TestDiscover_OwnersUnsupportedIsNotAFailure(t *testing.T) {
	f := newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales", simpleTable("orders"), simpleTable("refunds"))
	msg := "You should set 'gravitino.authorization.enable' to true in the server side `gravitino.conf` to enable the authorization of the system, otherwise these interfaces can't work."
	for _, p := range []string{"/metalakes/lake/owners/metalake/lake", "/metalakes/lake/owners/catalog/pg", "/metalakes/lake/owners/schema/pg.sales", "/metalakes/lake/owners/table/pg.sales.orders", "/metalakes/lake/owners/table/pg.sales.refunds"} {
		f.fail(p, http.StatusMethodNotAllowed, codeUnsupported, "UnsupportedOperationException", msg)
	}

	result := discover(t, f, zoned())

	for _, a := range result.Assets {
		assert.NotContains(t, a.Metadata, "owners", *a.MRN)
	}
	asked := 0
	for _, r := range f.requests {
		if strings.Contains(r.URL.Path, "/owners/") {
			asked++
		}
	}
	assert.Equal(t, 1, asked, "the run stops asking for owners after the first unsupported answer")
}

// A failed read of any object fails the run (R-PLUGIN-8), with Gravitino's message and without the stack trace it sends.
func TestDiscover_FailedReadFailsTheRun(t *testing.T) {
	cases := map[string]string{
		"table":  "/metalakes/lake/catalogs/pg/schemas/sales/tables/orders",
		"tags":   "/metalakes/lake/objects/table/pg.sales.orders/tags",
		"owner":  "/metalakes/lake/owners/table/pg.sales.orders",
		"policy": "/metalakes/lake/objects/table/pg.sales.orders/policies",
		"schema": "/metalakes/lake/catalogs/pg/schemas/sales",
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales", simpleTable("orders"))
			f.fail(path, http.StatusInternalServerError, 1002, "RuntimeException", "Failed to connect to postgres")

			_, err := discoverErr(t, f, zoned())

			require.Error(t, err)
			assert.Contains(t, err.Error(), "Failed to connect to postgres")
			assert.NotContains(t, err.Error(), "java.lang")
		})
	}
}

// Views are read where the catalog has them, and a catalog that answers it has none is not a failure.
func TestDiscover_Views(t *testing.T) {
	f := newFake().
		withCatalog("lake", catalogOf("hms", "relational", "hive", nil), "shop").
		withTables("lake", "hms", "shop", simpleTable("orders"))
	f.on("/metalakes/lake/catalogs/hms/schemas/shop/views", idents([]string{"lake", "hms", "shop"}, "customer_orders"))
	f.on("/metalakes/lake/catalogs/hms/schemas/shop/views/customer_orders", map[string]any{"code": 0, "view": map[string]any{
		"name": "customer_orders", "comment": "Orders per customer",
		"columns": []any{map[string]any{"name": "customer_id", "type": "integer", "nullable": true}},
	}})
	f.withObject("lake", objView, "hms.shop.customer_orders")

	result := discover(t, f, pluginsdk.RawConfig{"catalog_zones": map[string]any{"hms": "z"}})

	// test/e2e/plugins/hive/expected.json
	v := findAsset(result, "mrn://asset/view/hive@z/shop.customer_orders")
	require.NotNil(t, v, "%v", mrns(result))
	assert.Equal(t, "View", v.Type)
	assert.True(t, hasEdge(result, "mrn://asset/database/hive@z/shop", *v.MRN, "CONTAINS"))

	none := discover(t, f, pluginsdk.RawConfig{"catalog_zones": map[string]any{"hms": "z"}, "include_views": false})
	assert.Nil(t, findAsset(none, "mrn://asset/view/hive@z/shop.customer_orders"))
}

func TestDiscover_ColumnsAndPrimaryKey(t *testing.T) {
	f := newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales", map[string]any{
		"name": "orders", "comment": "One row per order",
		"columns": []any{
			map[string]any{"name": "id", "type": "integer", "nullable": false},
			map[string]any{"name": "amount", "type": "decimal(10,2)", "nullable": false, "comment": " Order total "},
			map[string]any{"name": "lines", "type": map[string]any{"type": "list", "elementType": map[string]any{"type": "struct", "fields": []any{
				map[string]any{"name": "sku", "type": "string"},
				map[string]any{"name": "attrs", "type": map[string]any{"type": "map", "keyType": "string", "valueType": "string"}},
			}}}},
			map[string]any{"name": "geo", "type": map[string]any{"type": "unparsed", "unparsedType": "geometry"}},
		},
		"indexes": []any{map[string]any{"indexType": "PRIMARY_KEY", "name": "orders_pkey", "fieldNames": [][]string{{"id"}}}},
	})

	result := discover(t, f, zoned())

	orders := findAsset(result, ordersMRN)
	require.NotNil(t, orders)
	assert.Equal(t, "One row per order", *orders.Description)
	var cols []pluginsdk.Column
	require.NoError(t, json.Unmarshal([]byte(orders.Schema["columns"]), &cols))
	assert.Equal(t, []pluginsdk.Column{
		{Name: "id", DataType: "integer", Nullable: false, PrimaryKey: true},
		{Name: "amount", DataType: "decimal(10,2)", Nullable: false, Description: "Order total"},
		{Name: "lines", DataType: "list<struct<sku: string, attrs: map<string, string>>>", Nullable: true},
		{Name: "geo", DataType: "geometry", Nullable: true},
	}, cols)

	without := discover(t, f, pluginsdk.RawConfig{"catalog_zones": map[string]any{"pg": "z"}, "include_columns": false})
	assert.NotContains(t, findAsset(without, ordersMRN).Schema, "columns")
}

// Properties whose name or value suggests a credential never reach Marmot, and engine statistics that drift between runs are left out.
func TestSafeProperties(t *testing.T) {
	in := map[string]string{
		"jdbc-url":              "jdbc:postgresql://postgres:5432/shop",
		"jdbc-user":             "reader",
		"jdbc-password":         "******",
		"s3-secret-access-key":  "abc",
		"s3-access-key-id":      "AKIA",
		"oauth2.token":          "t",
		"gcs-credential-file":   "/keys/sa.json",
		"kafka.sasl.jaas":       "org.apache.kafka.common.security.plain.PlainLoginModule required username=a password=b;",
		"uri":                   "https://user:hunter2@rest.internal/catalog",
		"warehouse":             "s3://lake/warehouse?token=abc",
		"numRows":               "12",
		"transient_lastDdlTime": "1700000000",
		"in-use":                "true",
		"format":                "parquet",
	}
	assert.Equal(t, map[string]string{
		"jdbc-url":  "jdbc:postgresql://postgres:5432/shop",
		"jdbc-user": "reader",
		"format":    "parquet",
	}, safeProperties(in))
}

func TestDiscover_ScopeAndMetalakeAssets(t *testing.T) {
	f := newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales", simpleTable("orders"))
	f.on("/metalakes/lake", map[string]any{"code": 0, "metalake": map[string]any{"name": "lake", "comment": "Shop lake", "properties": map[string]string{"team": "data", "in-use": "true"}}})

	result := discover(t, f, pluginsdk.RawConfig{"metalakes": []any{"lake"}, "exclude_catalogs": []any{"pg"}, "zone": "gz"})

	lake := findAsset(result, "mrn://asset/metalake/gravitino@gz/lake")
	require.NotNil(t, lake, "%v", mrns(result))
	assert.Equal(t, "Shop lake", *lake.Description)
	assert.Equal(t, map[string]any{"metalake": "lake", "properties": map[string]string{"team": "data"}}, lake.Metadata["gravitino"])
	assert.Len(t, result.Assets, 1, "an excluded catalog is not read")
}

func TestClient_SimpleAuthSendsTheUserName(t *testing.T) {
	f := newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales")
	discover(t, f, pluginsdk.RawConfig{"username": "marmot"})
	require.NotEmpty(t, f.requests)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("marmot:dummy"))
	for _, r := range f.requests {
		assert.Equal(t, want, r.Header.Get("Authorization"))
		assert.Equal(t, acceptHeader, r.Header.Get("Accept"))
	}
}

func TestClient_OAuth2ClientCredentials(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		user, pass, _ := r.BasicAuth()
		if r.Form.Get("grant_type") != "client_credentials" || user != "marmot" || pass != "s3cret" || r.Form.Get("scope") != "gravitino" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok-1","token_type":"bearer","expires_in":3600}`))
	}))
	t.Cleanup(tokenSrv.Close)

	f := newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales")
	discover(t, f, pluginsdk.RawConfig{"auth_type": "oauth2", "token_url": tokenSrv.URL, "client_id": "marmot", "client_secret": "s3cret", "scope": "gravitino"})
	require.NotEmpty(t, f.requests)
	for _, r := range f.requests {
		assert.Equal(t, "Bearer tok-1", r.Header.Get("Authorization"))
	}
}

func TestValidate(t *testing.T) {
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": "http://g:8090", "auth_type": "oauth2"})
	assert.ErrorContains(t, err, "token_url, client_id and client_secret")

	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"host": "http://g:8090", "auth_type": "kerberos"})
	assert.Error(t, err)

	s := &Source{}
	_, err = s.Validate(pluginsdk.RawConfig{"host": "http://g:8090/"})
	require.NoError(t, err)
	assert.Equal(t, "http://g:8090", s.config.Host)
	assert.Equal(t, authSimple, s.config.AuthType)
	assert.True(t, s.config.IncludeColumns && s.config.IncludeViews && s.config.IncludeTags && s.config.IncludeOwners && s.config.IncludePolicies)
	assert.Equal(t, 60, s.config.TimeoutSeconds)

	_, err = s.Validate(pluginsdk.RawConfig{"host": "http://g:8090", "include_tags": false})
	require.NoError(t, err)
	assert.False(t, s.config.IncludeTags)
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "gravitino", m.ID)
	assert.True(t, m.Federates)
	assert.NotEmpty(t, m.MarmotVersion)
}
