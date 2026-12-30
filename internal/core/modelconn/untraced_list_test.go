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
	lineQueries  = "assistant_tools_allow_queries"
	lineAddress  = "assistant_tools_allow_text"
	// judges is a place that hands on or decides on what one of the others labelled, and brings in no text of its own.
	judges = ""
)

// untracedPlaces is every place that calls text untraced, by file and function, with the line that tells people of it, once for each time the function does so.
var untracedPlaces = map[string][]string{
	"core/assistant/extratools.go decideExtra": {linePrograms, linePrograms, linePrograms},
	"core/assistant/origins.go apiOrigin":      {linePrograms, linePrograms, linePrograms},
	"core/assistant/origins.go catalogOrigin":  {linePrograms},
	"core/assistant/origins.go docsOrigin":     {lineQueries},
	"core/assistant/origins.go fetchOrigin":    {lineQueries, lineQueries},
	"core/assistant/origins.go held":           {judges},
	"core/assistant/origins.go titleOrigin":    {linePrograms},
	"core/assistant/origins.go var":            {judges, linePrograms, linePrograms},
	"core/assistant/prompt.go from":            {lineQueries, lineThread, lineThread},
	"core/assistant/records.go ownWords":       {linePrograms},
	"core/assistant/service.go execute":        {linePrograms},
	"core/datapage/link.go said":               {lineQueries},
	"core/datapage/link.go var":                {lineQueries},
	"core/sensitivity/card.go card":            {lineQueries},
	"core/sensitivity/classify.go Classify":    {lineAddress},
	"core/sensitivity/classify.go classify":    {judges},
	"core/sensitivity/classify.go knowledge":   {lineQueries, lineQueries},
	"core/sensitivity/classify.go record":      {linePrograms},
	"core/sensitivity/classify.go rows":        {lineQueries, lineQueries, lineQueries},
	"core/tasks/agent/agent.go call":           {linePrograms},
	"core/tasks/agent/agent.go pipelineRuns":   {linePrograms},
	"core/tasks/agent/gate.go Untraced":        {judges},
	"core/tasks/agent/gate.go WhyFailed":       {linePrograms},
	"core/tasks/agent/tools.go alertContext":   {linePrograms, linePrograms},
	"core/tasks/agent/tools.go observe":        {linePrograms},
	"core/tasks/agent/tools.go tellOf":         {linePrograms},
	"core/tasks/agent/tools.go webhookContext": {linePrograms},
	"core/tasks/backend.go Query":              {linePrograms},
	"core/tasks/draft_store.go completeDraft":  {judges},
	"core/tasks/runner.go execute":             {judges, linePrograms},
	"core/tasks/runner.go triggerFrom":         {linePrograms},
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
	for place, lines := range untracedPlaces {
		want[place] = len(lines)
		for _, line := range lines {
			if line != judges {
				assert.NotEmpty(t, words[line], line)
				assert.Contains(t, shown, "<li>{m."+line+"()}</li>", place)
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
