package elasticsearch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// liveClient connects to the Elasticsearch or OpenSearch that MARMOT_TEST_ELASTICSEARCH_URL names, with an index of its own, since only a real one tells what a search finds.
func liveClient(t *testing.T) *Client {
	t.Helper()
	url := os.Getenv("MARMOT_TEST_ELASTICSEARCH_URL")
	if url == "" {
		t.Skip("MARMOT_TEST_ELASTICSEARCH_URL is not set")
	}
	client, err := NewClient(&config.ElasticsearchConfig{Addresses: []string{url}, Index: "marmot-test-" + strconv.FormatInt(time.Now().UnixNano(), 36)})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = client.es.Indices.Delete(context.Background(), opensearchapi.IndicesDeleteReq{Indices: []string{client.index}})
	})
	return client
}

func (c *Client) refresh(t *testing.T) {
	t.Helper()
	_, err := c.es.Indices.Refresh(t.Context(), &opensearchapi.IndicesRefreshReq{Index: []string{c.index}})
	require.NoError(t, err)
}

func found(t *testing.T, c *Client, filter search.Filter) []string {
	t.Helper()
	if filter.Limit == 0 {
		filter.Limit = 20
	}
	results, _, _, err := c.Search(t.Context(), filter)
	require.NoError(t, err, filter.Query)
	names := []string{}
	for _, r := range results {
		names = append(names, r.Name)
	}
	return names
}

func jsonBody(t *testing.T, v any) io.Reader {
	t.Helper()
	body, err := json.Marshal(v)
	require.NoError(t, err)
	return bytes.NewReader(body)
}

func table(name, description, docs, columns string, tags ...string) search.SearchDocument {
	mrn := "mrn://asset/table/pg/shop.public." + name
	return search.SearchDocument{Type: "asset", EntityID: name, Name: name, MRN: &mrn, Description: &description, Documentation: &docs, Columns: columns, Tags: tags, UpdatedAt: time.Now(), Version: time.Now().UnixMicro()}
}

func TestWhatASearchFinds(t *testing.T) {
	c := liveClient(t)
	require.NoError(t, c.CreateIndex(t.Context()))
	require.NoError(t, c.BulkIndex(t.Context(), []search.SearchDocument{
		table("customers", "People who bought something", "", "id customer_email customer email"),
		table("customers_backup", "A copy of customers", "", "id"),
		table("supplier_accounts", "Where money goes", "", "iban shipTo ship To"),
		table("order_items", "Lines of each sale", "", "id", "month-end"),
		table("order", "", "", "id"),
		table("order_a", "", "", "id"),
		table("parcels", "", "", "id"),
		table("mentions", "", "The parcels of shop, shop parcels and parcels in shop", "id"),
		table("absences", "Days of sick leave", "Runbook\nWho approves holidays", "email of the customer"),
		table("people.premium.rejected.v2", "", "", "id"),
		table("churn_rates", "", "", "id"),
		table("orders_daily", "", "", "id"),
		table("budget_2026", "", "", "id"),
		table("costumers", "", "", "id", "theatre"),
		{Type: "glossary", EntityID: "g1", Name: "Costumers"},
	}))
	c.refresh(t)

	for q, want := range map[string]string{
		"customer":                               "customers",
		"CUSTOMERS":                              "customers",
		"iban":                                   "supplier_accounts",
		"ship_to":                                "supplier_accounts",
		"customer_email":                         "customers",
		"holiday":                                "absences",
		"month end":                              "order_items",
		"orders":                                 "order",
		"orderitems":                             "order_items",
		"suppl":                                  "supplier_accounts",
		"custmers":                               "customers",
		"xustomers":                              "customers",
		"cutsomers":                              "customers",
		"what is churn rate?":                    "churn_rates",
		`"sick leave"`:                           "absences",
		`"people.premium.rejected.v2"`:           "people.premium.rejected.v2",
		"mrn://asset/table/pg/shop.public.order": "order",
		"MRN://asset/table/pg/shop.public.customers?tab=schema":                   "customers",
		`"mrn://asset/table/pg/shop.public.absences"`:                             "absences",
		"<MRN://asset/table/pg/shop.public.absences#columns>":                     "absences",
		"http://localhost:8080/discover/table/pg/shop.public.absences?tab=schema": "absences",
		"(mrn://asset/table/pg/shop.public.absences)":                             "absences",
		"give me all supplier accounts":                                           "supplier_accounts",
		"shop.public.absences":                                                    "absences",
		"shop absences":                                                           "absences",
		"shop parcels":                                                            "parcels",
		"shop order":                                                              "order",
		"public.order":                                                            "order",
		"shop.public.Order":                                                       "order",
		"public.absences":                                                         "absences",
		`customers "`:                                                             "customers",
	} {
		got := found(t, c, search.Filter{Query: q})
		if assert.NotEmpty(t, got, q) {
			assert.Equal(t, want, got[0], "%s: %v", q, got)
		}
	}
	for q, want := range map[string][]string{
		"customer_email":                 {"customers"},
		"customers -backup":              {"customers", "absences"},
		"???":                            {},
		`"leave sick"`:                   {},
		"iban holiday":                   {},
		"iban holiday sick leave":        {"absences"}, // all but one of several words
		"budget_2025":                    {},           // another number is no misspelling
		"mrn://asset/table/pg/shop.none": {},
	} {
		assert.ElementsMatch(t, want, found(t, c, search.Filter{Query: q}), q)
	}
	assert.Empty(t, found(t, c, search.Filter{Query: "customer_email", HiddenAssets: []string{"customers"}, Types: []search.ResultType{search.ResultTypeGlossary}}))
	assert.Empty(t, found(t, c, search.Filter{Query: "customers", Tags: []string{"theatre"}}), "what a filter leaves out is not made up for")
	assert.Empty(t, found(t, c, search.Filter{Query: "customers", Types: []search.ResultType{search.ResultTypeGlossary}}))
	assert.Equal(t, []string{"order_items"}, found(t, c, search.Filter{Query: "ordr itmes", Tags: []string{"month-end"}}))
	assert.NotContains(t, found(t, c, search.Filter{Query: "custmers", HiddenAssets: []string{"customers"}}), "customers", "the second look leaves out what the first does")
}

// Documents without the new fields are found as before, beside those that have them, until a reindex over the same index fills them.
func TestAnIndexOfAnEarlierReleaseKeepsAnswering(t *testing.T) {
	c := liveClient(t)
	mappings := buildTypeMappings()
	for field := range wordMappings() {
		delete(mappings["properties"].(map[string]any), field)
	}
	settings := c.buildIndexSettings()
	_, err := c.es.Indices.Create(t.Context(), opensearchapi.IndicesCreateReq{Index: c.index, Body: jsonBody(t, map[string]any{"settings": settings, "mappings": mappings})})
	require.NoError(t, err)
	docs := []search.SearchDocument{table("windmills", "", "", "blades"), table("mills", "", "", "id")}
	for _, doc := range docs {
		old := documentToMap(doc)
		for field := range wordMappings() {
			delete(old, field)
		}
		_, err := c.es.Index(t.Context(), opensearchapi.IndexReq{Index: c.index, DocumentID: docID(doc.Type, doc.EntityID), Body: jsonBody(t, old)})
		require.NoError(t, err)
	}
	require.NoError(t, c.CreateIndex(t.Context()))
	current, err := c.Current(t.Context())
	require.NoError(t, err)
	assert.False(t, current, "it has the fields and not yet what goes in them")
	require.NoError(t, c.BulkIndex(t.Context(), []search.SearchDocument{table("fct_windmills_repairs", "", "", "id")}))
	c.refresh(t)

	assert.Equal(t, []string{"windmills", "fct_windmills_repairs"}, found(t, c, search.Filter{Query: "windmills"}))
	assert.Empty(t, found(t, c, search.Filter{Query: "blades"}))
	require.NoError(t, c.BulkIndex(t.Context(), docs))
	c.refresh(t)
	assert.Equal(t, []string{"windmills"}, found(t, c, search.Filter{Query: "blades"}))

	require.NoError(t, c.MarkCurrent(t.Context()))
	current, err = c.Current(t.Context())
	require.NoError(t, err)
	assert.True(t, current)
	require.NoError(t, c.CreateIndex(t.Context()))
	current, err = c.Current(t.Context())
	require.NoError(t, err)
	assert.True(t, current, "a start leaves the mark")

	var held []search.EntityRef
	for page, err := c.Entities(t.Context(), nil, 2); len(page) > 0; page, err = c.Entities(t.Context(), &page[len(page)-1], 2) {
		require.NoError(t, err)
		held = append(held, page...)
	}
	assert.Equal(t, []search.EntityRef{{Type: "asset", ID: "fct_windmills_repairs"}, {Type: "asset", ID: "mills"}, {Type: "asset", ID: "windmills"}}, held)
}

func TestTheNewestVersionStaysWhateverArrivesLast(t *testing.T) {
	c := liveClient(t)
	require.NoError(t, c.CreateIndex(t.Context()))
	read := func(version int64, description string) search.SearchDocument {
		doc := table("orders", description, "", "")
		doc.Version = version
		return doc
	}
	require.NoError(t, c.BulkIndex(t.Context(), []search.SearchDocument{read(20, "falcons")}))
	require.NoError(t, c.BulkIndex(t.Context(), []search.SearchDocument{read(10, "herons")}), "a batch that was read before")
	require.NoError(t, c.BulkDelete(t.Context(), []search.EntityRef{{Type: "asset", ID: "orders"}, {Type: "asset", ID: "none"}}, 10))
	c.refresh(t)
	assert.Equal(t, []string{"orders"}, found(t, c, search.Filter{Query: "falcons"}))
	require.NoError(t, c.BulkDelete(t.Context(), []search.EntityRef{{Type: "asset", ID: "orders"}, {Type: "asset", ID: "none"}}, 30))
	require.NoError(t, c.BulkIndex(t.Context(), []search.SearchDocument{read(20, "falcons")}), "a batch that was read before the deletion")
	c.refresh(t)
	assert.Empty(t, found(t, c, search.Filter{Query: "falcons"}))
	require.NoError(t, c.BulkIndex(t.Context(), []search.SearchDocument{read(40, "falcons")}))
	c.refresh(t)
	assert.Equal(t, []string{"orders"}, found(t, c, search.Filter{Query: "falcons"}))
}

func TestAnIndexDeletedWhileMarmotRunsIsMadeAgain(t *testing.T) {
	c := liveClient(t)
	require.NoError(t, c.CreateIndex(t.Context()))
	require.NoError(t, c.MarkCurrent(t.Context()))
	_, err := c.es.Indices.Delete(t.Context(), opensearchapi.IndicesDeleteReq{Indices: []string{c.index}})
	require.NoError(t, err)
	current, err := c.Current(t.Context())
	require.NoError(t, err)
	assert.False(t, current, "it is gone")

	doc := table("orders", "", "", "")
	doc.URLPath = "/discover/table/pg/orders"
	require.NoError(t, c.BulkIndex(t.Context(), []search.SearchDocument{doc}), "a save makes Elasticsearch create one of its own")
	current, err = c.Current(t.Context())
	require.NoError(t, err)
	assert.False(t, current)
	require.NoError(t, c.CreateIndex(t.Context()))
	require.NoError(t, c.BulkIndex(t.Context(), []search.SearchDocument{doc}))
	_, err = c.es.Index(t.Context(), opensearchapi.IndexReq{Index: c.index, DocumentID: "note", Body: jsonBody(t, map[string]any{"note": "not Marmot's"})})
	require.NoError(t, err)
	held, err := c.Entities(t.Context(), nil, 20000)
	require.NoError(t, err)
	assert.Equal(t, []search.EntityRef{{Type: "asset", ID: "orders"}}, held)
	assert.Equal(t, []string{"orders"}, found(t, c, search.Filter{Query: "order"}))
}

// An earlier release saved into an index that somebody had deleted, so that Elasticsearch made one without the new fields.
func TestAnIndexMadeByElasticsearchUnderAnEarlierReleaseIsMadeAgain(t *testing.T) {
	c := liveClient(t)
	doc := table("orders", "", "", "")
	doc.URLPath = "/discover/table/pg/orders"
	old := documentToMap(doc)
	for field := range wordMappings() {
		delete(old, field)
	}
	_, err := c.es.Index(t.Context(), opensearchapi.IndexReq{Index: c.index, DocumentID: docID(doc.Type, doc.EntityID), Body: jsonBody(t, old)})
	require.NoError(t, err)
	require.NoError(t, c.CreateIndex(t.Context()))
	require.NoError(t, c.BulkIndex(t.Context(), []search.SearchDocument{doc}))
	c.refresh(t)
	assert.Equal(t, []string{"orders"}, found(t, c, search.Filter{Query: "order"}))
}

func TestASearchThatFindsATableLeavesOutItsPartitions(t *testing.T) {
	c := liveClient(t)
	require.NoError(t, c.CreateIndex(t.Context()))
	payment := table("payment", "", "", "amount")
	kind := "Table"
	payment.AssetType, payment.Metadata = &kind, map[string]any{"partition_key": "RANGE (paid_at)"}
	docs := []search.SearchDocument{payment, table("customer", "", "", "amount")}
	for _, month := range []string{"01", "02", "03"} {
		tags := []string{}
		if month == "03" {
			tags = append(tags, "disputed")
		}
		partition := table("payment_p2026_"+month, "", "", "amount", tags...)
		partition.PartitionOf = []string{"payment"}
		docs = append(docs, partition)
	}
	require.NoError(t, c.BulkIndex(t.Context(), docs))
	c.refresh(t)
	for q, want := range map[string][]string{
		"payment": {"payment"}, "amount": {"payment", "customer"}, "shop.public.payment": {"payment"}, "paymnet": {"payment"},
	} {
		results, total, facets, err := c.Search(t.Context(), search.Filter{Query: q, Limit: 20})
		require.NoError(t, err)
		names := []string{}
		for _, r := range results {
			names = append(names, r.Name)
		}
		assert.ElementsMatch(t, want, names, q)
		assert.Equal(t, len(want), total, q)
		assert.Equal(t, len(want), facets.Types[search.ResultTypeAsset], q)
	}
	for _, q := range []string{"payment_p2026_02", "shop.public.payment_p2026_02"} {
		assert.Equal(t, "payment_p2026_02", found(t, c, search.Filter{Query: q})[0], q)
	}
	assert.Len(t, found(t, c, search.Filter{Query: "payment_p2026"}), 3, "half a name")
	assert.Equal(t, []string{"payment_p2026_03"}, found(t, c, search.Filter{Query: "payment", Tags: []string{"disputed"}}), "a filter the table does not meet")
}
