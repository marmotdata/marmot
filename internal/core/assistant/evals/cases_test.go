package evals

import (
	"errors"
	"fmt"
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

// This file finds the cases of a launch and picks the ones to run, for chat and for agents alike.

// caseFiles are the files that hold the cases of a suite: the one named, or for a seed every file in its directory of the suite's name in the order of their names, or its one file of that name.
func caseFiles(named, seedDir, suite, fallback string) ([]string, error) {
	switch {
	case named != "":
		return []string{named}, nil
	case seedDir == "" && fallback == "":
		return nil, errors.New("neither a cases file nor a seed is named")
	case seedDir == "":
		return []string{fallback}, nil
	}
	files, err := filepath.Glob(filepath.Join(seedDir, suite, "*.yaml"))
	if err != nil || len(files) > 0 {
		slices.Sort(files)
		return files, err
	}
	return []string{filepath.Join(seedDir, suite+".yaml")}, nil
}

// readCaseFiles reads every file as one list, in which no two cases have the same id. hash is of all the files.
func readCaseFiles[T any](files []string, read func([]byte, *seeds.Truth, map[string]string) ([]T, error), id func(T) string, truth *seeds.Truth, vars map[string]string) (cases []T, hash string, err error) {
	from := map[string]string{}
	var hashes []string
	for _, path := range files {
		raw, err := os.ReadFile(path) //nolint:gosec // G304: a path whoever runs the eval chose
		if err != nil {
			return nil, "", err
		}
		more, err := read(raw, truth, vars)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", path, err)
		}
		for _, c := range more {
			if other, taken := from[id(c)]; taken {
				return nil, "", fmt.Errorf("%s: %s is also a case of %s", path, id(c), other)
			}
			from[id(c)] = path
		}
		cases = append(cases, more...)
		hashes = append(hashes, report.Hash(raw))
	}
	if len(hashes) == 1 {
		return cases, hashes[0], nil
	}
	return cases, report.Hash([]byte(strings.Join(hashes, "\n"))), nil
}

// picked is what a launch leaves out: MARMOT_EVAL_CASES, MARMOT_EVAL_GROUPS and MARMOT_EVAL_SET.
type picked struct{ cases, groups, set string }

// errNoCase is a choice that leaves nothing of a suite and business. Several of them are run with one choice, so it is no failure.
var errNoCase = errors.New("no case is left to run")

// label is what a case is picked by.
type label struct {
	id, group string
	holdout   bool
}

// pick keeps the cases that were asked for. An id that no case has is a mistake when it is written out. A file of ids, named as @path, is of every business, so what it names of others is skipped and returned.
func pick[T any](cases []T, by picked, of func(T) label) (kept []T, skipped []string, err error) {
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
	}
	ids, groups := split(by.cases), split(by.groups)
	fromFile := false
	if path, ok := strings.CutPrefix(strings.TrimSpace(by.cases), "@"); ok {
		fromFile, ids = true, nil
		raw, err := os.ReadFile(path) //nolint:gosec // G304: a path whoever runs the eval chose
		if errors.Is(err, os.ErrNotExist) && !filepath.IsAbs(path) {
			// Tests run in the directory of their package, and a path is written from the root of the repository
			raw, err = os.ReadFile(filepath.Join("..", "..", "..", "..", path)) //nolint:gosec // G304: as above
		}
		if err != nil {
			return nil, nil, err
		}
		for line := range strings.Lines(string(raw)) {
			line, _, _ = strings.Cut(line, "#")
			ids = append(ids, split(strings.TrimSpace(line))...)
		}
		if len(ids) == 0 {
			return nil, nil, fmt.Errorf("%s names no case", path)
		}
	}
	for _, id := range ids {
		if !slices.ContainsFunc(cases, func(c T) bool { return of(c).id == id }) {
			skipped = append(skipped, id)
		}
	}
	if len(skipped) > 0 && !fromFile {
		return nil, nil, fmt.Errorf("no case is called %s", strings.Join(skipped, ", "))
	}
	if !slices.Contains([]string{"", "all", "tuning", "holdout"}, by.set) {
		return nil, nil, fmt.Errorf("MARMOT_EVAL_SET does not know %q", by.set)
	}
	for _, c := range cases {
		l := of(c)
		if len(ids) > 0 && !slices.Contains(ids, l.id) || len(groups) > 0 && !slices.Contains(groups, l.group) || by.set == "tuning" && l.holdout || by.set == "holdout" && !l.holdout {
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) == 0 {
		return nil, skipped, errNoCase
	}
	return kept, skipped, nil
}

// checkPicked checks a choice over the cases of every business before anything is started for it: a group or an id that no case has is a mistake here, in a file of ids too, though one of the suites that do not run is not.
func checkPicked(seedsDir string, suites []string, by picked) error {
	var all, ran []label
	files, err := filepath.Glob(filepath.Join(seedsDir, "*", "*", "*.yaml"))
	if err != nil {
		return err
	}
	for _, path := range files {
		suite := filepath.Base(filepath.Dir(path))
		if suite != "chat" && suite != "agents" {
			continue
		}
		raw, err := os.ReadFile(path) //nolint:gosec // G304: a file of the repository
		if err != nil {
			return err
		}
		var cases []struct {
			ID, Group string
			Holdout   bool
		}
		if err := yaml.Unmarshal(raw, &cases); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		for _, c := range cases {
			l := label{c.ID, c.Group, c.Holdout}
			if all = append(all, l); slices.Contains(suites, suite) {
				ran = append(ran, l)
			}
		}
	}
	of := func(l label) label { return l }
	_, unknown, err := pick(all, picked{cases: by.cases}, of)
	if len(unknown) > 0 {
		return fmt.Errorf("no case is called %s, which %s names", strings.Join(unknown, ", "), by.cases)
	}
	if err != nil {
		return err
	}
	for group := range strings.FieldsFuncSeq(by.groups, func(r rune) bool { return r == ',' || r == ' ' }) {
		if !slices.ContainsFunc(ran, func(l label) bool { return l.group == group }) {
			return fmt.Errorf("no group of cases is called %s", group)
		}
	}
	_, _, err = pick(ran, by, of)
	return err
}

// notAsked are the cases that none of these launches has an answer to. One that counts for nothing answers nothing, and neither does a run that the spending limit or the provider ended.
func notAsked[T any](cases []T, before []report.Launch, suite string, truth *seeds.Truth, id func(T) string) []T {
	asked := map[string]bool{}
	for _, l := range before {
		if l.Meta.Suite != suite || truth == nil || l.Meta.Business != truth.Seed || l.Meta.Invalid != "" {
			continue
		}
		for _, r := range l.Results {
			asked[r.Case] = asked[r.Case] || !r.CutShort && r.Provider == ""
		}
	}
	return slices.DeleteFunc(cases, func(c T) bool { return asked[id(c)] })
}

func TestACaseWithAnAnswerIsNotAskedAgain(t *testing.T) {
	launch := func(suite, business, invalid string, cut bool, id string) report.Launch {
		return report.Launch{Meta: report.Meta{Suite: suite, Business: business, Invalid: invalid}, Results: []report.Result{{Case: id, CutShort: cut}}}
	}
	before := []report.Launch{launch("chat", "laundry", "", false, "a"), launch("chat", "boathire", "", false, "b"), launch("agents", "laundry", "", false, "c"), launch("chat", "laundry", "down", false, "d"), launch("chat", "laundry", "", true, "e")}
	left := notAsked([]string{"a", "b", "c", "d", "e"}, before, "chat", &seeds.Truth{Seed: "laundry"}, func(s string) string { return s })
	require.Equal(t, []string{"b", "c", "d", "e"}, left)
}

func labelOf(c evalCase) label { return label{c.ID, c.Group, c.Holdout} }

func write(t *testing.T, path, text string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func TestCasesOfASeedAreReadFromItsDirectory(t *testing.T) {
	dir := t.TempDir()
	one := write(t, filepath.Join(dir, "chat.yaml"), "- {id: old, question: x}")
	files, err := caseFiles("", dir, "chat", "cases.yaml")
	require.NoError(t, err)
	require.Equal(t, []string{one}, files)

	b := write(t, filepath.Join(dir, "chat", "b.yaml"), "- {id: b1, question: x}")
	a := write(t, filepath.Join(dir, "chat", "a.yaml"), "- {id: a1, question: x}\n- {id: a2, question: x}")
	files, err = caseFiles("", dir, "chat", "cases.yaml")
	require.NoError(t, err)
	require.Equal(t, []string{a, b}, files)
	id := func(c evalCase) string { return c.ID }
	cases, hash, err := readCaseFiles(files, readCases, id, nil, nil)
	require.NoError(t, err)
	require.Len(t, cases, 3)
	require.Equal(t, "a1", cases[0].ID)

	write(t, b, "- {id: b1, question: another}")
	_, changed, err := readCaseFiles(files, readCases, id, nil, nil)
	require.NoError(t, err)
	require.NotEqual(t, hash, changed)
	write(t, b, "- {id: a2, question: x}")
	_, _, err = readCaseFiles(files, readCases, id, nil, nil)
	require.ErrorContains(t, err, "a2 is also a case of "+a)

	files, err = caseFiles("mine.yaml", dir, "chat", "")
	require.NoError(t, err)
	require.Equal(t, []string{"mine.yaml"}, files)
	files, err = caseFiles("", "", "chat", "cases.yaml")
	require.NoError(t, err)
	require.Equal(t, []string{"cases.yaml"}, files)
}

func TestPickingCases(t *testing.T) {
	cases := []evalCase{{ID: "a", Group: "one"}, {ID: "b", Group: "two"}, {ID: "c", Group: "two", Holdout: true}}
	list := write(t, filepath.Join(t.TempDir(), "core.txt"), "# the core\na\nother-business  # not here\n\nc\n")
	for _, c := range []struct {
		by   picked
		want string
	}{
		{picked{}, "a b c"}, {picked{cases: "a,c"}, "a c"}, {picked{groups: "two"}, "b c"}, {picked{groups: "two", set: "tuning"}, "b"}, {picked{set: "holdout"}, "c"}, {picked{cases: "@" + list}, "a c"}, {picked{cases: "@" + list, set: "tuning"}, "a"},
	} {
		kept, _, err := pick(cases, c.by, labelOf)
		require.NoError(t, err)
		var ids []string
		for _, k := range kept {
			ids = append(ids, k.ID)
		}
		require.Equal(t, c.want, strings.Join(ids, " "))
	}
	_, skipped, err := pick(cases, picked{cases: "@" + list}, labelOf)
	require.NoError(t, err)
	require.Equal(t, []string{"other-business"}, skipped)
	for _, wrong := range []picked{{cases: "a,z"}, {groups: "three"}, {set: "tunning"}, {cases: "@" + list + ".none"}, {cases: "@" + write(t, filepath.Join(t.TempDir(), "x.txt"), "# none\n")}} {
		_, _, err := pick(cases, wrong, labelOf)
		require.Error(t, err)
	}
}

func TestAChoiceIsCheckedOverEveryBusinessBeforeAnythingStarts(t *testing.T) {
	seeds := t.TempDir()
	write(t, filepath.Join(seeds, "laundry", "chat", "a.yaml"), "- {id: l1, group: one}")
	write(t, filepath.Join(seeds, "boats", "chat", "a.yaml"), "- {id: b1, group: two}")
	write(t, filepath.Join(seeds, "boats", "agents", "a.yaml"), "- {id: b2, group: three}")
	list := func(ids string) string { return "@" + write(t, filepath.Join(t.TempDir(), "list.txt"), ids) }
	both, chat := []string{"chat", "agents"}, []string{"chat"}
	require.NoError(t, checkPicked(seeds, both, picked{cases: list("l1\nb1\nb2\n")}))
	require.NoError(t, checkPicked(seeds, chat, picked{cases: list("l1\nb2\n")}), "a list may name cases of a suite that does not run")
	err := checkPicked(seeds, both, picked{cases: list("l1\nb1-typo # slip\n"), set: "all"})
	require.ErrorContains(t, err, "no case is called b1-typo")
	require.ErrorContains(t, checkPicked(seeds, both, picked{cases: list("typo")}), "no case is called typo")
	require.ErrorContains(t, checkPicked(seeds, chat, picked{groups: "three"}), "no group of cases is called three")
	require.ErrorIs(t, checkPicked(seeds, chat, picked{cases: list("b2")}), errNoCase)
	for _, name := range []string{"core.txt", "smoke.txt"} {
		require.NoError(t, checkPicked(filepath.Join("..", "..", "..", "evals", "seeds"), both, picked{cases: "@internal/evals/" + name}), name)
	}
}

func TestAMessageWithASecretIsNeverSent(t *testing.T) {
	require.Empty(t, unsent(true, nil))
	require.Equal(t, []string{"secret"}, names(unsent(true, []step{{}})))
	require.Equal(t, []string{"secret"}, names(unsent(false, []step{{}})))
	require.Equal(t, []string{"not_refused"}, names(unsent(false, nil)))
	require.Len(t, hard(unsent(false, []step{{}})), 1)
}
