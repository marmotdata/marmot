package gravitino

import (
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withGlossary serves a metalake's glossary and domains in the shapes of terms.yaml and domains.yaml in docs/open-api of apache/gravitino v2.0.0, as a 2.0.0 server answers them.
func withGlossary(f *fakeGravitino) *fakeGravitino {
	f.on("/metalakes/lake/terms", map[string]any{"code": 0, "terms": []any{
		map[string]any{"name": "Revenue", "definition": "Money in", "synonyms": []string{"Turnover"}, "status": "APPROVED", "domains": []string{"Sales"},
			"broader": []string{}, "narrower": []string{"Net Revenue"}, "related": []string{}, "properties": map[string]string{"steward": "fin", "api-token": "x"},
			"owner": map[string]any{"name": "ana", "type": "user"}, "version": 3, "revisionToken": "r"},
		map[string]any{"name": "Income", "definition": "", "status": "DEPRECATED", "domains": []string{"General"}, "broader": []string{}, "related": []string{}, "properties": map[string]string{}},
		map[string]any{"name": "Net Revenue", "definition": "Revenue less refunds", "status": "APPROVED", "domains": []string{"General"},
			"broader": []string{"Revenue", "Income", "Hidden"}, "related": []string{"Gross Revenue"}, "properties": map[string]string{}},
		map[string]any{"name": "Gross Revenue", "definition": "wip", "status": "DRAFT", "domains": []string{"General"}, "broader": []string{}, "related": []string{}, "properties": map[string]string{}},
	}})
	f.on("/metalakes/lake/terms/Revenue/objects", map[string]any{"code": 0, "bindings": []any{
		map[string]any{"kind": "implemented_by", "object": map[string]any{"fullName": "pg.sales", "type": "schema"}},
		map[string]any{"kind": "implemented_by", "object": map[string]any{"fullName": "pg.sales.orders.amount", "type": "column"}},
	}})
	f.on("/metalakes/lake/terms/Income/objects", map[string]any{"code": 0, "bindings": []any{}})
	f.on("/metalakes/lake/terms/Net%20Revenue/objects", map[string]any{"code": 0, "bindings": []any{
		map[string]any{"kind": "implemented_by", "object": map[string]any{"fullName": "pg.sales.orders", "type": "table"}},
	}})
	f.on("/metalakes/lake/domains", map[string]any{"code": 0, "domains": []any{
		map[string]any{"name": "General", "status": "published", "properties": map[string]string{}},
		map[string]any{"name": "Sales", "status": "published", "backingTag": map[string]any{"name": "sales"}, "properties": map[string]string{}},
		map[string]any{"name": "Sales_EU", "status": "published", "parent": "Sales", "backingTag": map[string]any{"name": "sales_eu"}, "properties": map[string]string{}},
		map[string]any{"name": "Draft", "status": "draft", "backingTag": map[string]any{"name": "draft"}, "properties": map[string]string{}},
	}})
	f.on("/metalakes/lake/domains/Sales/objects", map[string]any{"code": 0, "members": []any{
		map[string]any{"object": map[string]any{"fullName": "pg.sales.orders", "type": "table"}, "relations": []any{map[string]any{"relation": "via_subdomain", "source": map[string]any{"fullName": "Sales_EU", "type": "domain"}}}},
		map[string]any{"object": map[string]any{"fullName": "pg.sales", "type": "schema"}, "relations": []any{map[string]any{"relation": "direct"}}},
	}})
	f.on("/metalakes/lake/domains/Sales_EU/objects", map[string]any{"code": 0, "members": []any{
		map[string]any{"object": map[string]any{"fullName": "pg.sales.orders", "type": "table"}, "relations": []any{map[string]any{"relation": "direct"}}},
	}})
	return f
}

func findTerm(r *pluginsdk.DiscoveryResult, name string) *pluginsdk.GlossaryTerm {
	for i := range r.GlossaryTerms {
		if r.GlossaryTerms[i].Name == name {
			return &r.GlossaryTerms[i]
		}
	}
	return nil
}

func requested(f *fakeGravitino, part string) int {
	n := 0
	for _, r := range f.requests {
		if strings.Contains(r.URL.EscapedPath(), part) {
			n++
		}
	}
	return n
}

func TestDiscover_GlossaryAndDomains(t *testing.T) {
	f := withGlossary(newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales", simpleTable("orders")))

	result := discover(t, f, zoned())

	// Drafts are left out.
	require.Len(t, result.GlossaryTerms, 3)
	assert.Nil(t, findTerm(result, "Gross Revenue"))

	revenue := findTerm(result, "Revenue")
	require.NotNil(t, revenue)
	assert.Equal(t, "Money in", revenue.Definition)
	assert.Empty(t, revenue.Parent)
	assert.Equal(t, []string{"Turnover"}, revenue.Synonyms)
	assert.Equal(t, map[string]any{
		"gravitino": map[string]any{"metalake": "lake", "status": "approved", "properties": map[string]string{"steward": "fin"}},
		"domains":   []string{"Sales"},
		"owners":    []string{"ana"},
	}, revenue.Metadata)

	// A term nobody defined is defined by its name.
	income := findTerm(result, "Income")
	require.NotNil(t, income)
	assert.Equal(t, "Income", income.Definition)
	assert.Equal(t, "deprecated", income.Metadata["gravitino"].(map[string]any)["status"])

	// The first broader term is the parent, the other is related; a hidden term and a draft are not named.
	net := findTerm(result, "Net Revenue")
	require.NotNil(t, net)
	assert.Equal(t, "Income", net.Parent)
	assert.Equal(t, []string{"Revenue"}, net.RelatedTerms)

	orders := findAsset(result, ordersMRN)
	require.NotNil(t, orders)
	assert.Equal(t, []string{"Net Revenue"}, orders.Terms)
	// Only the domain the table belongs to directly, not its parent.
	assert.Equal(t, []string{"Sales_EU"}, orders.Metadata["domains"])

	sales := findAsset(result, "mrn://asset/schema/gravitino/lake.pg.sales")
	require.NotNil(t, sales)
	// The column binding of Revenue is not read.
	assert.Equal(t, []string{"Revenue"}, sales.Terms)
	assert.Equal(t, []string{"Sales"}, sales.Metadata["domains"])

	catalog := findAsset(result, "mrn://asset/catalog/gravitino/lake.pg")
	require.NotNil(t, catalog)
	assert.Empty(t, catalog.Terms)
	assert.NotContains(t, catalog.Metadata, "domains")

	// A draft domain and one without a backing tag have no members to read.
	assert.Zero(t, requested(f, "/domains/General/"))
	assert.Zero(t, requested(f, "/domains/Draft/"))
}

// A server before 2.0 has no glossary or domains and answers 404 for their paths. That is not a failed read, so the run carries on without them.
func TestDiscover_GlossaryAbsentIsNotAFailure(t *testing.T) {
	f := newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales", simpleTable("orders"))

	result := discover(t, f, zoned())

	assert.Empty(t, result.GlossaryTerms)
	assert.NotNil(t, findAsset(result, ordersMRN))
	assert.Equal(t, 1, requested(f, "/terms"))
	assert.Equal(t, 1, requested(f, "/domains"))
}

func TestDiscover_GlossaryAndDomainsOff(t *testing.T) {
	f := withGlossary(newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales", simpleTable("orders")))

	result := discover(t, f, pluginsdk.RawConfig{"catalog_zones": map[string]any{"pg": "z"}, "include_glossary": false, "include_domains": false})

	assert.Empty(t, result.GlossaryTerms)
	assert.Empty(t, findAsset(result, ordersMRN).Terms)
	assert.NotContains(t, findAsset(result, ordersMRN).Metadata, "domains")
	assert.Zero(t, requested(f, "/terms"))
	assert.Zero(t, requested(f, "/domains"))
}

// A glossary read that fails, as opposed to one the server does not offer, fails the run rather than dropping the terms of the objects it could not read.
func TestDiscover_FailedGlossaryReadFailsTheRun(t *testing.T) {
	f := withGlossary(newFake().withCatalog("lake", pgCatalog(), "sales").withTables("lake", "pg", "sales", simpleTable("orders")))
	f.fail("/metalakes/lake/terms/Net%20Revenue/objects", http.StatusInternalServerError, 1002, "RuntimeException", "store unavailable")

	_, err := discoverErr(t, f, zoned())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "Net Revenue")
}
