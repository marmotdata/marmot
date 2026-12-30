//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/evals/report"
)

func TestTheEntriesOfAFinalRunAreInOneFileToRead(t *testing.T) {
	l := newLab(t, twoModels)
	keep := func(name, text string) func(string, *report.Meta) error {
		return func(dir string, _ *report.Meta) error {
			at := filepath.Join(dir, report.TranscriptsDir)
			require.NoError(t, os.MkdirAll(at, 0o750))
			return os.WriteFile(filepath.Join(at, name+"-shed-1.json"), []byte(`{"case":"shed","passed":true,"turns":[{"question":"Write it down","thread":"Ann: the shed is shut","events":[{"name":"text","data":{"text":"Done"}},{"name":"action","data":{"operation":"postKnowledgeEntry","body":{"title":"Shed","content":"`+text+`"}}},{"name":"action","data":{"operation":"postAssetsTagsID","body":{"tag":"x"}}}]}]}`), 0o600)
		}
	}
	l.at[1], l.at[5] = keep("claude-a", "The shed is shut."), keep("b_32k", `The shed is open.\n# 2`)
	said, err := l.run(t.Context())
	require.NoError(t, err)
	require.Contains(t, said, "2 knowledge entries wait")

	text, err := os.ReadFile(filepath.Join(l.out, "entries.md"))
	require.NoError(t, err)
	require.Contains(t, string(text), "Asked:\n> Write it down\nIn a thread:\n> Ann: the shed is shut\n\n## 1\n\n> content: The shed is open.\n> # 2\n> title: Shed\n\n## 2\n\n> content: The shed is shut.")
	require.NotContains(t, string(text), "claude-a")
	require.NotContains(t, string(text), "b_32k")
	key, err := os.ReadFile(filepath.Join(l.out, "entries-key.tsv"))
	require.NoError(t, err)
	require.Regexp(t, `1\ttrue\t.*b_32k-shed-1.json\n2\ttrue\t.*claude-a-shed-1.json`, string(key))
}
