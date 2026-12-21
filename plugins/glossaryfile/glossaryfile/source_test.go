package glossaryfile

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discover(t *testing.T, raw pluginsdk.RawConfig) ([]pluginsdk.GlossaryTerm, error) {
	t.Helper()
	res, err := (&Source{}).Discover(context.Background(), raw)
	if err != nil {
		return nil, err
	}
	return res.GlossaryTerms, nil
}

func byName(terms []pluginsdk.GlossaryTerm) map[string]pluginsdk.GlossaryTerm {
	out := map[string]pluginsdk.GlossaryTerm{}
	for _, t := range terms {
		out[t.Name] = t
	}
	return out
}

func names(terms []pluginsdk.GlossaryTerm) []string {
	var out []string
	for _, t := range terms {
		out = append(out, t.Name)
	}
	return out
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	return p
}

func TestOpenMetadataExport(t *testing.T) {
	terms, err := discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries/openmetadata.csv"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"Business terms",
		"Business terms.Gross margin",
		"Business terms.Revenue",
		`Business terms.Revenue."Rev.Recognised"`,
		"Business terms.Revenue.Net revenue",
	}, names(terms))
	got := byName(terms)

	root := got["Business terms"]
	assert.Equal(t, "Business terms", root.Definition)
	assert.Empty(t, root.Parent)
	assert.Equal(t, map[string]any{"source_path": "openmetadata.csv", "source_format": "openmetadata-csv"}, root.Metadata)

	assert.Equal(t, pluginsdk.GlossaryTerm{
		Name:       "Business terms.Revenue",
		Definition: "Income from sales of goods and services.",
		Parent:     "Business terms",
		Synonyms:   []string{"Sales", "Turnover"},
		Tags:       []string{"Finance.Core"},
		Metadata: map[string]any{
			"source_path":   "openmetadata.csv",
			"source_format": "openmetadata-csv",
			"display_name":  "Revenue",
			"status":        "Approved",
			"reviewers":     []any{"alice"},
			"owners":        []any{"user:alice", "team:Finance"},
			"references":    []any{map[string]any{"name": "revenue", "url": "https://wiki.example.test/revenue"}},
		},
	}, got["Business terms.Revenue"])

	net := got["Business terms.Revenue.Net revenue"]
	assert.Equal(t, "Business terms.Revenue", net.Parent)
	assert.Equal(t, []string{"Business terms.Gross margin"}, net.RelatedTerms)
	assert.NotContains(t, net.Metadata, "related_terms", "related terms are links, not metadata")
	assert.Equal(t, "Draft", net.Metadata["status"])

	assert.Equal(t, []string{"Business terms.Revenue"}, got["Business terms.Gross margin"].RelatedTerms)
	assert.Equal(t, "Business terms.Revenue", got[`Business terms.Revenue."Rev.Recognised"`].Parent)
}

func TestOpenMetadataGlossaryName(t *testing.T) {
	dir := t.TempDir()
	header := "parent,name*,displayName,description,synonyms,relatedTerms,references,tags,reviewers,owner,glossaryStatus\n"
	p := writeFile(t, dir, "Sales glossary.csv", header+",Lead,,A possible customer.,,,,,,,Draft\n")

	terms, err := discover(t, pluginsdk.RawConfig{"path": p})
	require.NoError(t, err)
	assert.Equal(t, []string{"Sales glossary", "Sales glossary.Lead"}, names(terms), "with no parent the file names the glossary")

	terms, err = discover(t, pluginsdk.RawConfig{"path": p, "glossary": "Sales v2.1"})
	require.NoError(t, err)
	assert.Equal(t, []string{`"Sales v2.1"`, `"Sales v2.1".Lead`}, names(terms), "a glossary name with a dot is quoted as OpenMetadata does")

	p = writeFile(t, dir, "mixed.csv", header+"A.B,Lead,,x,,,,,,,\nC.D,Deal,,y,,,,,,,\n")
	_, err = discover(t, pluginsdk.RawConfig{"path": p})
	assert.ErrorContains(t, err, "mixed.csv line 3: parent \"C.D\" is in glossary C, but earlier rows are in A")

	p = writeFile(t, dir, "other.csv", header+"A.B,Lead,,x,,,,,,,\n")
	_, err = discover(t, pluginsdk.RawConfig{"path": p, "glossary": "Z"})
	assert.ErrorContains(t, err, `glossary is set to "Z", but the parent column names glossary A`)
}

func TestDataHubExport(t *testing.T) {
	terms, err := discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries/datahub.csv"})
	require.NoError(t, err)
	assert.Equal(t, []string{"Customer", "Finance"}, names(terms), "the dataset row is not a term")
	assert.Equal(t, pluginsdk.GlossaryTerm{
		Name:       "Customer",
		Definition: "A person or company that buys from us.",
		Tags:       []string{"PII", "Core"},
		Metadata: map[string]any{
			"source_path":   "datahub.csv",
			"source_format": "datahub-csv",
			"owners":        []any{"user:Alice Smith", "user:Bob Jones", "group:Data Office"},
			"domain":        "Sales",
			"datahub": map[string]any{
				"urn": "urn:li:glossaryTerm:abc",
				"url": "https://datahub.example.test/glossaryTerm/urn:li:glossaryTerm:abc",
			},
		},
	}, byName(terms)["Customer"])

	terms, err = discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries/datahub.csv", "glossary": "DataHub"})
	require.NoError(t, err)
	got := byName(terms)
	assert.Equal(t, "DataHub", got["Customer"].Parent)
	assert.Equal(t, "DataHub", got["Finance"].Parent)
	assert.Equal(t, "DataHub", got["DataHub"].Definition)
}

func TestPlainCSV(t *testing.T) {
	terms, err := discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries/nested/plain.csv"})
	require.NoError(t, err)
	assert.Equal(t, []string{"Churn rate", "Customer lifetime value", "Metrics"}, names(terms))
	assert.Equal(t, pluginsdk.GlossaryTerm{
		Name:       "Customer lifetime value",
		Definition: "Expected revenue from a customer over the whole relationship.",
		Parent:     "Metrics",
		Synonyms:   []string{"CLV", "LTV"},
		Tags:       []string{"kpi"},
		Metadata: map[string]any{
			"source_path":   "plain.csv",
			"source_format": "csv",
			"owners":        []any{"team:Growth", "carol@example.test"},
			"assets":        []any{"analytics.marts.dim_customer"},
		},
		RelatedTerms: []string{"Churn rate"},
		AssetMRNs:    []string{"mrn://asset/table/snowflake/analytics.marts.fct_clv"},
	}, byName(terms)["Customer lifetime value"], "an MRN becomes an asset link and a qualified name stays in metadata")
}

func TestPlainCSVOptions(t *testing.T) {
	dir := t.TempDir()

	t.Run("description beside definition", func(t *testing.T) {
		p := writeFile(t, dir, "a.csv", "Name,Definition,Description\nX,short,long\n")
		terms, err := discover(t, pluginsdk.RawConfig{"path": p})
		require.NoError(t, err)
		assert.Equal(t, "short", terms[0].Definition)
		assert.Equal(t, "long", terms[0].Description)
	})

	t.Run("columns and separator", func(t *testing.T) {
		p := writeFile(t, dir, "b.csv", "Business Term,Meaning,Belongs To,Also Known As\nChild,c,Top,a|b\nTop,t,,\n")
		terms, err := discover(t, pluginsdk.RawConfig{"path": p, "list_separator": "|", "columns": map[string]any{
			"name": "Business Term", "definition": "Meaning", "parent": "Belongs To", "synonyms": "Also Known As",
		}})
		require.NoError(t, err)
		got := byName(terms)
		assert.Equal(t, "Top", got["Child"].Parent)
		assert.Equal(t, []string{"a", "b"}, got["Child"].Synonyms)
		assert.Equal(t, "c", got["Child"].Definition)
	})

	t.Run("a named column that is missing", func(t *testing.T) {
		p := writeFile(t, dir, "c.csv", "name,definition\nX,y\n")
		_, err := discover(t, pluginsdk.RawConfig{"path": p, "columns": map[string]any{"name": "name", "owners": "Steward"}})
		assert.ErrorContains(t, err, `c.csv has no "Steward" column, which columns.owners names`)
	})

	t.Run("tab separated with a byte order mark", func(t *testing.T) {
		p := writeFile(t, dir, "d.tsv", "\ufeffname\tdefinition\nX\ty, with a comma\n")
		terms, err := discover(t, pluginsdk.RawConfig{"path": p})
		require.NoError(t, err)
		assert.Equal(t, "y, with a comma", terms[0].Definition)
	})

	t.Run("a term without a definition is defined by its name", func(t *testing.T) {
		p := writeFile(t, dir, "e.csv", "name\nLonely\n")
		terms, err := discover(t, pluginsdk.RawConfig{"path": p})
		require.NoError(t, err)
		assert.Equal(t, "Lonely", terms[0].Definition)
		assert.Equal(t, map[string]any{"source_path": "e.csv", "source_format": "csv"}, terms[0].Metadata)
	})

	t.Run("no name column", func(t *testing.T) {
		p := writeFile(t, dir, "f.csv", "label,definition\nX,y\n")
		_, err := discover(t, pluginsdk.RawConfig{"path": p})
		assert.ErrorContains(t, err, "f.csv has no name column")
	})
}

func TestMalformedRows(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]struct {
		content string
		want    string
	}{
		"missing field":   {"name,definition\nA,a\nB\nC,c\n", "bad.csv line 3: wrong number of fields"},
		"extra field":     {"name,definition\nA,a\nB,b,x\nC,c\n", "bad.csv line 3: wrong number of fields"},
		"bare quote":      {"name,definition\nA,a\nB,b \"x\" y\nC,c\n", "bad.csv line 3:"},
		"no name":         {"name,definition\nA,a\n,orphan\nC,c\n", "bad.csv line 3: the term has no name"},
		"own parent":      {"name,parent\nA,\nB,B\nC,\n", `bad.csv line 3: term "B" names itself as its parent`},
		"invalid MRN":     {"name,assets\nA,\nB,mrn://\nC,\n", `bad.csv line 3: asset "mrn://" is not a valid MRN`},
		"duplicate":       {"name,definition\nA,a\nC,first\nC,second\n", `bad.csv line 4: term "C" is already defined at bad.csv line 3`},
		"multiline quote": {"name,definition\n\"A\",\"one\ntwo\"\nB\nC,c\n", "bad.csv line 4: wrong number of fields"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := writeFile(t, dir, "bad.csv", tc.content)
			_, err := discover(t, pluginsdk.RawConfig{"path": p})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)

			terms, err := discover(t, pluginsdk.RawConfig{"path": p, "lenient": true})
			require.NoError(t, err, "lenient skips the row")
			got := byName(terms)
			assert.Contains(t, got, "A")
			assert.Contains(t, got, "C")
			assert.NotContains(t, got, "B")
		})
	}
}

func TestMalformedOpenMetadataRows(t *testing.T) {
	dir := t.TempDir()
	header := "parent,name*,displayName,description,synonyms,relatedTerms,references,tags,reviewers,owner,glossaryStatus\n"
	cases := map[string]struct{ row, want string }{
		"owner without a type": {",Lead,,x,,,,,,alice,\n", `line 2: owner "alice" needs a user or team prefix`},
		"odd references":       {",Lead,,x,,,a;https://a;b,,,,\n", "line 2: references must be name;URL pairs"},
		"quote in a name":      {",\"Le\"\"ad\",,x,,,,,,,\n", "holds a double quote"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := writeFile(t, dir, "om.csv", header+tc.row)
			_, err := discover(t, pluginsdk.RawConfig{"path": p})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestSKOS(t *testing.T) {
	terms, err := discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries/vocabulary.ttl"})
	require.NoError(t, err)
	assert.Equal(t, []string{"Asset", "Cash", "Finance vocabulary", "Liability"}, names(terms))
	got := byName(terms)

	assert.Equal(t, pluginsdk.GlossaryTerm{
		Name:       "Finance vocabulary",
		Definition: "Terms the finance team uses.",
		Metadata: map[string]any{
			"source_path": "vocabulary.ttl", "source_format": "skos-turtle",
			"skos": map[string]any{"iri": "https://vocab.example.test/finance/scheme"},
		},
	}, got["Finance vocabulary"])
	assert.Equal(t, "Finance vocabulary", got["Asset"].Parent, "skos:hasTopConcept places Asset under its scheme")
	assert.Equal(t, "Something of value the company owns.", got["Asset"].Definition)
	assert.Equal(t, pluginsdk.GlossaryTerm{
		Name:       "Cash",
		Definition: "Money on hand\nand in the bank.",
		Parent:     "Asset",
		Synonyms:   []string{"Cash and equivalents"},
		Metadata: map[string]any{
			"source_path": "vocabulary.ttl", "source_format": "skos-turtle",
			"skos": map[string]any{"iri": "https://vocab.example.test/finance/cash", "notation": "1000"},
		},
		RelatedTerms: []string{"Liability"},
	}, got["Cash"], "skos:narrower on Asset makes it Cash's parent, ahead of the scheme")
	assert.Equal(t, "Finance vocabulary", got["Liability"].Parent)
	assert.Equal(t, "Includes deferred revenue.", got["Liability"].Description)
	assert.Equal(t, []string{"Cash"}, got["Liability"].RelatedTerms, "skos:related goes both ways")

	terms, err = discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries/vocabulary.ttl", "language": "fr"})
	require.NoError(t, err)
	got = byName(terms)
	assert.Contains(t, got, "Actif")
	assert.Equal(t, []string{"Liquidités"}, got["Cash"].Synonyms)
	assert.Equal(t, "Actif", got["Cash"].Parent)
}

func TestSKOSEdgeCases(t *testing.T) {
	dir := t.TempDir()
	prefix := "@prefix skos: <http://www.w3.org/2004/02/skos/core#> .\n@prefix ex: <https://ex.test/> .\n"

	t.Run("polyhierarchy keeps the other parents", func(t *testing.T) {
		p := writeFile(t, dir, "poly.ttl", prefix+`
ex:a a skos:Concept ; skos:prefLabel "A" .
ex:b a skos:Concept ; skos:prefLabel "B" .
ex:c a skos:Concept ; skos:prefLabel "C" ; skos:broader ex:b, ex:a, ex:outside .
`)
		terms, err := discover(t, pluginsdk.RawConfig{"path": p})
		require.NoError(t, err)
		c := byName(terms)["C"]
		assert.Equal(t, "A", c.Parent, "the first broader by IRI")
		assert.Equal(t, map[string]any{"iri": "https://ex.test/c", "broader": []any{"A", "B"}}, c.Metadata["skos"])
	})

	t.Run("duplicate labels", func(t *testing.T) {
		p := writeFile(t, dir, "dup.ttl", prefix+`
ex:a a skos:Concept ; skos:prefLabel "Same" .

ex:b a skos:Concept ; skos:prefLabel "Same" .
`)
		_, err := discover(t, pluginsdk.RawConfig{"path": p})
		assert.ErrorContains(t, err, `dup.ttl line 6: concepts https://ex.test/b and https://ex.test/a (line 4) share the label "Same"`)
		terms, err := discover(t, pluginsdk.RawConfig{"path": p, "lenient": true})
		require.NoError(t, err)
		assert.Equal(t, "https://ex.test/a", terms[0].Metadata["skos"].(map[string]any)["iri"])
	})

	t.Run("label from the IRI", func(t *testing.T) {
		p := writeFile(t, dir, "iri.nt", `<https://ex.test/terms#Invoice> <http://www.w3.org/1999/02/22-rdf-syntax-ns#type> <http://www.w3.org/2004/02/skos/core#Concept> .
`)
		terms, err := discover(t, pluginsdk.RawConfig{"path": p})
		require.NoError(t, err)
		assert.Equal(t, []string{"Invoice"}, names(terms))
	})

	t.Run("syntax error with its line", func(t *testing.T) {
		p := writeFile(t, dir, "broken.ttl", prefix+"ex:a a skos:Concept ;\n  skos:prefLabel \"A\" \n ex:b .\n")
		_, err := discover(t, pluginsdk.RawConfig{"path": p, "lenient": true})
		assert.ErrorContains(t, err, "broken.ttl: line 5: expected '.'")
	})

	t.Run("no concepts", func(t *testing.T) {
		p := writeFile(t, dir, "empty.ttl", prefix)
		_, err := discover(t, pluginsdk.RawConfig{"path": p})
		assert.ErrorContains(t, err, "empty.ttl holds no SKOS concepts")
	})
}

func TestFolder(t *testing.T) {
	terms, err := discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries"})
	require.NoError(t, err)
	got := byName(terms)
	assert.Len(t, terms, 5+2+3+4, "every format, nested folders too, and nothing from hidden folders or other files")
	assert.Equal(t, "nested/plain.csv", got["Metrics"].Metadata["source_path"])

	terms, err = discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries", "include": []any{"**/*.ttl"}})
	require.NoError(t, err)
	assert.Len(t, terms, 4)

	terms, err = discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries", "exclude": []any{"nested/**", "*.ttl"}})
	require.NoError(t, err)
	assert.Len(t, terms, 7)

	_, err = discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries", "include": []any{"*.json"}})
	assert.ErrorContains(t, err, "no glossary files under testdata/glossaries match include *.json")
}

func TestDuplicateAcrossFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.csv", "name,definition\nShared,one\n")
	writeFile(t, dir, "b.csv", "name,definition\nShared,two\n")
	_, err := discover(t, pluginsdk.RawConfig{"path": dir})
	assert.ErrorContains(t, err, `b.csv line 2: term "Shared" is already defined at a.csv line 2`)
}

func TestFormatSetting(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "export.txt", "name,definition\nX,y\n")
	_, err := discover(t, pluginsdk.RawConfig{"path": p})
	assert.ErrorContains(t, err, "cannot tell how to read export.txt from its extension; set format to csv or skos")
	terms, err := discover(t, pluginsdk.RawConfig{"path": p, "format": "csv"})
	require.NoError(t, err)
	assert.Equal(t, []string{"X"}, names(terms))
}

func TestURL(t *testing.T) {
	csvBody, err := os.ReadFile("testdata/glossaries/nested/plain.csv")
	require.NoError(t, err)
	ttlBody, err := os.ReadFile("testdata/glossaries/vocabulary.ttl")
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.HandleFunc("/glossary.csv", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(csvBody) })
	mux.HandleFunc("/vocab", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/turtle; charset=utf-8")
		_, _ = w.Write(ttlBody)
	})
	mux.HandleFunc("/moved.csv", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/glossary.csv", http.StatusFound)
	})
	mux.HandleFunc("/away.csv", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://elsewhere.example.test/glossary.csv", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	terms, err := discover(t, pluginsdk.RawConfig{"path": srv.URL + "/glossary.csv?token=secret"})
	require.NoError(t, err)
	assert.Len(t, terms, 3)
	assert.Equal(t, srv.URL+"/glossary.csv", terms[0].Metadata["source_path"], "the query string is left out")

	terms, err = discover(t, pluginsdk.RawConfig{"path": srv.URL + "/vocab"})
	require.NoError(t, err)
	assert.Len(t, terms, 4, "the content type gives the format")

	terms, err = discover(t, pluginsdk.RawConfig{"path": srv.URL + "/moved.csv"})
	require.NoError(t, err)
	assert.Len(t, terms, 3)

	_, err = discover(t, pluginsdk.RawConfig{"path": srv.URL + "/away.csv"})
	assert.ErrorContains(t, err, "refusing a redirect")

	_, err = discover(t, pluginsdk.RawConfig{"path": srv.URL + "/missing.csv"})
	assert.ErrorContains(t, err, "HTTP 404")

	_, err = discover(t, pluginsdk.RawConfig{"path": srv.URL + "/glossary.csv", "max_file_bytes": 10})
	assert.ErrorContains(t, err, "is larger than max_file_bytes")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	cases := map[string]struct {
		raw  pluginsdk.RawConfig
		want string
	}{
		"no path":         {pluginsdk.RawConfig{}, "set path"},
		"missing path":    {pluginsdk.RawConfig{"path": "testdata/nope"}, "testdata/nope"},
		"bad format":      {pluginsdk.RawConfig{"path": "testdata/glossaries", "format": "xlsx"}, "format must be one of"},
		"bad glob":        {pluginsdk.RawConfig{"path": "testdata/glossaries", "include": []any{"[a"}}, "not a valid glob"},
		"bad size":        {pluginsdk.RawConfig{"path": "testdata/glossaries", "max_file_bytes": -1}, "max_file_bytes"},
		"columns no name": {pluginsdk.RawConfig{"path": "testdata/glossaries", "columns": map[string]any{"definition": "x"}}, "columns.name"},
		"bad URL":         {pluginsdk.RawConfig{"path": "https://"}, "not a valid URL"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := s.Validate(tc.raw)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
	_, err := s.Validate(pluginsdk.RawConfig{"path": "testdata/glossaries"})
	assert.NoError(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"path": "https://example.test/glossary.csv"})
	assert.NoError(t, err, "a URL is not fetched to validate")
}

func TestIdempotent(t *testing.T) {
	first, err := discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries"})
	require.NoError(t, err)
	second, err := discover(t, pluginsdk.RawConfig{"path": "testdata/glossaries"})
	require.NoError(t, err)
	assert.Equal(t, first, second)
}

func TestMetaDescribesEveryField(t *testing.T) {
	meta := Meta()
	assert.Equal(t, ">=0.15.0", meta.MarmotVersion)
	for _, f := range meta.ConfigSpec {
		assert.NotEmpty(t, f.Description, f.Name)
	}
}
