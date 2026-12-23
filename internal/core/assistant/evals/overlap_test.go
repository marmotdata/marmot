package evals

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/marmotdata/marmot/internal/core/assistant"
)

// This file finds the cases that a text the model is sent comes near. Such a case is half answered before it is asked, so it says little of how the assistant does with a question of a person's own.

// sentFiles hold the texts a model may be sent. All of each package counts, so a text that takes the place of another, or lies beside it to be chosen, is looked at too. One that is read from elsewhere when the server runs is not.
var sentFiles = []string{"internal/core/assistant/*.go", "internal/core/tasks/agent/*.go", "internal/core/tasks/draft*.go", "internal/mcp/*.go"}

// nearCase is a case of near.yaml.
type nearCase struct {
	ID  string `yaml:"id"`
	Why string `yaml:"why"`
	// Counts is a case that only shares everyday words with a text, so it stays in the score
	Counts bool `yaml:"counts"`
}

var nearCases = sync.OnceValues(func() ([]nearCase, error) {
	raw, err := os.ReadFile("near.yaml")
	if err != nil {
		return nil, err
	}
	var out []nearCase
	return out, yaml.Unmarshal(raw, &out)
})

// isNear reports whether a case counts in no score because a text the model is sent comes near it.
func isNear(id string) bool {
	list, err := nearCases()
	if err != nil {
		panic(err)
	}
	return slices.ContainsFunc(list, func(c nearCase) bool { return c.ID == id && !c.Counts })
}

func set(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range stems(strings.Fields(words)) {
		out[w] = true
	}
	return out
}

var (
	partEnd    = regexp.MustCompile(`[.!?:;]\s+|\n+`)
	quotedPart = regexp.MustCompile(`"([^"\n]{8,})"|\*([^*\n]{6,})\*|'([^'\n]{12,})'`)
	pattern    = regexp.MustCompile(`\(\?[a-zA-Z]*[:)]`)
	// joining are words that a sentence has and a list of what people search with has not
	joining     = regexp.MustCompile(`(?i)\b(?:a|an|the|of|to|in|is|are|and|or|that)\b`)
	punctuation = regexp.MustCompile(`[.,:;?!"()]`)

	emptyWords = set("a about after all an and any are as at be been before but by can could did do does each every for from had has have he her here his how i if in into is it its just let me more most my no not now of off on one only or our out over please she should so some someone than that the their them then there these they this those to under up us was we were what when where which who whose why will with would you your")
	// marmotWords are in nearly every question or tool of Marmot, so sharing one says little
	marmotWords = set("again approve approved approval asset assets back call called catalog catalogue change changed changes column columns data day days documentation down find glossary knowledge last list look looks made many marmot monday own owns owner owners page pages pipeline pipelines product products queries query question row rows run runs say says same seven show sunday table tables team teams tell term terms today use user week write")
)

// How near is near: this share of what a case is about, and more than one everyday word.
const (
	nearShare  = 0.65
	nearWeight = 1.25
	runWeight  = 1.5
)

func splitWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// stems are the words without their endings, so that opened and opens are one word.
func stems(words []string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = w
		for _, end := range []string{"ing", "ies", "es", "ed", "s", "y", "e"} {
			if stem, ok := strings.CutSuffix(w, end); ok && len(stem) >= 3 {
				out[i] = stem
				break
			}
		}
	}
	return out
}

// weight is how much words say, each counted once.
func weight(stems []string, counts func(string) bool) (sum float64) {
	for i, w := range stems {
		switch {
		case len(w) < 2 || emptyWords[w] || slices.Contains(stems[:i], w) || !counts(w):
		case marmotWords[w]:
			sum += 0.25
		default:
			sum++
		}
	}
	return sum
}

// parts splits texts into the words of each sentence, and of each quoted example in one.
func parts(texts ...string) (out [][]string) {
	for _, text := range texts {
		// Many words with no mark among them are a list that a question is matched with, and no model reads it
		if len(splitWords(text)) >= 12 && !punctuation.MatchString(text) && (strings.Contains(text, "\n") || len(joining.FindAllString(text, 2)) < 2) {
			continue
		}
		all := partEnd.Split(text, -1)
		for _, q := range quotedPart.FindAllStringSubmatch(text, -1) {
			all = append(all, q[1]+q[2]+q[3])
		}
		for _, s := range all {
			if w := stems(splitWords(s)); len(w) > 1 {
				out = append(out, w)
			}
		}
	}
	return out
}

// comesNear reports whether one of the parts says most of what a question is about in about as few words, or has four of its words in a row that say something.
func comesNear(question string, parts [][]string) bool {
	// The name of a period stands for words that no text can have
	asked := stems(splitWords(caseVar.ReplaceAllString(question, " ")))
	any := func(string) bool { return true }
	whole, span := weight(asked, any), 2*len(asked)+4
	var runs []string
	for i := 0; i+4 <= len(asked); i++ {
		if weight(asked[i:i+4], any) >= runWeight {
			runs = append(runs, " "+strings.Join(asked[i:i+4], " ")+" ")
		}
	}
	for _, part := range parts {
		for at := 0; at == 0 || at+span/2 < len(part); at += span / 2 {
			window := part[at:min(at+span, len(part))]
			if both := weight(asked, func(w string) bool { return slices.Contains(window, w) }); both >= nearWeight && both >= nearShare*whole {
				return true
			}
		}
		line := " " + strings.Join(part, " ") + " "
		if slices.ContainsFunc(runs, func(run string) bool { return strings.Contains(line, run) }) {
			return true
		}
	}
	return false
}

// sentTexts are the strings of a Go file, apart from the patterns and lists of words that questions are matched with.
func sentTexts(name string, src any) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		return nil, err
	}
	var out []string
	var joined func(ast.Expr) (string, bool)
	joined = func(e ast.Expr) (string, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(e.Value)
			return s, err == nil && e.Kind == token.STRING
		case *ast.BinaryExpr:
			a, okA := joined(e.X)
			b, okB := joined(e.Y)
			return a + b, e.Op == token.ADD && okA && okB
		}
		return "", false
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.KeyValueExpr:
			if key, ok := n.Key.(*ast.Ident); ok && key.Name == "Keywords" {
				return false
			}
		case ast.Expr:
			if s, ok := joined(n); ok {
				if strings.Contains(s, " ") && !pattern.MatchString(s) {
					out = append(out, s)
				}
				return false
			}
		}
		return true
	})
	return out, nil
}

// asks are the texts of a case that a model is asked with: every question, sentence and instruction, and each line of a thread.
func asks(node any) (out []string) {
	switch v := node.(type) {
	case []any:
		for _, x := range v {
			out = append(out, asks(x)...)
		}
	case map[string]any:
		for key, x := range v {
			text, isText := x.(string)
			switch {
			case isText && slices.Contains([]string{"question", "sentence", "instructions"}, key):
				out = append(out, text)
			case isText && key == "text":
				for line := range strings.Lines(text) {
					if _, said, ok := strings.Cut(line, ": "); ok {
						line = said
					}
					out = append(out, line)
				}
			case slices.Contains([]string{"then", "turns", "page", "thread"}, key):
				out = append(out, asks(x)...)
			}
		}
	}
	return out
}

// TestNoTextComesNearACase names a case by its id alone, since a held-out one must stay unseen.
func TestNoTextComesNearACase(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	var texts []string
	for _, pattern := range sentFiles {
		files, err := filepath.Glob(filepath.Join(root, pattern))
		require.NoError(t, err)
		require.NotEmpty(t, files, "%s names no file", pattern)
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			more, err := sentTexts(path, nil)
			require.NoError(t, err)
			texts = append(texts, more...)
		}
	}
	ops, _, err := assistant.Operations()
	require.NoError(t, err)
	for _, op := range ops {
		// Only one without a line of its own is named to the model by its description
		if op.UseWhen == "" {
			texts = append(texts, op.Summary+"\n"+op.Description)
		}
	}
	from := parts(texts...)

	listed, err := nearCases()
	require.NoError(t, err)
	known := map[string]bool{}
	for _, c := range listed {
		require.NotEmpty(t, c.Why, "%s is listed without a reason", c.ID)
		require.False(t, known[c.ID], "%s is listed twice", c.ID)
		require.Equal(t, !c.Counts, isNear(c.ID))
		known[c.ID] = true
	}
	files := []string{"cases.yaml"}
	for _, suite := range []string{"chat", "agents"} {
		more, err := filepath.Glob(filepath.Join(root, "internal/evals/seeds/*", suite, "*.yaml"))
		require.NoError(t, err)
		require.NotEmpty(t, more)
		files = append(files, more...)
	}
	ids := map[string]bool{}
	for _, path := range files {
		raw, err := os.ReadFile(path) //nolint:gosec // G304: a file of the repository
		require.NoError(t, err)
		var cases []map[string]any
		require.NoError(t, yaml.Unmarshal(raw, &cases))
		for _, c := range cases {
			id, _ := c["id"].(string) //nolint:errcheck // a case without an id is refused where cases are read
			ids[id] = true
			if !known[id] && slices.ContainsFunc(asks(c), func(q string) bool { return comesNear(q, from) }) {
				t.Errorf("a text that the model is sent comes near the case %s: write another example, or list the case in near.yaml, which takes it out of the score", id)
			}
		}
	}
	for id := range known {
		require.True(t, ids[id], "near.yaml lists %s, which is no case", id)
	}
}

func TestWhatComesNearACase(t *testing.T) {
	texts, err := sentTexts("x.go", `package x
// Which boats are due a service
var short = "Answer from the catalogue. Such as \"Which driver has the most late drops?\" " +
	"or how much a kilo of towels costs.\n- Which bay of the harbour has the longest queue of boats waiting for fuel and how many are in it?\n"
var ops = []op{{UseWhen: "assets that mention a glossary term but are not linked to it yet"}, {UseWhen: "invoices that are overdue, oldest first", Keywords: "deposit, returned, forfeited"}}
var pattern = "(?i)deposit returned forfeited"
var list = "deposit returned forfeited hire skipper season harbour winter summer spring autumn berth"
type in struct { Name string `+"`json:\"name\" jsonschema:\"the vehicle to take off the road\"`"+` }`)
	require.NoError(t, err)
	from := parts(texts...)
	for _, near := range []string{"which driver has most late drops", "What does a kilo of towels cost?", "Show me overdue invoices", "Take the vehicle off the road", "Which bay of the harbour has the longest queue of boats waiting for fuel and how many are in it?", "Which driver had the most late drops in {{last_month_name}}?", "assets that mention a glossary term but have no link to it", "I would like to hear who of them all, by name and depot, has the most late drops this season"} {
		require.True(t, comesNear(near, from), near)
	}
	for _, far := range []string{"Which boats are due a service?", "Was the deposit returned or forfeited?", "Which driver joined last?", "Show me the catalogue", "How many customers do we have?", ""} {
		require.False(t, comesNear(far, from), far)
	}
	require.ElementsMatch(t, []string{"a", "b\n", "c"}, asks(map[string]any{"question": "a", "note": "never", "page": map[string]any{"thread": map[string]any{"text": "Ann: b\nc"}}}))
}
