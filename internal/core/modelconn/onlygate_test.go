package modelconn

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	thisModule = "github.com/marmotdata/marmot"
	llmPackage = thisModule + "/internal/core/llm"
	forTests   = thisModule + "/internal/core/modelconn/modelconntest"
)

// mayCallModels are the packages that may reach a model without the gate, each with why.
var mayCallModels = map[string]string{
	llmPackage:                              "it is the clients of the models",
	llmPackage + "/llmtest":                 "it is the models of tests, which reach nothing",
	thisModule + "/internal/core/modelconn": "it is the gate",
	forTests:                                "it is the gate of tests, which only they may use",
	thisModule + "/internal/evals/spend":    "it counts what an eval costs around a model it is given, and is in no server",
}

// modelSDKs are the clients the providers publish.
var modelSDKs = []string{"github.com/anthropics/anthropic-sdk-go", "github.com/openai/openai-go"}

// modelPaths are where the providers take a conversation, which a package that reaches one over plain HTTP has to name.
var modelPaths = []string{"/chat/completions", "/v1/messages"}

type listed struct {
	ImportPath, Export, Dir string
	GoFiles                 []string
	ImportMap               map[string]string
	Imports, Deps           []string
}

// Every call to a model goes through the gate, which decides what the model may be sent. A caller that opens a conversation itself would send whatever it holds. Files that this platform or these build tags leave out are not read.
func TestOnlyTheGateCallsModels(t *testing.T) {
	packages := listPackages(t, "./...")
	seen := 0
	for _, p := range packages {
		if !strings.HasPrefix(p.ImportPath, thisModule) || mayCallModels[p.ImportPath] != "" {
			continue
		}
		if slices.Contains(p.Imports, forTests) {
			t.Errorf("%s imports %s, which has no rule: only tests may", p.ImportPath, forTests)
		}
		for _, sdk := range modelSDKs {
			for _, i := range p.Imports {
				if i == sdk || strings.HasPrefix(i, sdk+"/") {
					t.Errorf("%s imports %s: only %s talks to a model's provider", p.ImportPath, i, llmPackage)
				}
			}
		}
		for _, f := range p.GoFiles {
			raw, err := os.ReadFile(filepath.Join(p.Dir, f))
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range modelPaths {
				if strings.Contains(string(raw), path) {
					t.Errorf("%s/%s names %s: only %s talks to a model's provider", p.ImportPath, f, path, llmPackage)
				}
			}
		}
		if !slices.Contains(p.Deps, llmPackage) {
			continue
		}
		seen++
		for _, c := range modelCalls(t, packages, p, nil) {
			t.Errorf("%s without the gate: open a modelconn.Session with Gate.Open and send through it", c)
		}
	}
	if seen < 5 {
		t.Errorf("only %d packages were read, so this shows nothing", seen)
	}
}

// What the check finds and what it leaves alone, in a package that is not on disk.
func TestOnlyTheGateCallsModelsFindsEveryWay(t *testing.T) {
	packages := listPackages(t, llmPackage)
	const head = "package x\n\nimport (\n\t\"context\"\n\t\"encoding/json\"\n\n\t\"" + llmPackage + "\"\n)\n\nvar _ context.Context\nvar _ json.RawMessage\nvar _ llm.Turn\n\n"
	for name, c := range map[string]struct {
		code string
		want int
	}{
		"a client of its own":       {"func f() { _, _ = llm.NewOpenAIModel(llm.OpenAIConfig{}) }", 1},
		"a client kept for later":   {"var open = llm.NewAnthropicModel", 1},
		"a conversation":            {"func f(m llm.Model) { _ = m.Start(\"\", nil) }", 1},
		"a chat":                    {"func f(m llm.ChatModel) { _, _ = m.Chat(\"\", \"\", nil, nil) }", 1},
		"a chat with a history":     {"func f(m llm.SeededModel) { _, _ = m.Seed(\"\", \"\", nil, nil) }", 1},
		"a turn":                    {"func f(ctx context.Context, c llm.Conversation) { _, _ = c.Send(ctx, llm.Turn{}) }", 1},
		"a turn that streams":       {"func f(ctx context.Context, c llm.Chat) { _, _ = c.SendStream(ctx, llm.Turn{}, nil) }", 1},
		"a method kept for later":   {"func f(c llm.Chat) any { return c.Send }", 1},
		"a method of the type":      {"var send = llm.Conversation.Send", 1},
		"one it embeds":             {"type own struct{ llm.Chat }\n\nfunc f(ctx context.Context, o own) { _, _ = o.Send(ctx, llm.Turn{}) }", 1},
		"an interface of its own":   {"type sender interface{ Send(context.Context, llm.Turn) (*llm.Reply, error) }\n\nfunc f(ctx context.Context, s sender) { _, _ = s.Send(ctx, llm.Turn{}) }", 1},
		"a type parameter":          {"func f[C llm.Conversation](ctx context.Context, c C) { _, _ = c.Send(ctx, llm.Turn{}) }", 1},
		"a stand-in calling itself": {"type fake struct{}\n\nfunc (f *fake) Send(ctx context.Context, t llm.Turn) (*llm.Reply, error) { return f.SendStream(ctx, t, nil) }\nfunc (f *fake) SendStream(context.Context, llm.Turn, func(string)) (*llm.Reply, error) { return nil, nil }", 0},
		"something else it sends":   {"type post struct{}\n\nfunc (post) Send(string) {}\n\nfunc f(p post, m llm.Model) { p.Send(m.Name()) }", 0},
	} {
		t.Run(name, func(t *testing.T) {
			got := modelCalls(t, packages, &listed{ImportPath: thisModule + "/x"}, map[string]string{"x.go": head + c.code + "\n"})
			if len(got) != c.want {
				t.Errorf("found %d, not %d: %v", len(got), c.want, got)
			}
		})
	}
}

// listPackages is every package these patterns name and those they need, compiled, by import path.
func listPackages(t *testing.T, patterns ...string) map[string]*listed {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", append([]string{"list", "-export", "-deps", "-json=ImportPath,Export,Dir,GoFiles,ImportMap,Imports,Deps"}, patterns...)...) //nolint:gosec // the patterns are this test's own
	cmd.Dir = filepath.Join("..", "..", "..")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list: %v\n%s", err, exit.Stderr)
		}
		t.Fatal(err)
	}
	all := map[string]*listed{}
	for d := json.NewDecoder(strings.NewReader(string(out))); ; {
		var p listed
		if err := d.Decode(&p); errors.Is(err, io.EOF) {
			return all
		} else if err != nil {
			t.Fatal(err)
		}
		all[p.ImportPath] = &p
	}
}

// modelCalls is where p opens a client or a conversation with a model or sends one a turn, as file:line and what it uses. sources stands in for its files.
func modelCalls(t *testing.T, packages map[string]*listed, p *listed, sources map[string]string) []string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if sources == nil {
		sources = map[string]string{}
		for _, f := range p.GoFiles {
			path := filepath.Join(p.Dir, f)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				t.Fatal(err)
			}
			sources[filepath.ToSlash(rel)] = string(raw)
		}
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		f, err := parser.ParseFile(fset, name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		if to := p.ImportMap[path]; to != "" {
			path = to
		}
		if q := packages[path]; q != nil && q.Export != "" {
			return os.Open(q.Export)
		}
		return nil, fmt.Errorf("%s is not compiled", path)
	})}
	if _, err := conf.Check(p.ImportPath, fset, files, info); err != nil {
		t.Fatalf("%s: %v", p.ImportPath, err)
	}
	var out []string
	for ident, obj := range info.Uses {
		f, ok := obj.(*types.Func)
		if !ok || !reachesModel(f, p.ImportPath) {
			continue
		}
		at := fset.Position(ident.Pos())
		out = append(out, at.Filename+":"+strconv.Itoa(at.Line)+": "+f.Name())
	}
	slices.Sort(out)
	return out
}

// reachesModel reports whether f makes a model's client, opens a conversation or takes a turn of one. A method of a type that the package declares itself is its own stand-in, unless that is an interface, behind which anything may be.
func reachesModel(f *types.Func, from string) bool {
	if f.Pkg() == nil {
		return false
	}
	sig := f.Signature()
	if recv := sig.Recv(); recv != nil {
		if f.Pkg().Path() == from && !types.IsInterface(recv.Type()) {
			return false
		}
		return holds(sig.Params(), "Turn") || holds(sig.Results(), "Conversation", "Chat")
	}
	return f.Pkg().Path() == llmPackage && holds(sig.Results(), "Model", "ChatModel", "Conversation", "Chat")
}

// holds reports whether one of these is a type of the llm package with one of these names.
func holds(list *types.Tuple, names ...string) bool {
	for v := range list.Variables() {
		typ := v.Type()
		if p, ok := typ.(*types.Pointer); ok {
			typ = p.Elem()
		}
		if n, ok := types.Unalias(typ).(*types.Named); ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == llmPackage && slices.Contains(names, n.Obj().Name()) {
			return true
		}
	}
	return false
}
