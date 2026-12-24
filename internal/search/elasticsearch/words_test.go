package elasticsearch

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDocumentHoldsEveryWordOfAnAsset(t *testing.T) {
	description, kind, docs := "What people bought", "Table", "Runbook\nCall the accountsTeam"
	m := documentToMap(search.SearchDocument{
		Type: "asset", EntityID: "1", Name: "fct_OrderItems", Description: &description, AssetType: &kind, Providers: []string{"PostgreSQL"},
		Tags: []string{"month-end"}, Documentation: &docs, Columns: "customer_email shipTo.postCode", Metadata: map[string]any{"owner": "finance"},
	})
	assert.Equal(t, "fct_orderitems", m["exact_name"])
	assert.Equal(t, "fct order items", m["names"])
	assert.Equal(t, "what people bought table postgre sql postgresql", m["about"])
	for _, word := range []string{"order items", "orderitems", "bought", "month end", "runbook", "accounts team", "customer email", "ship to post code", "finance"} {
		assert.Contains(t, m["words"], word)
	}
}

func TestTextQueryPutsTheNameItselfAndItsPluralFirst(t *testing.T) {
	kinds := func(q string) map[string]any {
		found := map[string]any{}
		should := wordsQuery(q)["bool"].(clause)["should"].([]clause)
		for _, kind := range should[len(should)-1]["dis_max"].(clause)["queries"].([]clause) {
			c := kind["constant_score"].(clause)
			for _, how := range []string{"term", "terms"} {
				if names, ok := c["filter"].(clause)[how]; ok {
					found[how] = names.(clause)["exact_name"]
					found[how+" worth"] = c["boost"]
				}
			}
		}
		return found
	}
	one := kinds("Order")
	assert.Equal(t, "order", one["term"])
	assert.Contains(t, one["terms"], "orders")
	assert.Contains(t, kinds("orders")["terms"], "order")
	assert.Greater(t, one["term worth"], one["terms worth"])
	assert.Equal(t, "orders", kinds(`"orders"`)["term"], "quotes are no part of a name")
	assert.NotContains(t, kinds("order items"), "terms", "only one word has a plural to look for")
}

func TestWordsInQuotesAndAfterAMinusAreOperators(t *testing.T) {
	for q, operator := range map[string]bool{`"sick leave"`: true, "order -item": true, "month-end": false, "order - item": false, "order_items": false} {
		_, isOperator := wordsQuery(q)["bool"].(clause)["must"].(clause)["simple_query_string"]
		assert.Equal(t, operator, isOperator, q)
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
		_, _ = w.Write([]byte(`{"acknowledged":true}`))
	}))
	defer server.Close()
	client, err := NewClient(&config.ElasticsearchConfig{Addresses: []string{server.URL}, Index: "catalog"})
	require.NoError(t, err)

	require.NoError(t, client.CreateIndex(t.Context()))
	assert.Equal(t, []string{"HEAD /catalog", "PUT /catalog/_mapping"}, calls)
	for field := range wordMappings() {
		assert.Contains(t, put.Properties, field)
		assert.Contains(t, buildTypeMappings()["properties"], field, "a new index has them from the start")
	}
}
