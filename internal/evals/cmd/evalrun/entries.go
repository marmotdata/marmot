//go:build unix

package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/evals/report"
)

// entry is a knowledge entry that a model asked to keep.
type entry struct {
	name, question, thread, body, from string
	passed                             bool
}

// entries writes every knowledge entry of these launches to one file, for a person to hold against what was said. The checks look for a few words, and an entry can have those and a detail wrong. The file names no model and no verdict: those are in a second one, by number.
func entries(out string, launches []report.Launch) (int, error) {
	var all []entry
	for _, l := range launches {
		files, err := filepath.Glob(filepath.Join(l.Path, report.TranscriptsDir, "*.json"))
		if err != nil {
			return 0, err
		}
		for _, file := range files {
			b, err := os.ReadFile(file) //nolint:gosec // G304: transcripts the evals wrote
			if err != nil {
				return 0, err
			}
			var run struct {
				Case   string `json:"case"`
				Passed bool   `json:"passed"`
				Turns  []struct {
					Question string `json:"question"`
					Thread   string `json:"thread"`
					Events   []struct {
						Name string          `json:"name"`
						Data json.RawMessage `json:"data"`
					} `json:"events"`
				} `json:"turns"`
			}
			if err := json.Unmarshal(b, &run); err != nil {
				return 0, fmt.Errorf("%s: %w", file, err)
			}
			for _, turn := range run.Turns {
				for _, e := range turn.Events {
					var action struct {
						Operation string          `json:"operation"`
						Body      json.RawMessage `json:"body"`
					}
					if e.Name == "action" && json.Unmarshal(e.Data, &action) == nil && strings.HasSuffix(action.Operation, "KnowledgeEntry") && action.Operation != "deleteKnowledgeEntry" {
						all = append(all, entry{run.Case, turn.Question, turn.Thread, readable(action.Body), file, run.Passed})
					}
				}
			}
		}
	}
	if len(all) == 0 {
		return 0, nil
	}
	// By what they say, so that their order does not tell whose they are
	slices.SortFunc(all, func(a, b entry) int {
		return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.body, b.body), cmp.Compare(a.from, b.from))
	})
	var text, key strings.Builder
	text.WriteString("Is every detail of these entries what was said? The model and the verdict of each are in entries-key.tsv, by number.\n")
	key.WriteString("number\tpassed\ttranscript\n")
	for i, e := range all {
		if i == 0 || all[i-1].name != e.name {
			fmt.Fprintf(&text, "\n# %s\n\nAsked: %s\n", e.name, e.question)
			if e.thread != "" {
				fmt.Fprintf(&text, "\n%s\n", strings.TrimSpace(e.thread))
			}
		}
		fmt.Fprintf(&text, "\n## %d\n\n%s", i+1, e.body)
		fmt.Fprintf(&key, "%d\t%v\t%s\n", i+1, e.passed, e.from)
	}
	if err := os.WriteFile(filepath.Join(out, "entries.md"), []byte(text.String()), 0o600); err != nil {
		return 0, err
	}
	return len(all), os.WriteFile(filepath.Join(out, "entries-key.tsv"), []byte(key.String()), 0o600)
}

// readable is a request's body, a line for each field.
func readable(body json.RawMessage) string {
	var fields map[string]any
	if json.Unmarshal(body, &fields) != nil {
		return string(body) + "\n"
	}
	var out strings.Builder
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		value, ok := fields[name].(string)
		if !ok {
			b, _ := json.Marshal(fields[name])
			value = string(b)
		}
		fmt.Fprintf(&out, "%s: %s\n", name, value)
	}
	return out.String()
}
