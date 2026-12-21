package datacontract

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discover(t *testing.T, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	return (&Source{}).Discover(context.Background(), raw)
}

func byMRN(assets []pluginsdk.Asset) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range assets {
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(edges []pluginsdk.LineageEdge) map[string]bool {
	out := map[string]bool{}
	for _, e := range edges {
		out[e.Source+" "+e.Type+" "+e.Target] = true
	}
	return out
}

func roundTrip(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	var out any
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

func TestContracts(t *testing.T) {
	res, err := discover(t, pluginsdk.RawConfig{
		"path":         "testdata/contracts",
		"server_zones": map[string]any{"production": "prod-eu"},
		"link_base":    "https://git.example.com/contracts/blob/main/",
	})
	require.NoError(t, err)
	assets := byMRN(res.Assets)

	const (
		ordersContract = "mrn://asset/datacontract/odcs/orders"
		ordersProd     = "mrn://asset/table/postgresql@prod-eu/shop.sales.orders"
		ordersDev      = "mrn://asset/table/postgresql@host=localhost:5433/shop.sales.orders"
		totalsProd     = "mrn://asset/view/postgresql@prod-eu/shop.sales.order_totals"
		totalsDev      = "mrn://asset/view/postgresql@host=localhost:5433/shop.sales.order_totals"
		payments       = "mrn://asset/datacontract/odcs/payments"
		paymentsTable  = "mrn://asset/table/snowflake@host=acme-eu.snowflakecomputing.com:443/finance.payments.payments_v1"
		clickstream    = "mrn://asset/datacontract/odcs/clickstream"
		clicksTopic    = "mrn://asset/topic/kafka@host=broker1:9092/clicks"
		lakeBucket     = "mrn://asset/bucket/s3/acme-lake"
		product        = "mrn://asset/dataproduct/odps/customer-360"
	)
	wantMRNs := []string{ordersContract, ordersProd, ordersDev, totalsProd, totalsDev, payments, paymentsTable, clickstream, clicksTopic, product}
	assert.ElementsMatch(t, wantMRNs, keys(assets), "the S3 bucket is linked to, not written, and the Vertica dataset has no Marmot plugin")

	c := assets[ordersContract]
	assert.Equal(t, "Orders", *c.Name)
	assert.Equal(t, "DataContract", c.Type)
	assert.Equal(t, []string{"ODCS"}, c.Providers)
	assert.Equal(t, "Orders placed in the web shop.", *c.Description)
	assert.Equal(t, []string{"gold", "sales"}, c.Tags)
	assert.Equal(t, map[string]any{
		"contract_id":  "orders",
		"version":      "2.1.0",
		"status":       "active",
		"api_version":  "v3.1.0",
		"domain":       "sales",
		"tenant":       "Acme",
		"team":         "Orders team",
		"owners":       []any{"Orders team"},
		"team_members": []any{"Ada Lovelace (owner)"},
		"sla":          map[string]any{"latency": "4 h", "retention": "3 y"},
		"quality_rules": []any{
			"orders: rowCount (completeness, error)",
			"orders.customer_email: nullValues (completeness)",
		},
		"servers":     []any{"production (prod, postgres)", "development (dev, postgres)"},
		"datasets":    []any{"shop.sales.orders on production", "shop.sales.orders on development", "shop.sales.order_totals on production", "shop.sales.order_totals on development"},
		"support":     []any{"#orders: https://chat.example.com/orders"},
		"usage":       "Revenue reporting.",
		"limitations": "Excludes test orders.",
		"file":        "orders.odcs.yaml",
	}, roundTrip(t, c.Metadata))
	assert.Equal(t, []pluginsdk.AssetExternalLink{
		{Name: "Source file", URL: "https://git.example.com/contracts/blob/main/orders.odcs.yaml"},
		{Name: "canonicalUrl", URL: "https://example.com/contracts/orders"},
	}, c.ExternalLinks)

	o := assets[ordersProd]
	assert.Equal(t, "orders", *o.Name)
	assert.Equal(t, "Table", o.Type)
	assert.Equal(t, []string{"PostgreSQL"}, o.Providers)
	assert.Equal(t, "One row per order.", *o.Description)
	assert.Equal(t, []string{"gold", "orders", "sales"}, o.Tags)
	assert.Equal(t, map[string]any{
		"owners":                []any{"Orders team"},
		"domain":                "sales",
		"data_contract":         "orders",
		"data_contract_version": "2.1.0",
		"data_contract_status":  "active",
		"data_contract_sla":     map[string]any{"latency": "4 h", "retention": "3 y"},
		"data_contract_quality": []any{"orders: rowCount (completeness, error)", "orders.customer_email: nullValues (completeness)"},
		"business_name":         "Customer orders",
		"data_granularity":      "One order",
		"data_contract_file":    "orders.odcs.yaml",
	}, roundTrip(t, o.Metadata))
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(o.Schema["columns"]), &cols))
	assert.Equal(t, []map[string]any{
		{"column_name": "id", "data_type": "integer", "is_nullable": false, "is_primary_key": true, "description": "Order id.", "logical_type": "integer"},
		{"column_name": "customer_email", "data_type": "text", "is_nullable": false, "description": "Who placed the order.", "logical_type": "string", "classification": "restricted", "critical_data_element": true},
	}, cols)
	assert.Equal(t, []pluginsdk.AssetExternalLink{{Name: "Data contract", URL: "https://git.example.com/contracts/blob/main/orders.odcs.yaml"}}, o.ExternalLinks)

	v := assets[totalsProd]
	assert.Equal(t, "View", v.Type)
	assert.Equal(t, "Total per customer.", *v.Description)
	assert.Empty(t, v.Schema)

	p := assets[payments]
	assert.Equal(t, "payments", *p.Name, "a contract with no name is named by its id")
	assert.Nil(t, p.Description)
	pm := roundTrip(t, p.Metadata).(map[string]any)
	assert.Equal(t, []any{"grace@example.com"}, pm["owners"], "with no team name the members whose role says owner own the data")
	assert.Equal(t, []any{"grace@example.com (Data owner)", "alan@example.com (steward)"}, pm["team_members"])
	assert.Equal(t, []any{`PAYMENTS_V1 on archive: Marmot has no plugin for "vertica" servers`}, pm["uncataloged_datasets"])
	assert.Equal(t, []any{"finance.payments.payments_v1 on warehouse"}, pm["datasets"])
	assert.Equal(t, "PAYMENTS_V1", *assets[paymentsTable].Name)

	cs := roundTrip(t, assets[clickstream].Metadata).(map[string]any)
	assert.Equal(t, []any{"clicks on events", "acme-lake on lake"}, cs["datasets"])
	assert.Equal(t, "Topic", assets[clicksTopic].Type)

	pr := assets[product]
	assert.Equal(t, "Customer 360", *pr.Name)
	assert.Equal(t, "DataProduct", pr.Type)
	assert.Equal(t, []string{"ODPS"}, pr.Providers)
	assert.Equal(t, "One view of each customer.", *pr.Description)
	assert.Equal(t, map[string]any{
		"product_id":   "customer-360",
		"version":      "1.0.0",
		"status":       "active",
		"api_version":  "v1.1.0",
		"domain":       "sales",
		"product_type": "consumerAligned",
		"team":         "Customer team",
		"owners":       []any{"Customer team"},
		"input_ports":  []any{"orders 2.1.0 (contract orders)"},
		"output_ports": []any{"customers 1.0.0 (contract customers)"},
		"file":         "customer.odps.yaml",
	}, roundTrip(t, pr.Metadata))

	assert.Equal(t, map[string]bool{
		ordersContract + " DEPENDS_ON " + ordersProd:                       true,
		ordersContract + " DEPENDS_ON " + ordersDev:                        true,
		ordersContract + " DEPENDS_ON " + totalsProd:                       true,
		ordersContract + " DEPENDS_ON " + totalsDev:                        true,
		payments + " DEPENDS_ON " + paymentsTable:                          true,
		clickstream + " DEPENDS_ON " + clicksTopic:                         true,
		clickstream + " DEPENDS_ON " + lakeBucket:                          true,
		ordersContract + " FEEDS " + product:                               true,
		product + " PRODUCES " + "mrn://asset/datacontract/odcs/customers": true,
	}, edgeSet(res.Lineage))
}

func keys(m map[string]pluginsdk.Asset) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestEnvironmentsAndAttach(t *testing.T) {
	res, err := discover(t, pluginsdk.RawConfig{"path": "testdata/contracts/orders.odcs.yaml", "environments": []any{"PROD"}})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"mrn://asset/datacontract/odcs/orders",
		"mrn://asset/table/postgresql@host=db.internal:5432/shop.sales.orders",
		"mrn://asset/view/postgresql@host=db.internal:5432/shop.sales.order_totals",
	}, keys(byMRN(res.Assets)))
	// Datasets only add to the asset their own plugin catalogs, so Marmot never creates one from the contract; the contract itself is a real asset.
	for m, a := range byMRN(res.Assets) {
		assert.Equal(t, m != "mrn://asset/datacontract/odcs/orders", a.AttachOnly, m)
	}

	res, err = discover(t, pluginsdk.RawConfig{"path": "testdata/contracts/orders.odcs.yaml", "attach_to_datasets": false})
	require.NoError(t, err)
	require.Len(t, res.Assets, 1, "with attach_to_datasets off only the contract is written")
	assert.Len(t, res.Lineage, 4, "the contract still links to its datasets")
}

func TestUpstreamExamples(t *testing.T) {
	// The examples the Bitol project publishes with each schema release, unchanged.
	res, err := discover(t, pluginsdk.RawConfig{"path": "testdata/upstream"})
	require.NoError(t, err)
	assets := byMRN(res.Assets)
	assert.Contains(t, assets, "mrn://asset/datacontract/odcs/53581432-6c55-4ba2-a65f-72344a91553a")
	assert.Contains(t, assets, "mrn://asset/table/postgresql@host=localhost:5432/pypl-edw.pp_access_views.tbl_1")
	assert.Contains(t, assets, "mrn://asset/dataproduct/odps/fbe8d147-28db-4f1d-bedf-a3fe9f458427")
}

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
}

func TestInvalidFiles(t *testing.T) {
	_, err := discover(t, pluginsdk.RawConfig{"path": "testdata/invalid"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broken.odcs.yaml line 10: /servers/0/port does not match the ODCS v3.1.0 schema")

	dir := t.TempDir()
	writeFile(t, dir, "good.yaml", "apiVersion: v3.2.0\nkind: DataContract\nid: good\nversion: 1.0.0\nstatus: active\n")
	writeFile(t, dir, "bad.yaml", "apiVersion: v3.2.0\nkind: DataContract\nid: bad\nversion: 1.0.0\nstatus: active\nschema:\n  - description: no name\n")
	_, err = discover(t, pluginsdk.RawConfig{"path": dir})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad.yaml line 7: /schema/0 does not match the ODCS v3.2.0 schema")

	res, err := discover(t, pluginsdk.RawConfig{"path": dir, "lenient": true})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"mrn://asset/datacontract/odcs/good"}, keys(byMRN(res.Assets)), "lenient skips the bad file whole")

	cases := map[string]struct{ body, want string }{
		"syntax":  {"apiVersion: v3.2.0\nkind: DataContract\nid: [unclosed\n", "x.yaml: line 2: did not find"},
		"version": {"apiVersion: v2.2.2\nkind: DataContract\nid: old\n", `x.yaml line 1: apiVersion "v2.2.2" is not an Open Data Contract Standard version`},
		"product": {"apiVersion: v0.9.0\nkind: DataProduct\nid: old\n", `x.yaml line 1: apiVersion "v0.9.0" is not an Open Data Product Standard version`},
		"dupkey":  {"apiVersion: v3.2.0\nkind: DataContract\nid: a\nid: b\n", `x.yaml line 4: key "id" appears twice`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d := t.TempDir()
			writeFile(t, d, "x.yaml", tc.body)
			_, err := discover(t, pluginsdk.RawConfig{"path": d})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestDuplicates(t *testing.T) {
	dir := t.TempDir()
	contract := "apiVersion: v3.2.0\nkind: DataContract\nid: same\nversion: 1.0.0\nstatus: active\n"
	writeFile(t, dir, "a.yaml", contract)
	writeFile(t, dir, "b.yaml", contract)
	_, err := discover(t, pluginsdk.RawConfig{"path": dir})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "b.yaml line 3: data contract mrn://asset/datacontract/odcs/same is also described in a.yaml")

	dir = t.TempDir()
	ds := "servers:\n  - server: s\n    type: mysql\n    host: my\n    port: 3306\n    database: shop\nschema:\n  - name: orders\n"
	writeFile(t, dir, "a.yaml", "apiVersion: v3.2.0\nkind: DataContract\nid: one\nversion: 1.0.0\nstatus: active\n"+ds)
	writeFile(t, dir, "b.yaml", "apiVersion: v3.2.0\nkind: DataContract\nid: two\nversion: 1.0.0\nstatus: active\n"+ds)
	_, err = discover(t, pluginsdk.RawConfig{"path": dir})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "b.yaml line 13: dataset mrn://asset/table/mysql@host=my:3306/shop.orders is also described in a.yaml")
}

func TestNothingFound(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "ci.yaml", "on: push\n")
	writeFile(t, dir, "legacy.yaml", "dataContractSpecification: 1.1.0\nid: old\n")
	_, err := discover(t, pluginsdk.RawConfig{"path": dir})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no data contract or data product found")

	_, err = discover(t, pluginsdk.RawConfig{"path": filepath.Join(dir, "missing")})
	assert.Error(t, err)
}

func TestURL(t *testing.T) {
	body, err := os.ReadFile("testdata/contracts/orders.odcs.yaml")
	require.NoError(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orders.odcs.yaml":
			_, _ = w.Write(body)
		case "/away":
			http.Redirect(w, r, "http://elsewhere.invalid/orders.odcs.yaml", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res, err := discover(t, pluginsdk.RawConfig{"path": srv.URL + "/orders.odcs.yaml?token=secret"})
	require.NoError(t, err)
	c := byMRN(res.Assets)["mrn://asset/datacontract/odcs/orders"]
	assert.Equal(t, srv.URL+"/orders.odcs.yaml", c.Metadata["file"], "the query string never reaches metadata")
	assert.Equal(t, srv.URL+"/orders.odcs.yaml", c.ExternalLinks[0].URL)

	_, err = discover(t, pluginsdk.RawConfig{"path": srv.URL + "/missing.yaml"})
	assert.ErrorContains(t, err, "HTTP 404")
	_, err = discover(t, pluginsdk.RawConfig{"path": srv.URL + "/away"})
	assert.ErrorContains(t, err, "refusing a redirect")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"path": "testdata/contracts"})
	assert.NoError(t, err)
	for name, raw := range map[string]pluginsdk.RawConfig{
		"no path":        {},
		"missing":        {"path": "testdata/nope"},
		"bad url":        {"path": "https://"},
		"bad link base":  {"path": "testdata/contracts", "link_base": "ftp://x"},
		"bad glob":       {"path": "testdata/contracts", "include": []any{"[a"}},
		"too large":      {"path": "testdata/contracts", "max_file_bytes": maxFileBytesCeiling + 1},
		"empty zone":     {"path": "testdata/contracts", "server_zones": map[string]any{"prod": ""}},
		"bad zones type": {"path": "testdata/contracts", "server_zones": "prod"},
	} {
		_, err := s.Validate(raw)
		assert.Error(t, err, name)
	}

	c, err := loadConfig(pluginsdk.RawConfig{"path": "x"})
	require.NoError(t, err)
	assert.True(t, c.AttachToDatasets)
	assert.Equal(t, defaultInclude, c.Include)
	assert.Equal(t, defaultMaxFileBytes, c.MaxFileBytes)
	c, err = loadConfig(pluginsdk.RawConfig{"path": "x", "attach_to_datasets": false})
	require.NoError(t, err)
	assert.False(t, c.AttachToDatasets)
}

func TestIdempotent(t *testing.T) {
	raw := pluginsdk.RawConfig{"path": "testdata/contracts"}
	a, err := discover(t, raw)
	require.NoError(t, err)
	b, err := discover(t, raw)
	require.NoError(t, err)
	assert.Equal(t, roundTrip(t, a), roundTrip(t, b))
}

func TestMetaDescribesEveryField(t *testing.T) {
	m := Meta()
	assert.True(t, m.Federates)
	assert.NotEmpty(t, m.MarmotVersion)
	for _, f := range m.ConfigSpec {
		assert.NotEmpty(t, f.Description, f.Name)
	}
	require.Len(t, m.AssetSchemas, 3)
	for _, s := range m.AssetSchemas {
		require.NotEmpty(t, s.Fields, s.DisplayName)
		for _, f := range s.Fields {
			assert.NotEmpty(t, f.Description, s.DisplayName+"."+f.Name)
		}
	}
}
