package assistant

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/consolepages"
)

// The page list is kept by hand so the server never reads the web build; this keeps it in step with the routes folder.
func TestPagePatternsMatchRoutes(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web", "marmot", "src", "routes")
	left := map[string]bool{"/confirm": true, "/invite/[token]": true, "/login": true, "/setup": true, "/p": true}
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (d.Name() != "+page.svelte" && d.Name() != "+page.ts") {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		var segs []string
		for _, s := range strings.Split(filepath.ToSlash(rel), "/") {
			// A (group) folder is not part of the URL
			if s == "." || (strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")")) {
				continue
			}
			segs = append(segs, s)
		}
		found["/"+strings.Join(segs, "/")] = true
		return nil
	})
	if err != nil {
		t.Fatalf("reading the routes: %v", err)
	}
	for p := range found {
		if !left[p] && !slices.Contains(pagePatterns, p) {
			t.Errorf("the routes have %s, which pagePatterns lacks", p)
		}
	}
	for _, p := range pagePatterns {
		if !found[p] {
			t.Errorf("pagePatterns has %s, which is not a page in the routes", p)
		}
		if left[p] {
			t.Errorf("pagePatterns has %s, which is left out on purpose", p)
		}
	}
}

func TestPagesAreWholeRoutes(t *testing.T) {
	for p, want := range map[string]string{
		"/": "/",
		consolepages.Pipelines + "/66f51745-c0f2-4579-a873-b53f4e8f975b": consolepages.Pipelines + "/66f51745-c0f2-4579-a873-b53f4e8f975b",
		"/pipelines/new?plugin=kafka":                                    "/pipelines/new?plugin=kafka",
		"/pipelines/66f51745-c0f2-4579-a873-b53f4e8f975b/edit":           "/pipelines/66f51745-c0f2-4579-a873-b53f4e8f975b/edit",
		"/glossary":    "/glossary",
		"/glossary/g1": "/glossary/g1",
		"/discover/table/duckdb/customers.main.customers": "/discover/table/duckdb/customers.main.customers",
		"/settings/roles/r1#permissions":                  "/settings/roles/r1#permissions",
		// A pipeline's page is under the page that lists them, whatever its section is called
		"/plugins": consolepages.Pipelines,
		"/plugins/66f51745-c0f2-4579-a873-b53f4e8f975b":            consolepages.Pipelines + "/66f51745-c0f2-4579-a873-b53f4e8f975b",
		"/pipelines/66f51745-c0f2-4579-a873-b53f4e8f975b":          consolepages.Pipelines + "/66f51745-c0f2-4579-a873-b53f4e8f975b",
		"/pipelines/66f51745-c0f2-4579-a873-b53f4e8f975b?tab=runs": consolepages.Pipelines + "/66f51745-c0f2-4579-a873-b53f4e8f975b?tab=runs",
		// An asset's page is on Discover
		"/assets/mrn://asset/table/duckdb/customers.main.customers":       "/discover/table/duckdb/customers.main.customers",
		"/assets/asset/table/duckdb/customers.main.customers":             "/discover/table/duckdb/customers.main.customers",
		"/assets/mrn%3A%2F%2Fasset%2Ftable%2Fpostgres%40eu%2Fshop.orders": "/discover/table/postgres@eu/shop.orders",
		// A page under another part of the app, named by its own name
		"/settings/api-keys":       "/account/api-keys",
		"/settings/api-keys?new=1": "/account/api-keys?new=1",
		"/account/members":         "/settings/members",
		// Not pages
		"/settings/nowhere":   "",
		"/pipelines/abc":      "",
		"/pipelines":          "",
		"/assets/orders":      "",
		"/assets":             "",
		"/tasks/t1/runs":      "",
		"/discover/table/pg":  "",
		"/plugins/p1/extra":   "",
		"/login":              "",
		"/invite/abc":         "",
		"/nowhere":            "",
		"/settings/teams/t1/": "/settings/teams/t1/",
	} {
		got, ok := cleanPath(p)
		if want == "" {
			if ok {
				t.Errorf("%s is not a page, got %s", p, got)
			}
			continue
		}
		if !ok || got != want {
			t.Errorf("%s: got %q (%v), want %s", p, got, ok, want)
		}
	}
}

func TestReplyLinksAreRewrittenOrDropped(t *testing.T) {
	in := "One failed. [View pipeline](/pipelines/66f51745-c0f2-4579-a873-b53f4e8f975b), [orders](/assets/mrn://asset/table/postgres/orders), [made up](/pipelines/abc) and [runs](" + consolepages.Pipelines + ")."
	want := "One failed. [View pipeline](" + consolepages.Pipelines + "/66f51745-c0f2-4579-a873-b53f4e8f975b), [orders](/discover/table/postgres/orders), made up and [runs](" + consolepages.Pipelines + ")."
	if got := sanitize(in); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

func TestAPageWithoutALabelIsCalledByItsName(t *testing.T) {
	tr := &transport{token: "t", api: readsAPI{
		"/api/v1/glossary/g1":            `{"id":"g1","name":"Hardiness zone"}`,
		"/api/v1/ingestion/schedules/s1": `{"id":"s1","name":"Nursery nightly"}`,
	}}
	for page, want := range map[string]string{
		"/":                                   "Home",
		"/settings/models":                    "Models",
		"/settings/chat":                      "Chat",
		"/discover?types=Table":               "Discover",
		"/pipelines/new?plugin=kafka":         "New pipeline",
		consolepages.Pipelines:                "Plugins",
		consolepages.Pipelines + "/s1":        "Nursery nightly",
		"/glossary/g1#links":                  "Hardiness zone",
		"/glossary/hidden":                    "Open page",
		"/discover/table/postgres/shop%20one": "shop one",
		"/agents/k1/edit":                     "Open page",
	} {
		if got := pageLabel(t.Context(), tr, page); got != want {
			t.Errorf("%s is called %q, want %q", page, got, want)
		}
	}
	for page := range pageNames {
		if !knownPage(page) {
			t.Errorf("%s has a name and is no page", page)
		}
	}
}
