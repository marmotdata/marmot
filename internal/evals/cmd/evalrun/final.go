//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/marmotdata/marmot/internal/evals/report"
	"github.com/marmotdata/marmot/internal/evals/spend"
)

// A final run asks each model of a file everything, clean and in messy writing, several rounds over, and prints one table of it all. Each round of a model is a run of its own on a stack of its own, in <out>/<round>/<model>/<try>, and all models have a round before any has the next, so that a run the limit ends has them about even. The directory is all it remembers: the same command again counts what is in it as spent and asks only what has no answer yet.

// perModel are the settings that a line of the file gives after the model's name, as in
//
//	claude-haiku-5-5  input=0.10 output=0.50 cache_read=0.01 cache_write=0.125 key=ANTHROPIC_API_KEY
//
// key names the variable that holds the key. Left out, it is MARMOT_EVAL_API_KEY, or none for a model with a url or on this machine, which is never sent the key of another address.
var perModel = map[string]string{
	"input": "MARMOT_EVAL_PRICE_INPUT", "output": "MARMOT_EVAL_PRICE_OUTPUT", "cache_read": "MARMOT_EVAL_PRICE_CACHE_READ", "cache_write": "MARMOT_EVAL_PRICE_CACHE_WRITE",
	"url": "MARMOT_EVAL_BASE_URL", "protocol": "MARMOT_EVAL_PROTOCOL", "context": "MARMOT_EVAL_CONTEXT", "key": report.KeyVariable,
}

var (
	variable = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	notAName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
)

// contender is a model of the file. set has every setting of its own, the empty ones too, so that none is left over from another.
type contender struct {
	name, keyIn string
	set         map[string]string
	priced      bool
}

func (c contender) dir() string { return notAName.ReplaceAllString(c.name, "_") }

// over reads the model's settings before those of the run.
func (c contender) over(get func(string) string) func(string) string {
	return func(name string) string {
		if v, ok := c.set[name]; ok {
			return v
		}
		return get(name)
	}
}

// contenders reads the file. What is wrong with a line is said without its values, since one may be a key that someone wrote there by mistake.
func (r runner) contenders(path string) (out []contender, err error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: a file whoever runs the evals chose
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(raw)) {
		line, _, _ = strings.Cut(line, "#")
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		c := contender{name: words[0], set: map[string]string{"MARMOT_EVAL_MODEL": words[0]}}
		for _, setting := range perModel {
			c.set[setting] = ""
		}
		for _, word := range words[1:] {
			name, value, _ := strings.Cut(word, "=")
			switch setting := perModel[name]; {
			case setting == "":
				return nil, fmt.Errorf("%s has a setting that is none of %s", c.name, strings.Join(slices.Sorted(maps.Keys(perModel)), ", "))
			case name == "key" && !variable.MatchString(value):
				return nil, fmt.Errorf("%s: key is the name of an environment variable, never the key itself", c.name)
			case name == "key":
				c.keyIn = value
			case strings.HasSuffix(setting, "PUT") || strings.Contains(setting, "_CACHE_"):
				if _, err := strconv.ParseFloat(value, 64); err != nil {
					return nil, fmt.Errorf("%s: %s is not an amount in dollars", c.name, name)
				}
				c.set[setting] = value
			default:
				c.set[setting] = value
			}
		}
		_, address := spend.Address(c.over(r.get))
		if c.keyIn == "" && c.set["MARMOT_EVAL_BASE_URL"] == "" && !spend.Local(address) {
			c.keyIn = report.KeyVariable
		}
		if c.keyIn != "" {
			c.set[report.KeyVariable] = r.get(c.keyIn)
		}
		if c.set[report.KeyVariable] == "" && c.keyIn != "" && c.keyIn != report.KeyVariable {
			return nil, fmt.Errorf("%s has its key in %s, which is empty", c.name, c.keyIn)
		}
		if slices.ContainsFunc(out, func(o contender) bool { return o.dir() == c.dir() }) {
			return nil, fmt.Errorf("%s is in %s twice", c.name, path)
		}
		c.priced = c.set["MARMOT_EVAL_PRICE_INPUT"] != "" || !spend.Local(address)
		if !c.priced {
			c.set["MARMOT_EVAL_MAX_USD"] = ""
		}
		if _, err := spend.ReadPricing(c.over(r.get), address); err != nil {
			return nil, fmt.Errorf("%s: %w (input and output on its line)", c.name, err)
		}
		if !spend.Local(address) && c.set[report.KeyVariable] == "" {
			return nil, fmt.Errorf("%s is not on this machine or a private address, so it needs key= with the name of the variable that holds its key", c.name)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s names no model", path)
	}
	return out, nil
}

func (r runner) final(ctx context.Context, models, out, suites string, rounds int) error {
	limit, err := strconv.ParseFloat(r.get("MARMOT_EVAL_MAX_USD"), 64)
	if err != nil || !(limit > 0) || out == "" || rounds < 1 {
		return errors.New("set MARMOT_EVAL_MAX_USD (MAX_USD of make evals-final) to the most that all of it may cost, -out, and -rounds to 1 or more")
	}
	if _, err := partsOf(suites); err != nil {
		return err
	}
	list, err := r.contenders(models)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o750); err != nil {
		return err
	}
	// Two at once would each spend what is left
	lock, err := os.OpenFile(filepath.Join(out, "lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: a directory whoever runs the evals chose
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // G115: a file descriptor
		return fmt.Errorf("another run is under way in %s", out)
	}

	asks := fmt.Sprintf("suites=%s set=%s groups=%s cases=%s\n", suites, r.get("MARMOT_EVAL_SET"), r.get("MARMOT_EVAL_GROUPS"), r.get("MARMOT_EVAL_CASES"))
	if before, err := os.ReadFile(filepath.Join(out, "asks")); err == nil && len(before) > 0 && string(before) != asks { //nolint:gosec // G304: as above
		return fmt.Errorf("%s was started for other cases (%s): name another directory", out, strings.TrimSpace(string(before)))
	} else if err := os.WriteFile(filepath.Join(out, "asks"), []byte(asks), 0o600); err != nil {
		return err
	}

	var failed error
	var left int
	// What went wrong is tried once more at the end, since much of it has passed by then, such as a port that was taken
	for range 2 {
		now, err := r.rounds(ctx, list, out, suites, rounds, limit)
		if left = now; left == 0 {
			failed = nil
		} else if err != nil {
			failed = err
		}
		if failed == nil || ctx.Err() != nil {
			break
		}
	}
	if ctx.Err() != nil {
		return errors.Join(errors.New("interrupted: the same command carries on"), failed)
	}
	launches, err := report.Load(out)
	if err != nil {
		return errors.Join(failed, err)
	}
	spent, err := spentBy(out)
	if err != nil {
		return errors.Join(failed, err)
	}
	r.say("\n%s\n$%.2f of $%.2f is spent. The results are in %s", report.Summarise(launches).Text(r.get("MARMOT_EVAL_SET") != "tuning"), spent, limit, out)
	if n, err := entries(out, launches); err != nil {
		failed = errors.Join(failed, err)
	} else if n > 0 {
		r.say("%d knowledge entries wait for a person to read them in %s", n, filepath.Join(out, "entries.md"))
	}
	if left > 0 {
		r.say("%d of %d rounds are not complete: the same command carries on, with a higher limit if it was reached.", left, rounds*len(list))
	}
	return failed
}

// rounds asks for every round that is not done yet, and counts those that still are not.
func (r runner) rounds(ctx context.Context, list []contender, out, suites string, rounds int, limit float64) (left int, failed error) {
	for round := 1; round <= rounds; round++ {
		for _, c := range list {
			done, err := r.round(ctx, c, list, out, suites, round, limit)
			if err != nil {
				failed = errors.Join(failed, fmt.Errorf("round %d of %s: %w", round, c.name, err))
			}
			if !done {
				left++
			}
			if ctx.Err() != nil {
				return left, failed
			}
		}
	}
	return left, failed
}

// round asks one model everything once, or what is left of it. It is done once a run of it ends with nothing left out.
func (r runner) round(ctx context.Context, c contender, all []contender, out, suites string, round int, limit float64) (done bool, err error) {
	dir := filepath.Join(out, strconv.Itoa(round), c.dir())
	mark := filepath.Join(dir, "done")
	if _, err := os.Stat(mark); err == nil {
		return true, nil
	}
	today := func() string { return r.now().UTC().Format(time.DateOnly) }
	for {
		spent, err := spentBy(out)
		if err != nil {
			return false, err
		}
		if c.priced && spent >= limit {
			r.say("round %d of %s waits: $%.2f of $%.2f is spent", round, c.name, spent, limit)
			return false, nil
		}
		settings, err := c.settings(all, dir, limit-spent)
		if err != nil {
			return false, err
		}
		one := runner{now: r.now, out: r.out, quiet: true, get: contender{set: settings}.over(r.get)}
		one.start = func(ctx context.Context, env []string, name string, args ...string) error {
			var own []string
			for name, value := range settings {
				own = append(own, name+"="+value)
			}
			return r.start(ctx, append(own, env...), name, args...)
		}
		at := ""
		for try := 1; at == ""; try++ {
			if name := filepath.Join(dir, strconv.Itoa(try)); !exists(name) {
				at = name
			}
		}
		if err := os.MkdirAll(at, 0o750); err != nil {
			return false, err
		}
		started := today()
		r.say("\nround %d of %s, with $%.2f of $%.2f spent", round, c.name, spent, limit)
		failed := one.run(ctx, []string{"-out", at, "-suites", suites})
		launches, err := launchesIn(at)
		if err != nil {
			return false, errors.Join(failed, err)
		}
		if spent, err = spentBy(out); err != nil {
			return false, errors.Join(failed, err)
		}
		whole := !slices.ContainsFunc(launches, func(l report.Launch) bool {
			return l.Meta.NotRun > 0 || slices.ContainsFunc(l.Results, func(r report.Result) bool { return r.CutShort })
		})
		if failed == nil && whole && (!c.priced || spent < limit) {
			return true, os.WriteFile(mark, nil, 0o600)
		}
		// The answers of a seed hold for its day, so what midnight stopped goes on at once with a new one
		if ctx.Err() != nil || today() == started {
			return false, failed
		}
	}
}

// settings are what a round of the model is started with: once every case that dir has no answer to, for what is left of the money.
func (c contender) settings(all []contender, dir string, left float64) (map[string]string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]string{"MARMOT_EVAL_RUNS": "1", "MARMOT_EVAL_STYLES": "beside", "MARMOT_EVAL_ASKED": dir, "MARMOT_EVAL_MAX_USD": strconv.FormatFloat(left, 'f', -1, 64)}
	// No launch is given the key of another model
	for _, other := range all {
		if other.keyIn != "" {
			out[other.keyIn] = ""
		}
	}
	maps.Copy(out, c.set)
	return out, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
