//go:build unix

// Command stack brings up everything one launch of the evals asks questions of, and takes it down again: a Marmot built from this checkout with its own Postgres, and a Postgres for each business, seeded, catalogued by the PostgreSQL plugin and open to queries. All of it is throwaway, on ports of its own, so launches side by side never meet.
//
//	go run ./internal/evals/stack up -out DIR [-seed DIR]... [-number N] [-name NAME]
//	go run ./internal/evals/stack down -out DIR
//
// It needs Docker and Go, and leaves these files in the output directory:
//
//	stack.json          where each part is, with the credentials of this stack alone
//	stack.env           the same for the chat suite: MARMOT_EVAL_URL, MARMOT_EVAL_TOKEN and MARMOT_TEST_POSTGRES_DSN
//	truth/<seed>.json   every right answer, second reading and named mistake
//	vars/<seed>.json    the figures alone by name, for MARMOT_EVAL_VARS
//	marmot.log          the server's log
//
// With MARMOT_EVAL_MODEL set, the server gets that model for its agents, by the same MARMOT_EVAL_PROTOCOL, MARMOT_EVAL_BASE_URL and MARMOT_EVAL_CONTEXT as the chat suite. It is told only the name of the variable that holds the key, MARMOT_EVAL_API_KEY, and nothing here reads or writes the key.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	// Whoever reads the output may be gone after an interrupt, and the stack is to be taken down all the same
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := command(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "stack:", err)
		stop()
		os.Exit(1) //nolint:gocritic // exitAfterDefer: stop has run
	}
}

func command(ctx context.Context, args []string) error {
	usage := errors.New("usage: stack up|down -out DIR")
	if len(args) == 0 {
		return usage
	}
	flags := flag.NewFlagSet("stack "+args[0], flag.ContinueOnError)
	o := options{day: time.Now().UTC()}
	flags.StringVar(&o.out, "out", "", "the directory for this stack's files (required)")
	if args[0] == "up" {
		flags.Func("seed", "a seed's directory, once for each business; default the ones in internal/evals/seeds", func(dir string) error { o.seeds = append(o.seeds, dir); return nil })
		flags.IntVar(&o.number, "number", 1, "the seed number: another one gives other figures")
		flags.StringVar(&o.name, "name", "marmot-eval-"+random(4), "what the names of the containers start with")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if o.out == "" || flags.NArg() > 0 {
		return usage
	}
	switch args[0] {
	case "up":
		return up(ctx, o)
	case "down":
		return down(o.out)
	}
	return usage
}
