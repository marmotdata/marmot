package stripe

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakeStripe is an in-process Stripe API holding one account: two pages of products (one archived), prices for the first, a webhook endpoint, a billing meter and a balance. Shapes follow Stripe's published OpenAPI description (github.com/stripe/openapi, spec3.json). The account and products carry fields the plugin must never pass on, such as the account's email and a product's metadata values.
type fakeStripe struct {
	srv *httptest.Server

	mu       sync.Mutex
	requests []string
	forms    []string
	products map[string]map[string]any
	// fail answers the given method and path with a status.
	fail map[string]int
	// endpoints overrides the webhook endpoint list.
	endpoints []map[string]any
}

func list(url string, data []map[string]any, hasMore bool) map[string]any {
	if data == nil {
		data = []map[string]any{}
	}
	return map[string]any{"object": "list", "url": url, "has_more": hasMore, "data": data}
}

func newFake(t *testing.T) *fakeStripe {
	f := &fakeStripe{fail: map[string]int{}}
	f.products = map[string]map[string]any{
		"prod_basic": {
			"id": "prod_basic", "object": "product", "name": "Basic plan", "description": "Monthly basic plan", "active": true, "livemode": false,
			"default_price": "price_basic_month", "tax_code": "txcd_10103001", "unit_label": "seat", "created": 1700000000, "updated": 1700000100,
			"metadata": map[string]any{"tier": "secret-tier-value", "owner": "growth"}, "images": []any{}, "url": nil,
		},
		"prod_legacy": {
			"id": "prod_legacy", "object": "product", "name": "Legacy plan", "description": nil, "active": false, "livemode": false,
			"default_price": nil, "tax_code": nil, "created": 1600000000, "updated": 1600000000, "metadata": map[string]any{}, "images": []any{},
		},
	}
	f.endpoints = []map[string]any{{
		"id": "we_orders", "object": "webhook_endpoint", "url": "https://hooks.example.com/stripe/whsec_token_in_path?key=abc",
		"description": "Order service", "enabled_events": []any{"invoice.paid", "checkout.session.completed"}, "status": "enabled",
		"api_version": "2026-09-30.endive", "application": nil, "livemode": false, "created": 1700000200, "metadata": map[string]any{},
	}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeStripe) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	f.requests = append(f.requests, key+"?"+r.URL.RawQuery)
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		f.forms = append(f.forms, r.PostForm.Encode()+"|"+r.Header.Get("Idempotency-Key"))
	}
	if r.Header.Get("Authorization") != "Bearer rk_test_fake" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"type": "invalid_request_error", "message": "Invalid API Key provided"}})
		return
	}
	if st, ok := f.fail[key]; ok {
		writeJSON(w, st, map[string]any{"error": map[string]any{"type": "invalid_request_error", "message": "The provided key does not have the required permissions", "code": "secret_key_required"}})
		return
	}
	switch {
	case key == "GET /v1/account":
		writeJSON(w, 200, map[string]any{
			"id": "acct_fake", "object": "account", "country": "GB", "default_currency": "gbp", "email": "owner@private.example",
			"business_type": "company", "charges_enabled": true, "payouts_enabled": true, "details_submitted": true,
			"business_profile": map[string]any{"name": "Kelp Ltd", "support_phone": "+440000000000", "support_email": "help@private.example"},
			"capabilities":     map[string]any{"card_payments": "active", "transfers": "inactive", "bacs_debit_payments": "active"},
			"controller":       map[string]any{"type": "account"},
		})
	case key == "GET /v1/products":
		if r.URL.Query().Get("starting_after") == "prod_basic" {
			writeJSON(w, 200, list("/v1/products", []map[string]any{f.products["prod_legacy"]}, false))
			return
		}
		page := []map[string]any{f.products["prod_basic"]}
		hasMore := r.URL.Query().Get("active") != "true"
		writeJSON(w, 200, list("/v1/products", page, hasMore))
	case key == "GET /v1/prices":
		writeJSON(w, 200, list("/v1/prices", []map[string]any{
			{"id": "price_basic_year", "object": "price", "product": "prod_basic", "active": true, "currency": "gbp", "type": "recurring", "billing_scheme": "per_unit", "unit_amount": 10000, "tax_behavior": "exclusive", "lookup_key": "basic_yearly", "nickname": "Yearly", "recurring": map[string]any{"interval": "year", "interval_count": 1, "usage_type": "licensed"}},
			{"id": "price_basic_month", "object": "price", "product": "prod_basic", "active": true, "currency": "gbp", "type": "recurring", "billing_scheme": "per_unit", "unit_amount": 1000, "tax_behavior": "exclusive", "nickname": nil, "recurring": map[string]any{"interval": "month", "interval_count": 1, "usage_type": "licensed"}},
			{"id": "price_orphan", "object": "price", "product": "prod_elsewhere", "active": true, "currency": "usd", "type": "one_time"},
		}, false))
	case key == "GET /v1/webhook_endpoints":
		writeJSON(w, 200, list("/v1/webhook_endpoints", f.endpoints, false))
	case key == "GET /v1/billing/meters":
		writeJSON(w, 200, list("/v1/billing/meters", []map[string]any{{
			"id": "mtr_api_calls", "object": "billing.meter", "display_name": "API calls", "event_name": "api_call", "status": "active", "livemode": false, "created": 1700000300,
			"default_aggregation": map[string]any{"formula": "sum"}, "customer_mapping": map[string]any{"type": "by_id", "event_payload_key": "stripe_customer_id"},
			"value_settings": map[string]any{"event_payload_key": "value"}, "event_time_window": nil,
		}}, false))
	case key == "GET /v1/balance":
		writeJSON(w, 200, map[string]any{"object": "balance", "livemode": false,
			"available": []any{map[string]any{"amount": 5000, "currency": "usd", "source_types": map[string]any{"card": 5000}}, map[string]any{"amount": 1200, "currency": "gbp"}},
			"pending":   []any{map[string]any{"amount": 300, "currency": "gbp"}}})
	case strings.HasPrefix(r.URL.Path, "/v1/products/"):
		id := strings.TrimPrefix(r.URL.Path, "/v1/products/")
		p, ok := f.products[id]
		if !ok {
			writeJSON(w, 404, map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": "resource_missing", "message": "No such product: '" + id + "'"}})
			return
		}
		if r.Method == http.MethodPost {
			p["active"] = r.PostForm.Get("active") == "true"
			p["updated"] = p["updated"].(int) + 1
		}
		writeJSON(w, 200, p)
	default:
		writeJSON(w, 404, map[string]any{"error": map[string]any{"type": "invalid_request_error", "message": "Unrecognized request URL"}})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeStripe) calls(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeStripe) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"api_key": "rk_test_fake", "api_base": f.srv.URL}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

// callsWith counts requests starting with prefix whose query contains part.
func (f *fakeStripe) callsWith(prefix, part string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) && strings.Contains(r, part) {
			n++
		}
	}
	return n
}
