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
