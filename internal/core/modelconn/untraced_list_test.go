package modelconn

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The lines a person reads before they let every model have what Marmot cannot trace.
const (
	linePrograms = "assistant_tools_allow_results"
	lineThread   = "assistant_tools_allow_thread"
	lineOther    = "assistant_tools_allow_other"
	lineAddress  = "assistant_tools_allow_text"
	// judges is a place that hands on or decides on what one of the others labelled, and brings in no text of its own.
	judges = ""
)

// untracedText is one text a place labels: the line that tells people of it, and what goes out with it, for whoever reads this to hold against the words of that line.
type untracedText struct{ line, sample string }

// untracedPlaces is every place that calls text untraced, by file and function, with one text for each time the function does so.
var untracedPlaces = map[string][]untracedText{
	"core/assistant/extratools.go decideExtra": {
		{judges, "An error, with no text beside it"},
		{judges, "An error, with no text beside it"},
		{judges, "An error, with no text beside it"},
	},
	"core/assistant/origins.go apiOrigin": {
		{lineOther, "A file or another answer of the API that is not JSON"},
		{linePrograms, "What a database said of a query in the query history"},
		{linePrograms, "A run's job name and error, a webhook's last error, what a plugin said an agent's change would do"},
	},
	"core/assistant/origins.go catalogOrigin": {
		{lineOther, "The answer of a tool over the catalog that nobody has said the origin of"},
	},
	"core/assistant/origins.go docsOrigin": {
		{lineOther, "A page of documentation that does not say which asset it is about"},
	},
	"core/assistant/origins.go fetchOrigin": {
		{lineOther, "Something fetched that cannot be read"},
		{lineOther, "Something fetched of a kind that nobody has said the origin of"},
	},
	"core/assistant/origins.go held": {
		{judges, "The class of what another place labelled"},
	},
	"core/assistant/origins.go titleOrigin": {
		{linePrograms, "Restart payments-api, as a plugin put it"},
	},
	"core/assistant/origins.go var": {
		{judges, "The name the places above use"},
		{judges, "The same"},
		{linePrograms, "Lines of a log that a pipeline's tool found"},
	},
	"core/assistant/prompt.go from": {
		{lineOther, "The page someone asks from, such as a pipeline run's, or a forwarded message they reply to"},
		{lineThread, "Deploy finished, posted by a bot"},
		{lineThread, "The same, beside an agent's report"},
	},
	"core/assistant/records.go ownWords": {
		{linePrograms, "The name, namespace and error of a job that ran, whether or not it succeeded, and the steps of an agent's run"},
	},
	"core/assistant/service.go execute": {
		{lineOther, "The answer to a change whose operation Marmot no longer has"},
	},
	"core/datapage/link.go said": {
		{lineOther, "A result on a page whose column was renamed since"},
	},
	"core/datapage/link.go var": {
		{lineOther, "A result on a page whose query never ran"},
	},
	"core/sensitivity/card.go card": {
		{lineOther, "What was read of an asset that has left the catalog"},
	},
	"core/sensitivity/classify.go Classify": {
		{lineAddress, "Ask ada@example.com"},
	},
	"core/sensitivity/classify.go classify": {
		{lineOther, "Text nobody has labelled"},
	},
	"core/sensitivity/classify.go knowledge": {
		{lineOther, "A document that does not say which entry it is"},
		{lineOther, "A document that has left the catalog"},
	},
	"core/sensitivity/classify.go record": {
		{lineOther, "A record without the names of its fields"},
	},
	"core/sensitivity/classify.go rows": {
		{lineOther, "Rows of a query whose tables cannot be told"},
		{lineOther, "Rows of a table that is not in the catalog"},
		{lineOther, "Rows of a table whose columns are not in the catalog"},
	},
	"core/tasks/agent/agent.go call": {
		{lineOther, "The answer to an agent's call that nobody has said the origin of"},
	},
	"core/tasks/agent/agent.go pipelineRuns": {
		{linePrograms, "Pipeline runs with the error of one that failed"},
	},
	"core/tasks/agent/gate.go Untraced": {
		{judges, "What the places below call"},
	},
	"core/tasks/agent/gate.go WhyFailed": {
		{linePrograms, "Why a plugin's tool did not do what it was asked"},
	},
	"core/tasks/agent/tools.go alertContext": {
		{linePrograms, "The facts of an alert"},
		{linePrograms, "The message and labels of an alert"},
	},
	"core/tasks/agent/tools.go observe": {
		{linePrograms, "Lines of a log that a tool found for an agent"},
	},
	"core/tasks/agent/tools.go tellOf": {
		{linePrograms, "What a plugin said a change would do and did"},
	},
	"core/tasks/agent/tools.go webhookContext": {
		{linePrograms, "The body of a request to a webhook"},
	},
	"core/tasks/backend.go Query": {
		{linePrograms, "Why a database would not run a query"},
	},
	"core/tasks/draft_store.go completeDraft": {
		{judges, "Asks whether a model may have it"},
	},
	"core/tasks/runner.go execute": {
		{judges, "Asks whether a model may have it"},
		{linePrograms, "The result of an agent's run, in a plugin's words about its change"},
	},
	"core/tasks/runner.go triggerFrom": {
		{linePrograms, "Why the pipeline failed that started an agent"},
	},
}

// Allowing what cannot be traced lets through what each of these places labels, so a new one fails here until the list people confirm says so too.
func TestTheListPeopleConfirmNamesAllThatIsLetThrough(t *testing.T) {
	const root = "../.."
	found := map[string]int{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(filepath.Dir(path), "test") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(root, path)
		for _, decl := range file.Decls {
			in := "var"
			if f, ok := decl.(*ast.FuncDecl); ok {
				in = f.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if labelsUntraced(n) {
					found[filepath.ToSlash(name)+" "+in]++
				}
				return true
			})
		}
		return nil
	})
	require.NoError(t, err)

	words, shown := map[string]any{}, ""
	raw, err := os.ReadFile("../../../web/marmot/messages/en.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &words))
	raw, err = os.ReadFile("../../../web/marmot/src/components/assistant/ToolResultsNotice.svelte")
	require.NoError(t, err)
	shown = string(raw)

	want := map[string]int{}
	for place, texts := range untracedPlaces {
		want[place] = len(texts)
		for _, text := range texts {
			assert.NotEmpty(t, text.sample, place)
			if text.line != judges {
				assert.NotEmpty(t, words[text.line], text.line)
				assert.Contains(t, shown, "<li>{m."+text.line+"()}</li>", place)
			}
		}
	}
	assert.Equal(t, want, found, "say in the list people confirm what a new place lets through, then add it to untracedPlaces")
}

// labelsUntraced reports whether n makes an origin or a state that counts as untraced, or uses a name for one.
func labelsUntraced(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.CallExpr:
		return named(n.Fun) == "Untraced"
	case *ast.Ident:
		return n.Name == "untracedOrigin"
	case *ast.CompositeLit:
		switch named(n.Type) {
		case "Origin":
			kind := field(n, "Kind")
			return kind == nil || named(kind) == "Untraced"
		case "Held":
			return named(field(n, "Class")) == "UntracedText"
		case "Piece", "Result":
			// Text nobody labelled counts as untraced
			return selected(n.Type) == "modelconn" && len(n.Elts) > 0 && field(n, "From") == nil
		}
	}
	return false
}

func named(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

func selected(e ast.Expr) string {
	if s, ok := e.(*ast.SelectorExpr); ok {
		return named(s.X)
	}
	return ""
}

func field(lit *ast.CompositeLit, name string) ast.Expr {
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok && named(kv.Key) == name {
			return kv.Value
		}
	}
	return nil
}
