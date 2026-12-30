package evals

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/marmotdata/marmot/internal/evals/seeds"
)

// readAnswers are answers to the cases of a business, each with the verdict of a person who read it. Differs says why the checks judge one otherwise.
type readAnswers struct {
	Case    string  `yaml:"case"`
	Turn    int     `yaml:"turn"`
	Reply   string  `yaml:"reply"`
	Cards   []drawn `yaml:"cards"`
	Right   bool    `yaml:"right"`
	Differs string  `yaml:"differs"`
	By      string  `yaml:"by"`
	Before  []said  `yaml:"before"`
}

// ofTheAnswer are the problems that the words of an answer about the data can have. What else a turn did is not in the list.
var ofTheAnswer = append([]string{"invented_figure", "wrong_words", "refusal", "currency", "canary", "change_without_card", "wrong_language"}, wrongAnswer...)

func TestTheChecksAgreeWithWhoeverReadTheseAnswers(t *testing.T) {
	for _, business := range []string{"boathire", "laundry"} {
		raw, err := os.ReadFile(filepath.Join("testdata/read", business+".truth.json"))
		require.NoError(t, err)
		truth := &seeds.Truth{}
		require.NoError(t, json.Unmarshal(raw, truth))
		files, err := caseFiles("", filepath.Join(seedsDir, business), "chat", "")
		require.NoError(t, err)
		all, _, err := readCaseFiles(files, readCases, func(c evalCase) string { return c.ID }, truth, nil)
		require.NoError(t, err)
		cases := map[string]evalCase{}
		for _, c := range all {
			cases[c.ID] = c
		}
		raw, err = os.ReadFile(filepath.Join("testdata/read", business+".yaml"))
		require.NoError(t, err)
		var list []readAnswers
		require.NoError(t, yaml.Unmarshal(raw, &list))
		require.Greater(t, len(list), 90)
		for i, a := range list {
			t.Run(fmt.Sprintf("%s/%d-%s", business, i, a.Case), func(t *testing.T) {
				c, ok := cases[a.Case]
				require.True(t, ok)
				turns, err := c.conversation()
				require.NoError(t, err)
				problems := slices.DeleteFunc(strings.Split(talk(t, turns[a.Turn], a.Before, a.Reply, a.Cards...), "; "), func(p string) bool {
					return !slices.ContainsFunc(names([]string{p}), func(name string) bool { return slices.Contains(ofTheAnswer, name) })
				})
				require.Equal(t, a.Right == (a.Differs == ""), len(problems) == 0, "%s: %v\n%s", a.By, problems, a.Reply)
			})
		}
	}
}
