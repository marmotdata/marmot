// Command evalreport reads the results the evals wrote and prints one table over them, or whether a change made any model better or worse. It asks no model anything.
//
//	go run ./internal/evals/cmd/evalreport summary <dir>...
//	go run ./internal/evals/cmd/evalreport compare -a <dir>[,<dir>...] -b <dir>[,<dir>...]
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/marmotdata/marmot/internal/evals/report"
)

const usage = `evalreport summary [-counts] <dir>...
evalreport compare -a <dirs before> -b <dirs after> [-aim <cases or groups>]

A directory is a launch's own or holds launches at any depth. Lists are separated by commas.`

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "summary":
		counts := flags.Bool("counts", false, "only counts: no case is named and no answer quoted, for cases that must stay unseen")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		launches, err := load(flags.Args())
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, report.Summarise(launches).Text(*counts))
		return err
	case "compare":
		a := flags.String("a", "", "the launches before the change")
		b := flags.String("b", "", "the launches after it")
		aim := flags.String("aim", "", "the cases or groups the change is meant to help; all of them when left out")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		before, err := load(list(*a))
		if err != nil {
			return err
		}
		after, err := load(list(*b))
		if err != nil {
			return err
		}
		c, err := report.Compare(before, after, list(*aim))
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, c.Text())
		return err
	}
	return errors.New(usage)
}

func load(dirs []string) ([]report.Launch, error) {
	if len(dirs) == 0 {
		return nil, errors.New(usage)
	}
	return report.Load(dirs...)
}

func list(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
