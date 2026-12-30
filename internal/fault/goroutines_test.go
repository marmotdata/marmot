package fault

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// excuse says why a goroutine needs no guard, on its line or the one above.
var excuse = regexp.MustCompile(`^// Unguarded: \w`)

// harmless are what a goroutine may call outside a guard: packages whose functions wait, compare or write words, and the names of what waits, stops or counts and of the language's own.
var harmless = struct{ packages, names []string }{
	strings.Fields("cmp context errors fmt log rand slices strings time"),
	strings.Fields("Abs Add After AfterFunc Before CloseChan Done Err Go Load Lock RLock RUnlock Reset Round RowsAffected Sleep Stop Store Sub Unlock Wait append cancel close delete len make max min string stop"),
}

func isHarmless(f ast.Expr) bool {
	if slices.Contains(harmless.names, name(f)) {
		return true
	}
	// The package comes first in a chain too, as in log.Warn().Err(err).Msg("…")
	for {
		s, ok := f.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if slices.Contains(harmless.packages, name(s.X)) {
			return true
		}
		c, ok := s.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		f = c.Fun
	}
}

func name(f ast.Expr) string {
	switch f := f.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

func isGuard(c *ast.CallExpr) bool {
	s, ok := c.Fun.(*ast.SelectorExpr)
	return ok && (name(s.X) == "fault" || name(s.X) == "faults") && (s.Sel.Name == "Caught" || s.Sel.Name == "Try")
}

// goroutines looks through one package. It knows functions by their name alone, so of several with one name all must end their panics.
type goroutines struct {
	bodies map[string][]*ast.BlockStmt
	// ends has the answer for each body looked at, false while it is looked for.
	ends map[*ast.BlockStmt]bool
	// breaks is the last call found outside a guard.
	breaks ast.Expr
}

// runs reports whether what is called ends its own panics: it is of this package, or written on the spot, and each call in it is harmless, does so itself or comes after a deferred Caught.
func (g *goroutines) runs(f ast.Expr) bool {
	bodies := g.bodies[name(f)]
	if lit, ok := f.(*ast.FuncLit); ok {
		bodies = []*ast.BlockStmt{lit.Body}
	}
	if len(bodies) == 0 {
		g.breaks = f
	}
	return len(bodies) > 0 && !slices.ContainsFunc(bodies, func(b *ast.BlockStmt) bool { return !g.contained(b) })
}

func (g *goroutines) contained(body *ast.BlockStmt) bool {
	if known, ok := g.ends[body]; ok {
		return known
	}
	g.ends[body] = false
	for _, s := range body.List {
		if d, ok := s.(*ast.DeferStmt); ok && isGuard(d.Call) {
			break
		}
		safe := true
		ast.Inspect(s, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.GoStmt, *ast.FuncLit:
				return false
			case *ast.CallExpr:
				if isGuard(n) {
					return false
				}
				safe = safe && (isHarmless(n.Fun) || g.runs(n.Fun))
			}
			return safe
		})
		if !safe {
			return false
		}
	}
	g.ends[body] = true
	return true
}

// unguarded returns where the files of one package start a goroutine whose panic would end the server.
func unguarded(fset *token.FileSet, files []*ast.File) (found []string) {
	g := &goroutines{bodies: map[string][]*ast.BlockStmt{}, ends: map[*ast.BlockStmt]bool{}}
	excused := map[string]bool{}
	at := func(p token.Pos, below int) string {
		where := fset.Position(p)
		return fmt.Sprintf("%s:%d", where.Filename, where.Line+below)
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Body != nil {
					g.bodies[n.Name.Name] = append(g.bodies[n.Name.Name], n.Body)
				}
			case *ast.AssignStmt:
				for i, r := range n.Rhs {
					if fn, ok := r.(*ast.FuncLit); ok {
						g.bodies[name(n.Lhs[i])] = append(g.bodies[name(n.Lhs[i])], fn.Body)
					}
				}
			}
			return true
		})
		for _, group := range f.Comments {
			for _, c := range group.List {
				if excuse.MatchString(c.Text) {
					excused[at(c.Pos(), 0)], excused[at(c.Pos(), 1)] = true, true
				}
			}
		}
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			var run ast.Expr
			switch n := n.(type) {
			case *ast.GoStmt:
				run = n.Call.Fun
			case *ast.CallExpr:
				if name(n.Fun) == "Go" && len(n.Args) == 1 || name(n.Fun) == "AfterFunc" && len(n.Args) == 2 {
					run = n.Args[len(n.Args)-1]
				}
			}
			if run != nil && !isHarmless(run) && !excused[at(n.Pos(), 0)] && !g.runs(run) {
				found = append(found, fmt.Sprintf("%s: %s at %s", at(n.Pos(), 0), types.ExprString(g.breaks), at(g.breaks.Pos(), 0)))
			}
			return true
		})
	}
	return found
}

// R-GO-4: every goroutine that Marmot starts ends its own panics.
func TestEveryGoroutineEndsItsOwnPanics(t *testing.T) {
	fset, packages := token.NewFileSet(), map[string][]*ast.File{}
	require.NoError(t, filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Neither is part of the server
		if d.IsDir() && (d.Name() == "testdata" || d.Name() == "pgtest") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
		packages[filepath.Dir(path)] = append(packages[filepath.Dir(path)], f)
		return err
	}))
	require.Greater(t, len(packages), 50)
	for _, files := range packages {
		for _, place := range unguarded(fset, files) {
			t.Errorf("A panic in the goroutine at %s would end the server. Begin the goroutine with defer fault.Caught(…), or say on the line above why it can't break: // Unguarded: …", place)
		}
	}
}

func TestUnguardedGoroutinesAreFound(t *testing.T) {
	for body, found := range map[string]bool{
		`go func() { db.Query() }()`:                                             true,
		`go func() { defer fault.Caught(nil, ""); db.Query() }()`:                false,
		`go func() { db.Query(); defer fault.Caught(nil, "") }()`:                true,
		`go func() { fault.Try(nil, "", f); log.Warn().Err(err).Msg("") }()`:     false,
		`go func() { for range tick.C { fault.Try(nil, "", f); db.Query() } }()`: true,
		`go guarded()`:                                            false,
		`go s.open()`:                                             true,
		`go func() { for { guarded() } }()`:                       false,
		`go func() { for { s.open() } }()`:                        true,
		`go other.Run()`:                                          true,
		`wg.Go(func() { db.Query() })`:                            true,
		`wg.Go(guarded)`:                                          false,
		`time.AfterFunc(wait, s.open)`:                            true,
		`go func() { defer close(done); wg.Wait() }()`:            false,
		`flush := func() { db.Query() }; go func() { flush() }()`: true,
		"// Unguarded: it is the last thing done\ngo s.open()":    false,
		"// Unguarded:\ngo s.open()":                              true,
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "a.go", "package a\nfunc guarded() { defer fault.Caught(nil, \"\"); db.Query() }\nfunc (s S) open() { db.Query() }\nfunc start() {\n"+body+"\n}", parser.ParseComments)
		require.NoError(t, err, body)
		assert.Equal(t, found, len(unguarded(fset, []*ast.File{f})) > 0, body)
	}
}
