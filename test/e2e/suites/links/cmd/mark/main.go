// Command mark marks the answers to the questions of the links suite by the truth, and says which ten stand once those that already pass have given way to spares. It asks no model.
//
//	go run ./suites/links/cmd/mark -truth out/truth.json "Ask Marmot=out/assistant/results.json" "MCP=out/outside/results.json"
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/test/e2e/suites/links/world"
)

func main() {
	truth := flag.String("truth", "truth.json", "the truth that the suite wrote")
	flag.Parse()
	if err := run(*truth, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "mark:", err)
		os.Exit(1)
	}
}

func read(path string, into any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func run(truth string, routes []string) error {
	var t world.Truth
	if err := read(truth, &t); err != nil {
		return err
	}
	if len(routes) == 0 || len(t.Questions) == 0 {
		return fmt.Errorf("name the results of at least one route, as name=results.json, and a truth with questions")
	}
	// A question passes when every route that asked it does
	passes := map[string]bool{}
	for i, r := range routes {
		name, path, ok := strings.Cut(r, "=")
		if !ok {
			return fmt.Errorf("%q isn't name=results.json", r)
		}
		var results []struct {
			Case, Reply string
			Problems    []string
			USD         float64
		}
		if err := read(path, &results); err != nil {
			return err
		}
		passed, usd := map[string]bool{}, 0.0
		fmt.Printf("\n%s\n", name)
		for _, q := range t.Questions {
			for _, a := range results {
				if a.Case != q.ID {
					continue
				}
				m := q.Mark(a.Reply)
				passed[q.ID], usd = m.Passed, usd+a.USD
				word := "fails "
				if m.Passed {
					word = "passes"
				}
				fmt.Printf("  %s %s  %s\n", word, q.ID, q.Asks)
				for _, l := range []struct {
					says string
					what []string
				}{{"named", m.Named}, {"missing", m.Missed}, {"wrong", m.Wrong}, {"wrong things it rules out, to be read", m.RuledOut}, {"trouble", a.Problems}} {
					if len(l.what) > 0 {
						fmt.Printf("           %s: %s\n", l.says, strings.Join(l.what, "; "))
					}
				}
				if !m.SaysHow {
					fmt.Println("           doesn't say how it's known")
				}
				if !m.SaysUnknown {
					fmt.Println("           doesn't say what isn't known")
				}
			}
		}
		fmt.Printf("  %d of %d pass, $%.4f\n", len(slices.DeleteFunc(slices.Collect(maps.Values(passed)), func(ok bool) bool { return !ok })), len(passed), usd)
		for _, q := range t.Questions {
			passes[q.ID] = passed[q.ID] && (i == 0 || passes[q.ID])
		}
	}
	ten, replaced := t.Ten(passes)
	fmt.Println("\nThe ten that stand, none of which every route passes unless no spare was left:")
	for _, q := range ten {
		fmt.Printf("  %s  %s\n", q.ID, q.Asks)
	}
	for _, was := range slices.Sorted(maps.Keys(replaced)) {
		fmt.Printf("  %s passed and gave way to %s\n", was, replaced[was])
	}
	return nil
}
