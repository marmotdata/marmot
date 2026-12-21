package stripe

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func TestLoadConfig(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{"api_key": "rk_live_x"})
	require.NoError(t, err)
	assert.True(t, c.IncludeProducts && c.IncludeArchivedProducts && c.IncludeWebhooks && c.IncludeMeters && c.IncludeObjects, "include_* default to true")
	assert.Equal(t, defaultObjects, c.Objects)

	c, err = loadConfig(pluginsdk.RawConfig{"api_key": "rk_test_x", "include_meters": false, "objects": []any{"Charge", "charge", "customer"}})
	require.NoError(t, err)
	assert.False(t, c.IncludeMeters)
	assert.Equal(t, []string{"charge", "customer"}, c.Objects)

	for name, raw := range map[string]pluginsdk.RawConfig{
		"no key":                {},
		"publishable key":       {"api_key": "pk_live_x"},
		"unknown object":        {"api_key": "rk_test_x", "objects": []any{"card"}},
		"pipeline no schema":    {"api_key": "rk_test_x", "data_pipeline": map[string]any{"warehouse": "snowflake", "database": "STRIPE"}},
		"pipeline no warehouse": {"api_key": "rk_test_x", "data_pipeline": map[string]any{"database": "STRIPE", "schema": "S"}},
		"pipeline bad":          {"api_key": "rk_test_x", "data_pipeline": map[string]any{"warehouse": "bigquery", "database": "a", "schema": "b"}},
		"host not redshift":     {"api_key": "rk_test_x", "data_pipeline": map[string]any{"warehouse": "snowflake", "database": "a", "schema": "b", "host": "h"}},
		"api_base not url":      {"api_key": "rk_test_x", "api_base": "ftp://x"},
		"tool product bad":      {"api_key": "rk_test_x", "tools": map[string]any{"products": []any{"prod/../x"}}},
	} {
		_, err := loadConfig(raw)
		assert.Error(t, err, name)
	}
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	result, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{
		"objects":       []any{"charge", "customer"},
		"data_pipeline": map[string]any{"warehouse": "snowflake", "database": "stripe_db", "schema": "stripe", "zone": "wh"},
		"tags":          []any{"billing"},
	}))
	require.NoError(t, err)
	assets := byMRN(result)

	account := assets["mrn://asset/account/stripe/acct_fake"]
	require.NotNil(t, account.MRN)
	assert.Equal(t, "Kelp Ltd", *account.Name)
	assert.Equal(t, map[string]any{
		"account_id": "acct_fake", "mode": "test", "country": "GB", "default_currency": "gbp", "business_name": "Kelp Ltd", "business_type": "company",
		"controller_type": "account", "charges_enabled": true, "payouts_enabled": true, "details_submitted": true,
		"capabilities": []string{"bacs_debit_payments", "card_payments"},
	}, account.Metadata)
	assert.Equal(t, []string{"billing"}, account.Tags)

	basic := assets["mrn://asset/product/stripe/prod_basic"]
	require.NotNil(t, basic.MRN)
	assert.Equal(t, "Basic plan", *basic.Name)
	assert.Equal(t, "Monthly basic plan", *basic.Description)
	assert.Equal(t, map[string]any{
		"product_id": "prod_basic", "active": true, "livemode": false, "default_price": "price_basic_month", "tax_code": "txcd_10103001",
		"unit_label": "seat", "metadata_keys": []string{"owner", "tier"}, "created": "2023-11-14T22:13:20Z",
	}, basic.Metadata)
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(basic.Schema["columns"]), &cols))
	require.Len(t, cols, 2, "the price of another product is not a column")
	assert.Equal(t, map[string]any{"column_name": "price_basic_month", "data_type": "recurring", "active": true, "currency": "gbp", "billing_scheme": "per_unit", "interval": "month", "interval_count": float64(1), "usage_type": "licensed", "tax_behavior": "exclusive"}, cols[0])
	assert.Equal(t, "Yearly", cols[1]["description"])
	assert.Equal(t, "basic_yearly", cols[1]["lookup_key"])
	assert.NotContains(t, basic.Schema["columns"], "1000", "amounts are never catalogued")

	legacy := assets["mrn://asset/product/stripe/prod_legacy"]
	require.NotNil(t, legacy.MRN, "archived products are catalogued by default, from the second page")
	assert.Equal(t, false, legacy.Metadata["active"])
	assert.Nil(t, legacy.Description)
	assert.Empty(t, legacy.Schema)

	hook := assets["mrn://asset/webhook/stripe/we_orders"]
	require.NotNil(t, hook.MRN)
	assert.Equal(t, "hooks.example.com", *hook.Name)
	assert.Equal(t, "Order service", *hook.Description)
	assert.Equal(t, map[string]any{
		"endpoint_id": "we_orders", "url_host": "hooks.example.com", "status": "enabled", "enabled_events": []string{"checkout.session.completed", "invoice.paid"},
		"api_version": "2026-09-30.endive", "livemode": false, "created": "2023-11-14T22:16:40Z",
	}, hook.Metadata)

	meter := assets["mrn://asset/meter/stripe/mtr_api_calls"]
	require.NotNil(t, meter.MRN)
	assert.Equal(t, "API calls", *meter.Name)
	assert.Equal(t, map[string]any{
		"meter_id": "mtr_api_calls", "event_name": "api_call", "aggregation": "sum", "status": "active", "customer_mapping_key": "stripe_customer_id",
		"value_key": "value", "livemode": false, "created": "2023-11-14T22:18:20Z",
	}, meter.Metadata)

	charge := assets["mrn://asset/table/stripe/acct_fake.charge"]
	require.NotNil(t, charge.MRN)
	assert.Equal(t, map[string]any{"stripe_object": "charge", "api_version": catalog.APIVersion, "data_pipeline_table": "charges"}, charge.Metadata)
	var chargeCols []objectColumn
	require.NoError(t, json.Unmarshal([]byte(charge.Schema["columns"]), &chargeCols))
	assert.Len(t, chargeCols, len(catalog.Objects["charge"].Fields))
	for _, c := range chargeCols {
		assert.Equal(t, c.Name == "id", c.PrimaryKey, c.Name)
	}

	pipeline := assets["mrn://asset/pipeline/stripe/acct_fake.data_pipeline"]
	require.NotNil(t, pipeline.MRN)
	table := assets["mrn://asset/table/snowflake@wh/stripe_db.stripe.charges"]
	require.NotNil(t, table.MRN)
	assert.Equal(t, []string{"Snowflake"}, table.Providers)
	assert.Equal(t, "CHARGES", *table.Name)

	assert.Len(t, result.Assets, 10)
	edges := map[string]bool{}
	for _, e := range result.Lineage {
		edges[e.Source+" "+e.Type+" "+e.Target] = true
	}
	assert.Len(t, result.Lineage, 11)
	assert.True(t, edges["mrn://asset/account/stripe/acct_fake CONTAINS mrn://asset/product/stripe/prod_basic"])
	assert.True(t, edges["mrn://asset/table/stripe/acct_fake.customer FEEDS mrn://asset/pipeline/stripe/acct_fake.data_pipeline"])
	assert.True(t, edges["mrn://asset/pipeline/stripe/acct_fake.data_pipeline PRODUCES mrn://asset/table/snowflake@wh/stripe_db.stripe.customers"])

	out, _ := json.Marshal(result)
	for _, secret := range []string{"owner@private.example", "help@private.example", "+440000000000", "secret-tier-value", "whsec_token_in_path", "key=abc"} {
		assert.NotContains(t, string(out), secret)
	}
	assert.Zero(t, f.calls("GET /v1/customers"))
	assert.Zero(t, f.calls("GET /v1/charges"))
}

func TestDiscoverOnlyActiveProductsWithoutPipeline(t *testing.T) {
	f := newFake(t)
	result, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"include_archived_products": false, "include_object_schemas": false, "include_meters": false, "include_webhook_endpoints": false}))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 2)
	assert.Equal(t, 1, f.callsWith("GET /v1/products?", "active=true"))
	assert.Zero(t, f.calls("GET /v1/billing/meters"))
	for _, e := range result.Lineage {
		assert.NotEqual(t, "FEEDS", e.Type)
	}
}

func TestDiscoverFailsOnDeniedList(t *testing.T) {
	for _, path := range []string{"GET /v1/account", "GET /v1/products", "GET /v1/prices", "GET /v1/webhook_endpoints", "GET /v1/billing/meters"} {
		f := newFake(t)
		f.fail[path] = http.StatusForbidden
		_, err := (&Source{}).Discover(context.Background(), f.config(nil))
		require.Error(t, err, path)
		assert.Contains(t, err.Error(), "403", path)
		assert.Contains(t, err.Error(), "permissions", path)
		assert.NotContains(t, err.Error(), "rk_test_fake", path)
	}
}

func TestDiscoverRejectsBadKey(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"api_key": "rk_test_wrong", "api_base": f.srv.URL})
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "401"), err.Error())
}

func TestObjectCatalog(t *testing.T) {
	for _, o := range defaultObjects {
		schema, ok := catalog.Objects[o]
		require.True(t, ok, o)
		assert.NotEmpty(t, schema.Description, o)
		assert.NotEmpty(t, schema.Fields, o)
		assert.Contains(t, schema.Fields, objectField{Name: "id", Type: "string", Description: "Unique identifier for the object."}, o)
	}
}
