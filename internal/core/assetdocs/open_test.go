package assetdocs

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// heldBack are the plugins that store documents and are not open, with what each would have to know to be.
var heldBack = map[string]string{
	"airtable":     "who may see each base, or a token of its own for the bases chosen",
	"alation":      "which data sources, folders and documents are limited to some people",
	"azuredevops":  "which repositories and wikis carry permissions narrower than their project",
	"bookstack":    "which books, chapters and pages override the permissions of their role",
	"box":          "that it signs in as the app's service account and not with a person's token, and which folders below a shared one are for fewer people",
	"clickup":      "which spaces, folders and lists are private",
	"coda":         "whom each doc is shared with",
	"figma":        "which projects and files are for invited people only",
	"gitbook":      "to leave a space out, rather than warn, when GitBook doesn't say who may open it",
	"gitlab":       "which projects show their issues, merge requests or code to members only",
	"guru":         "which collections and folders are for some groups only",
	"intercom":     "to leave articles out, rather than warn, when Intercom names no audience",
	"mediawiki":    "which pages and namespaces an extension limits",
	"notion":       "that its token is an integration's, which sees only what was shared with it, and not a personal one, which sees what its owner does",
	"productboard": "who may see each product",
	"salesforce":   "which articles, reports and folders are limited by visibility or sharing rules",
	"sharepoint":   "which pages, files and folders have permissions of their own",
	"vanta":        "which controls and tests only some roles may see",
	"wikijs":       "which paths the page rules of its groups close",
}

// A new plugin that stores documents is decided on here before its texts reach a model.
func TestEveryPluginThatStoresDocumentsIsOpenOrHeldBack(t *testing.T) {
	files, err := filepath.Glob("../../../plugins/*/*/*.go")
	require.NoError(t, err)
	stores := regexp.MustCompile(`pluginsdk\.Documentation\{`)
	found := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		if stores.Match(src) {
			found[strings.Split(filepath.ToSlash(f), "/")[4]] = true
		}
	}
	require.NotEmpty(t, found)
	for plugin := range found {
		assert.NotEqual(t, slices.Contains(openPlugins, plugin), heldBack[plugin] != "", "%s is either open or held back", plugin)
		assert.Equal(t, slices.Contains(openPlugins, plugin), Open("run:nightly/"+plugin+"|"+plugin))
	}
	for plugin := range heldBack {
		assert.True(t, found[plugin], "%s stores documents", plugin)
	}
}

func TestAPluginIsToldFromASourceAsTheDatabaseTellsIt(t *testing.T) {
	db := pgtest.TempDB(t)
	for source, want := range map[string]struct {
		plugin, name string
		open         bool
	}{
		"run:nightly/atlassian|confluence": {"atlassian", "confluence", true},
		"run:team/nightly/GitHub|github":   {"github", "github", true},
		"run:nightly/notion|notion":        {"notion", "notion", false},
		"run:nightly/alice:github|github":  {"alice:github", "github", false},
		"run:x/github|y/notion|notion":     {"?", "notion", false},
		"run:nightly":                      {"?", "run:nightly", false},
		"run:nightly/github|":              {"github", "", true},
		"dbt":                              {"", "dbt", true},
		"team wiki | draft":                {"", "team wiki | draft", true},
		"RUN:nightly/notion|notion":        {"", "RUN:nightly/notion|notion", true},
		"run:a\nb/github|github":           {"github", "github", true},
		"run:nightly/github\n|github":      {"github\n", "github", false},
		"run:nightly/github|github\n":      {"github", "github\n", true},
	} {
		assert.Equal(t, want.plugin, Plugin(source), source)
		assert.Equal(t, want.name, Name(source), source)
		assert.Equal(t, want.open, Open(source), source)
		var stored string
		var open bool
		require.NoError(t, db.QueryRow(t.Context(), `SELECT document_plugin($1), `+strings.Replace(OpenSQL, "plugins", "ARRAY[document_plugin($1)]", 1), source).Scan(&stored, &open))
		assert.Equal(t, want.plugin, stored, source)
		assert.Equal(t, want.open, open, source)
	}
}
