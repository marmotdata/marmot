package marmotdocs

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Whatever people call it, what Marmot works out by itself is found by it, also before the bundle holds the page.
func TestWhatMarmotWorksOutIsFoundByAnyNameForIt(t *testing.T) {
	const name = "what-marmot-works-out"
	docs, err := Bundled()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(docs.index, name) {
		raw, err := os.ReadFile("../../../web/docs/docs/" + name + ".md")
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?s)^---\ntitle: ([^\n]+)\ndescription: ([^\n]+)\n---\n+# [^\n]+\n(.*)$`).FindStringSubmatch(string(raw))
		if m == nil {
			t.Fatal("the page has no title, description and text")
		}
		// Where the site lists it, since a section has a weight of its own
		const before = "Catalog your first data source"
		index := strings.Replace(string(indexFile), "- ["+before+"]", "- ["+m[1]+"]("+Site+"/docs/next/"+name+"): "+m[2]+"\n- ["+before+"]", 1)
		full := strings.Replace(string(fullFile), "---\n\n## "+before+"\n", "---\n\n## "+m[1]+"\n"+m[3]+"\n---\n\n## "+before+"\n", 1)
		if docs, err = Parse([]byte(index), []byte(full)); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		"ontology", "are you building my ontology", "what have you learned", "do you learn by yourself", "knowledge graph", "semantic layer", "what are you doing in the background",
		"undeclared joins", "which tables belong together", "what did you work out",
	} {
		most := 1
		if q == "knowledge graph" {
			// After the page about knowledge
			most = 2
		}
		hits := docs.Search(q, most)
		if !slices.ContainsFunc(hits, func(h Hit) bool { return strings.Contains(h.URL, name) }) {
			t.Errorf("%q finds %+v first", q, hits)
		}
	}
}
