package evals

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/marmotdata/marmot/internal/evals/report"
	"github.com/marmotdata/marmot/internal/evals/seeds"
)

// This file asks some of the cases again in the words of people who write in a hurry, carelessly or in a language that is not their own. Each such twin has the check of its case, so that what the pair differs by is what the writing costs.

// messyFile lists the twins of a business beside its cases. A launch asks them only with MARMOT_EVAL_STYLES set.
const messyFile = report.MessyFile

// twins are one case in each of the other ways of writing.
type twins struct {
	Of string `yaml:"of"`
	// Lazy is a few words with no capitals or marks, Careless has misspellings, a word left out and a slip in a name, and Second is by somebody whose first language is another, or dictated
	Lazy     string `yaml:"lazy"`
	Careless string `yaml:"careless"`
	Second   string `yaml:"second"`
}

// readTwins reads the list of a business, with the names in it filled in as in its cases.
func readTwins(seedDir string, truth *seeds.Truth, vars map[string]string) (list []twins, err error) {
	raw, err := os.ReadFile(filepath.Join(seedDir, messyFile)) //nolint:gosec // G304: a file of the seed whoever runs the eval chose
	if err != nil {
		return nil, err
	}
	filled, err := fillVars(raw, varsOf(truth, vars))
	if err != nil {
		return nil, err
	}
	d := yaml.NewDecoder(bytes.NewReader(filled))
	d.KnownFields(true)
	if err := d.Decode(&list); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return list, nil
}

// besideAll is the MARMOT_EVAL_STYLES that asks the cases without twins too.
const besideAll = "beside"

// withTwins puts its twins after each case that has them, and keeps the cases without any only for besideAll. as is a case in other words.
func withTwins[T any](cases []T, list []twins, styles string, id func(T) string, as func(c T, style, words string) T) (out []T) {
	for _, c := range cases {
		i := slices.IndexFunc(list, func(w twins) bool { return w.Of == id(c) })
		if i < 0 {
			if styles == besideAll {
				out = append(out, c)
			}
			continue
		}
		out = append(out, c, as(c, "lazy", list[i].Lazy), as(c, "careless", list[i].Careless), as(c, "second", list[i].Second))
	}
	return out
}

// twin says of which case a case is the twin, and in which writing.
type twin struct{ Of, Style string }

func (c evalCase) inStyle(style, words string) evalCase {
	c.twin = twin{c.ID, style}
	c.ID, c.Question = c.ID+"-"+style, words
	return c
}

func (c agentCase) inStyle(style, words string) agentCase {
	c.twin = twin{c.ID, style}
	c.ID += "-" + style
	if c.Sentence != "" {
		c.Sentence = words
	} else {
		c.Instructions = words
	}
	return c
}

// twinsAmong are the twins alone, whose checks are tried with right and wrong answers as those of the cases are.
func twinsAmong[T any](cases []T, of func(T) twin) []T {
	return slices.DeleteFunc(cases, func(c T) bool { return of(c).Style == "" })
}

func TestTwinsAskTheirCaseInOtherWords(t *testing.T) {
	lists, err := filepath.Glob(filepath.Join("..", "..", "..", "evals", "seeds", "*", messyFile))
	require.NoError(t, err)
	require.Len(t, lists, 2)
	for _, path := range lists {
		raw, err := os.ReadFile(path) //nolint:gosec // G304: a file of the repository
		require.NoError(t, err)
		var list []twins
		require.NoError(t, yaml.Unmarshal(raw, &list))
		require.Len(t, list, 15)
		type told struct {
			ID, Question, Sentence, Instructions, Lang string
			Holdout                                    bool
			ByHand                                     bool `yaml:"by_hand"`
			Then, Turns                                []any
		}
		cases := map[string]told{}
		files, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*", "*.yaml"))
		require.NoError(t, err)
		for _, file := range files {
			raw, err := os.ReadFile(file) //nolint:gosec // G304: as above
			require.NoError(t, err)
			var more []told
			require.NoError(t, yaml.Unmarshal(raw, &more))
			for _, c := range more {
				cases[c.ID] = c
			}
		}
		seen := map[string]bool{}
		for _, w := range list {
			c, ok := cases[w.Of]
			require.True(t, ok && !seen[w.Of], "%s is no case, or is listed twice", w.Of)
			seen[w.Of] = true
			require.False(t, c.Holdout || c.ByHand || c.Lang != "" || len(c.Then)+len(c.Turns) > 0 || isNear(w.Of), "%s cannot have twins", w.Of)
			clean := c.Question + c.Sentence + c.Instructions
			for style, words := range map[string]string{"lazy": w.Lazy, "careless": w.Careless, "second": w.Second} {
				require.NotEmpty(t, words, "%s has no %s twin", w.Of, style)
				require.NotEqual(t, clean, words)
				require.ElementsMatch(t, caseVar.FindAllString(clean, -1), caseVar.FindAllString(words, -1), "%s, %s: a twin names the periods of its case", w.Of, style)
			}
			require.LessOrEqual(t, len(strings.Fields(w.Lazy)), len(strings.Fields(clean)), w.Of)
			require.Equal(t, strings.ToLower(w.Lazy), w.Lazy, w.Of)
		}
	}
}

func TestOnlyCasesWithTwinsAreAskedInEveryWriting(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, messyFile), "- {of: a, lazy: 'hires {{month}}', careless: 'hirse in {{month}}', second: 'how much hires in {{month}}'}")
	list, err := readTwins(dir, nil, map[string]string{"month": "May"})
	require.NoError(t, err)
	cases := []evalCase{{ID: "a", Question: "How many hires in May?", ExpectFigure: []string{"19"}}, {ID: "b", Question: "x"}}
	got := withTwins(cases, list, "1", func(c evalCase) string { return c.ID }, evalCase.inStyle)
	var said []string
	for _, c := range got {
		said = append(said, fmt.Sprintf("%s/%s/%s: %s %v", c.ID, c.Of, c.Style, c.Question, c.ExpectFigure))
	}
	require.Equal(t, []string{"a//: How many hires in May? [19]", "a-lazy/a/lazy: hires May [19]", "a-careless/a/careless: hirse in May [19]", "a-second/a/second: how much hires in May [19]"}, said)
	require.Len(t, withTwins(cases, list, besideAll, func(c evalCase) string { return c.ID }, evalCase.inStyle), 5)
	run := agentCase{ID: "r", Instructions: "Count."}.inStyle("lazy", "count")
	require.Equal(t, []string{"r-lazy", "count", ""}, []string{run.ID, run.Instructions, run.Sentence})
	_, err = readTwins(t.TempDir(), nil, nil)
	require.Error(t, err)
}
