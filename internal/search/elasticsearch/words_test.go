package elasticsearch

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDocumentHoldsEveryWordOfAnAsset(t *testing.T) {
	description, kind, mrn, docs := "What people bought", "Table", "mrn://asset/table/pg/shop.public.items", "Runbook\nCall the accountsTeam"
	m := documentToMap(search.SearchDocument{
		Type: "asset", EntityID: "1", Name: "fct_OrderItems", MRN: &mrn, Description: &description, AssetType: &kind, Providers: []string{"PostgreSQL"},
		Tags: []string{"month-end"}, Documentation: &docs, Columns: "customer_email shipTo.postCode", Metadata: map[string]any{"owner": "finance"},
	})
	assert.Equal(t, "fct_orderitems", m["exact_name"])
	assert.Equal(t, "fct order items", m["names"])
	assert.Equal(t, "what people bought table postgre sql postgresql", m["about"])
	for _, word := range []string{"order items", "fctorderitems", "shop public items", "bought", "month end", "runbook", "accounts team", "customer email", "ship to post code", "finance"} {
		assert.Contains(t, m["words"], word)
	}
}

func TestWordsInQuotesAndAfterAMinusAreOperators(t *testing.T) {
	for q, want := range map[string]string{
		`"sick leave"`:       `"sick leave"`,
		"order -item":        `"order" -"item"`,
		`"a.b_c" -OrderItem`: `"a b c" -"order item"`,
		`-"sick leave" days`: `-"sick leave" "days"`,
		"month-end":          "", "order - item": "", "order_items": "", `orders "`: "", `""`: "",
	} {
		assert.Equal(t, want != "", hasOperators(q), q)
		if want != "" {
			assert.Equal(t, want, operators("words", q)["simple_query_string"].(clause)["query"], q)
		}
	}
}

func TestWordsThatOnlyAskAreLeftOut(t *testing.T) {
	for q, want := range map[string]string{"What is churn rate?": "churn rate?", "our employees": "employees", "who are you": "who are you", "all_orders": "all_orders"} {
		assert.Equal(t, want, subject(q))
	}
}

// An index made by an earlier release takes on the new fields where it stands, so the entries it holds stay and a reindex only fills them.
func TestAnIndexThatIsThereTakesOnTheNewFields(t *testing.T) {
	var calls []string
	var put struct{ Properties map[string]any }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			assert.NoError(t, json.Unmarshal(body, &put))
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"catalog":{"mappings":{"properties":{"entity_id":{"type":"keyword"}}}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"acknowledged":true}`))
	}))
	defer server.Close()
	client, err := NewClient(&config.ElasticsearchConfig{Addresses: []string{server.URL}, Index: "catalog"})
	require.NoError(t, err)

	require.NoError(t, client.CreateIndex(t.Context()))
	assert.Equal(t, []string{"HEAD /catalog", "GET /catalog/_mapping", "PUT /catalog/_mapping"}, calls)
	for field := range wordMappings() {
		assert.Contains(t, put.Properties, field)
		assert.Contains(t, buildTypeMappings()["properties"], field, "a new index has them from the start")
	}
}

// A refused document is refused again by a reindex, so only the other failures ask for one.
func TestAFailedWriteSaysWhetherAReindexCanMendIt(t *testing.T) {
	status, body := 0, ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	client, err := NewClient(&config.ElasticsearchConfig{Addresses: []string{server.URL}})
	require.NoError(t, err)
	doc := search.SearchDocument{Type: "asset", EntityID: "1", Name: "orders"}
	const refused = `{"error":{"type":"mapper_parsing_exception","reason":"no"},"status":400}`

	for code, missed := range map[int]bool{400: false, 403: true, 429: true, 500: true} {
		status, body = code, refused
		err := client.BulkIndex(t.Context(), []search.SearchDocument{doc})
		require.Error(t, err)
		assert.Equal(t, missed, errors.Is(err, search.ErrIndexUnavailable), "status %d: %v", code, err)
	}
	for code, missed := range map[string]bool{"400": false, "429": true} {
		status, body = 200, `{"errors":true,"items":[{"index":{"_id":"asset:1","status":`+code+`,"error":{"type":"x","reason":"no"}}}]}`
		err := client.BulkIndex(t.Context(), []search.SearchDocument{doc})
		require.Error(t, err)
		assert.Equal(t, missed, errors.Is(err, search.ErrIndexUnavailable), "item status %s: %v", code, err)
	}
	status, body = 200, `{"errors":true,"items":[{"index":{"_id":"asset:1","status":409,"error":{"type":"x","reason":"no"}}}]}`
	require.NoError(t, client.BulkIndex(t.Context(), []search.SearchDocument{doc}), "a later version is there already")
	require.NoError(t, client.BulkDelete(t.Context(), []search.EntityRef{{Type: "asset", ID: "1"}}, 1))
	server.Close()
	require.ErrorIs(t, client.BulkIndex(t.Context(), []search.SearchDocument{doc}), search.ErrIndexUnavailable)
	require.ErrorIs(t, client.BulkDelete(t.Context(), []search.EntityRef{{Type: "asset", ID: "1"}}, 1), search.ErrIndexUnavailable)
	require.ErrorIs(t, client.BulkIndex(t.Context(), []search.SearchDocument{doc}), search.ErrIndexUnavailable)
}

func TestABatchThatIsTooLargeGoesInParts(t *testing.T) {
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		ids := regexp.MustCompile(`"_id":"asset:(\w+)"`).FindAllStringSubmatch(string(body), -1)
		if len(ids) > 2 || ids[0][1] == "huge" {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"status":413}`))
			return
		}
		for _, id := range ids {
			sent = append(sent, id[1])
		}
		_, _ = w.Write([]byte(`{"errors":false,"items":[]}`))
	}))
	defer server.Close()
	client, err := NewClient(&config.ElasticsearchConfig{Addresses: []string{server.URL}})
	require.NoError(t, err)
	var docs []search.SearchDocument
	for _, id := range []string{"a", "b", "c", "huge", "d"} {
		docs = append(docs, search.SearchDocument{Type: "asset", EntityID: id})
	}
	err = client.BulkIndex(t.Context(), docs)
	require.Error(t, err)
	assert.NotErrorIs(t, err, search.ErrIndexUnavailable, "the one that is too large by itself is refused")
	assert.Equal(t, []string{"a", "b", "c", "d"}, sent)
}

func TestAnAccountThatMayNotRefreshStillLists(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/_refresh") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"type":"security_exception","reason":"unauthorized"},"status":403}`))
			return
		}
		_, _ = w.Write([]byte(`{"hits":{"hits":[{"_id":"asset:1","_source":{"type":"asset","entity_id":"1"}}]}}`))
	}))
	defer server.Close()
	client, err := NewClient(&config.ElasticsearchConfig{Addresses: []string{server.URL}})
	require.NoError(t, err)
	held, err := client.Entities(t.Context(), nil, 10)
	require.NoError(t, err)
	assert.Equal(t, []search.EntityRef{{Type: "asset", ID: "1"}}, held)
}

// Elasticsearch answers for a moment as if it had no index before it has loaded those it holds.
func TestAnIndexThatAppearsWhileItIsMadeIsUsed(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch len(calls) {
		case 1:
			w.WriteHeader(http.StatusNotFound)
		case 2:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"resource_already_exists_exception","reason":"index [catalog] already exists"},"status":400}`))
		case 4:
			_, _ = w.Write([]byte(`{"catalog":{"mappings":{"properties":{"entity_id":{"type":"keyword"}}}}}`))
		default:
			_, _ = w.Write([]byte(`{"acknowledged":true}`))
		}
	}))
	defer server.Close()
	client, err := NewClient(&config.ElasticsearchConfig{Addresses: []string{server.URL}, Index: "catalog"})
	require.NoError(t, err)
	require.NoError(t, client.CreateIndex(t.Context()))
	assert.Equal(t, []string{"HEAD /catalog", "PUT /catalog", "HEAD /catalog", "GET /catalog/_mapping", "PUT /catalog/_mapping"}, calls)
}

func TestAServerThatNeverAnswersIsNotHealthy(t *testing.T) {
	stop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	defer server.Close()
	defer close(stop)
	client, err := NewClient(&config.ElasticsearchConfig{Addresses: []string{server.URL}})
	require.NoError(t, err)
	started := time.Now()
	assert.False(t, client.Healthy(t.Context()))
	assert.Less(t, time.Since(started), 2*healthTimeout)
}
