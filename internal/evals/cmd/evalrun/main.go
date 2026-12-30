//go:build unix

// Command evalrun asks one model the chat and the agent cases of both businesses and prints one table. It brings up a stack of its own for that and takes it down again. make evals starts it.
//
//	MARMOT_EVAL_MODEL=... go run ./internal/evals/cmd/evalrun -out DIR [-stack DIR] [-suites chat,agents] [-keep]
//	MARMOT_EVAL_MAX_USD=... go run ./internal/evals/cmd/evalrun -final MODELS -out DIR [-rounds 3]
//
// The second asks every model of a file everything, as final.go has it.
//
// Every other setting is one of the suites' own, as internal/core/assistant/evals has them. The one that differs is MARMOT_EVAL_MAX_USD, which holds here for all the launches together. Before anything is started, it refuses an address that may cost money without prices and that limit, and a stack of another day or model.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/marmotdata/marmot/internal/evals/report"
	"github.com/marmotdata/marmot/internal/evals/spend"
)

func main() {
	// Whoever reads the output may be gone after an interrupt, and the stack is to be taken down all the same
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	r := runner{get: os.Getenv, now: time.Now, start: start, out: os.Stdout}
	err := r.run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "evalrun:", err)
		os.Exit(1)
	}
}

// runner is one run, with what it takes from outside.
type runner struct {
	get   func(string) string
	now   func() time.Time
	start func(ctx context.Context, env []string, name string, args ...string) error
	out   io.Writer
	// quiet leaves the table to whoever started the run
	quiet bool
}

// start runs a command in the foreground with more in its environment.
func start(ctx context.Context, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: go with arguments from here
	cmd.Env = append(append(os.Environ(), "GOWORK=off"), env...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	// go does not pass an interrupt on to what it runs, so the command has a group of its own and all of it is told
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) }
	cmd.WaitDelay = 2 * time.Minute
	return cmd.Run()
}

// part is one launch: a suite on one business.
type part struct{ suite, test, seed string }

func (p part) name() string { return p.suite + "-" + p.seed }

func (r runner) say(format string, args ...any) { _, _ = fmt.Fprintf(r.out, format+"\n", args...) }

func (r runner) run(ctx context.Context, args []string) (err error) {
	flags := flag.NewFlagSet("evalrun", flag.ContinueOnError)
	out := flags.String("out", "", "the directory for the results (required), which must hold none yet")
	stack := flags.String("stack", "", "the directory of a stack that is up, in place of one of its own")
	suites := flags.String("suites", "chat,agents", "which suites to run")
	models := flags.String("final", "", "a file of models to ask everything, in place of the one model")
	rounds := flags.Int("rounds", 3, "how often each of them is asked everything")
	keep := flags.Bool("keep", false, "leave its own stack up, in stack under the results")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *models != "" {
		if *stack != "" || *keep {
			return errors.New("-final brings up stacks of its own and takes them down: leave out -stack and -keep")
		}
		return r.final(ctx, *models, *out, *suites, *rounds)
	}
	parts, err := partsOf(*suites)
	if err != nil {
		return err
	}
	model := r.get("MARMOT_EVAL_MODEL")
	if model == "" || *out == "" || flags.NArg() > 0 {
		return errors.New("set MARMOT_EVAL_MODEL and -out")
	}
	if *out, err = filepath.Abs(*out); err != nil {
		return err
	}
	for _, p := range parts {
		if _, err := os.Stat(filepath.Join(*out, p.name())); err == nil {
			return fmt.Errorf("%s already holds results: name another directory", *out)
		}
	}
	_, address := spend.Address(r.get)
	prices, err := spend.ReadPricing(r.get, address)
	if err != nil {
		return fmt.Errorf("%w (make evals has them as PRICE_INPUT, PRICE_OUTPUT and MAX_USD)", err)
	}
	if !spend.Local(address) && r.get(report.KeyVariable) == "" {
		return fmt.Errorf("the model is not on this machine or a private address, so it needs its key in %s", report.KeyVariable)
	}
	if *stack != "" {
		if *stack, err = filepath.Abs(*stack); err != nil {
			return err
		}
		if err := r.usable(*stack, model, address); err != nil {
			return err
		}
	} else if _, err := os.Stat(filepath.Join(*out, "stack", "stack.json")); err == nil {
		return fmt.Errorf("a stack is up in %s: use it with -stack (STACK of make evals), or take it down with go run ./internal/evals/stack down -out %[1]s", filepath.Join(*out, "stack"))
	}
	if err := r.start(ctx, []string{"MARMOT_EVAL_SUITES=" + *suites}, "go", "test", "-tags", "eval", "-run", "^TestEvalSettings$", "-count=1", "./internal/core/assistant/evals"); err != nil {
		return fmt.Errorf("the settings do not work, so nothing was started: %w", err)
	}
	switch {
	case prices.Max > 0:
		r.say("%s: at most $%.2f for these %d launches together. What is under way when the limit is reached is finished, so it may end a little over.", model, prices.Max, len(parts))
	case prices.Input > 0:
		r.say("%s: it runs here or at a private address and has prices, so its cost is counted, with no limit.", model)
	default:
		r.say("%s: it runs here or at a private address and has no prices, so nothing is counted as cost.", model)
	}

	if err := os.MkdirAll(*out, 0o750); err != nil {
		return err
	}
	if *stack == "" {
		*stack = filepath.Join(*out, "stack")
		// Also after a failure or an interrupt, when some of it may be up
		if !*keep {
			defer func() {
				err = errors.Join(err, r.start(context.WithoutCancel(ctx), nil, "go", "run", "./internal/evals/stack", "down", "-out", *stack))
			}()
		}
		if err := r.start(ctx, nil, "go", "run", "./internal/evals/stack", "up", "-out", *stack); err != nil {
			return fmt.Errorf("bringing up the stack: %w", err)
		}
	}
	var failed error
	spent := 0.0
	for i, p := range parts {
		if prices.Max > 0 && spent >= prices.Max {
			r.say("stopping at the limit: $%.4f spent, with %d of %d launches not started", spent, len(parts)-i, len(parts))
			break
		}
		env, err := r.settings(*stack, *out, p)
		if err != nil {
			return err
		}
		if prices.Max > 0 {
			env = append(env, "MARMOT_EVAL_MAX_USD="+strconv.FormatFloat(prices.Max-spent, 'f', -1, 64))
		}
		r.say("%s on %s", p.suite, p.seed)
		failed = r.start(ctx, env, "go", "test", "-tags", "eval", "-run", "^"+p.test+"$", "-count=1", "-timeout", "24h", "-v", "./internal/core/assistant/evals")
		usd, err := spentBy(filepath.Join(*out, p.name()))
		if failed != nil {
			failed = fmt.Errorf("%s on %s: %w", p.suite, p.seed, failed)
			break
		}
		if err != nil {
			return err
		}
		spent += usd
	}
	if ctx.Err() != nil {
		failed = errors.Join(errors.New("interrupted"), failed)
	}
	if r.quiet {
		return failed
	}
	// What there is of a run that failed is worth its table too
	launches, err := report.Load(*out)
	if err != nil {
		return errors.Join(failed, fmt.Errorf("no case was run: %w", err))
	}
	r.say("\n%s\nThe results are in %s", report.Summarise(launches).Text(r.get("MARMOT_EVAL_SET") != "tuning"), *out)
	return failed
}

func partsOf(suites string) ([]part, error) {
	tests := map[string]string{"chat": "TestAssistantEval", "agents": "TestAgentEval"}
	var parts []part
	for suite := range strings.SplitSeq(suites, ",") {
		test, ok := tests[suite]
		if !ok {
			return nil, fmt.Errorf("no suite is called %q: they are chat and agents", suite)
		}
		if slices.ContainsFunc(parts, func(p part) bool { return p.suite == suite }) {
			return nil, fmt.Errorf("the suite %s is named twice", suite)
		}
		for _, seed := range []string{"laundry", "boathire"} {
			parts = append(parts, part{suite, test, seed})
		}
	}
	return parts, nil
}

// usable says why a stack that is up cannot be used today for this model.
func (r runner) usable(dir, model, address string) error {
	b, err := os.ReadFile(filepath.Join(dir, "stack.json")) //nolint:gosec // G304: a directory whoever runs the evals chose
	if err != nil {
		return fmt.Errorf("no stack is up in %s: %w", dir, err)
	}
	var s struct{ Day, Model, Asks string }
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("%s says nothing that can be read of its stack: %w", filepath.Join(dir, "stack.json"), err)
	}
	if today := r.now().UTC().Format(time.DateOnly); s.Day != today {
		return fmt.Errorf("the stack in %s is of another day: it was seeded for %s and today is %s in UTC, so its right answers are right no more. Take it down and bring up a new one, or leave it out and one is brought up for this run", dir, s.Day, today)
	}
	if s.Model != model {
		return fmt.Errorf("the stack in %s asks %q for its agents, not %q: bring one up for this model", dir, s.Model, model)
	}
	if s.Asks != address {
		return fmt.Errorf("the stack in %s asks for its model at %q, not at %q: bring one up for this address", dir, s.Asks, address)
	}
	return nil
}

// settings is what a launch gets beside the settings that were given.
func (r runner) settings(stack, out string, p part) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(stack, "stack.env")) //nolint:gosec // G304: a directory whoever runs the evals chose
	if err != nil {
		return nil, err
	}
	var env []string
	for line := range strings.Lines(string(raw)) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			env = append(env, name+"="+strings.Trim(value, "'"))
		}
	}
	seed, err := filepath.Abs(filepath.Join("internal", "evals", "seeds", p.seed))
	if err != nil {
		return nil, err
	}
	env = append(env, "MARMOT_EVAL_STACK="+stack, "MARMOT_EVAL_TRUTH="+filepath.Join(stack, "truth", p.seed+".json"), "MARMOT_EVAL_SEED_DIR="+seed, "MARMOT_EVAL_OUT="+filepath.Join(out, p.name()))
	// Ids that are written out are of one suite and business, and an error in the others. A list of them is not.
	if ids := r.get("MARMOT_EVAL_CASES"); ids != "" && !strings.HasPrefix(ids, "@") {
		list := filepath.Join(out, "cases.txt")
		if err := os.WriteFile(list, []byte(ids+"\n"), 0o600); err != nil {
			return nil, err
		}
		env = append(env, "MARMOT_EVAL_CASES=@"+list)
	}
	return env, nil
}

// spentBy is what the launches in a directory cost. One that had no case to run leaves no results and cost nothing.
func spentBy(dir string) (float64, error) {
	launches, err := launchesIn(dir)
	if err != nil {
		return 0, err
	}
	usd := 0.0
	for _, l := range launches {
		usd += l.Meta.USD
	}
	return usd, nil
}

// launchesIn are the launches in a directory, which may hold none or not be there.
func launchesIn(dir string) ([]report.Launch, error) {
	launches, err := report.Load(dir)
	if errors.Is(err, report.ErrNoResults) || errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return launches, err
}
