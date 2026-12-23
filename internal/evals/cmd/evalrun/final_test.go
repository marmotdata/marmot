//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/evals/report"
)

const twoModels = "# models\nclaude-a input=1 output=5 key=KEY_A\n\nb:32k input=1 output=2 url=https://models.example/v1 key=KEY_B\n"

// lab is a machine on which every launch costs a dollar of its limit or what is left of it, except the ones that go wrong.
type lab struct {
	t   *testing.T
	out string
	env map[string]string
	day time.Time
	// launches are the environments of the launches so far
	launches []map[string]string
	// at goes wrong with the launch of that number, counted from 1
	at map[int]func(dir string, meta *report.Meta) error
	// cutShort is the number of the launch whose run is cut short
	cutShort int
}

func newLab(t *testing.T, models string) *lab {
	path := filepath.Join(t.TempDir(), "models")
	require.NoError(t, os.WriteFile(path, []byte(models), 0o600))
	return &lab{t: t, out: filepath.Join(t.TempDir(), "out"), day: time.Date(2026, 12, 23, 23, 0, 0, 0, time.UTC),
		env: map[string]string{"models": path, "KEY_A": "made-up-key-a", "KEY_B": "made-up-key-b", "MARMOT_EVAL_MAX_USD": "100"}, at: map[int]func(string, *report.Meta) error{}}
}

func (l *lab) run(ctx context.Context) (said string, err error) {
	var out strings.Builder
	r := runner{out: &out, get: func(name string) string { return l.env[name] }, now: func() time.Time { return l.day }, start: func(_ context.Context, added []string, _ string, args ...string) error {
		env := map[string]string{}
		for _, line := range added {
			name, value, _ := strings.Cut(line, "=")
			env[name] = value
		}
		if slices.Contains(args, "up") {
			require.NoError(l.t, os.MkdirAll(args[len(args)-1], 0o700))
			return os.WriteFile(filepath.Join(args[len(args)-1], "stack.env"), nil, 0o600)
		}
		dir := env["MARMOT_EVAL_OUT"]
		if dir == "" {
			return nil
		}
		l.launches = append(l.launches, env)
		meta := report.Meta{Suite: "chat", Model: env["MARMOT_EVAL_MODEL"], Finished: true, USD: 1}
		var failed error
		if wrong := l.at[len(l.launches)]; wrong != nil {
			failed = wrong(dir, &meta)
		}
		d, err := report.Create(dir, report.Secret{})
		require.NoError(l.t, err)
		require.NoError(l.t, d.Save(meta, []report.Result{{Case: filepath.Base(dir), Run: 1, Passed: true, Hit: true, CutShort: len(l.launches) == l.cutShort}}))
		return failed
	}}
	err = r.run(ctx, []string{"-final", l.env["models"], "-out", l.out, "-rounds", "2"})
	return out.String(), err
}

func (l *lab) models() (out []string) {
	for _, env := range l.launches {
		out = append(out, env["MARMOT_EVAL_MODEL"])
	}
	return slices.Compact(out)
}

func TestAFinalRunAsksEveryModelOnceBeforeAnyTwice(t *testing.T) {
	l := newLab(t, twoModels)
	said, err := l.run(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"claude-a", "b:32k", "claude-a", "b:32k"}, l.models())
	require.Len(t, l.launches, 16)
	a, b := l.launches[0], l.launches[4]
	require.Equal(t, []string{"made-up-key-a", "", "", "beside", "1", ""}, []string{a["MARMOT_EVAL_API_KEY"], a["KEY_A"], a["KEY_B"], a["MARMOT_EVAL_STYLES"], a["MARMOT_EVAL_RUNS"], a["MARMOT_EVAL_BASE_URL"]})
	require.Equal(t, []string{"made-up-key-b", "", "https://models.example/v1", "2"}, []string{b["MARMOT_EVAL_API_KEY"], b["KEY_A"], b["MARMOT_EVAL_BASE_URL"], b["MARMOT_EVAL_PRICE_OUTPUT"]})
	require.Equal(t, 1, strings.Count(said, "The results are in"), "one table")
	require.Contains(t, said, "$16.00 of $100.00 is spent")
	require.NotContains(t, said, "made-up-key")

	said, err = l.run(t.Context())
	require.NoError(t, err)
	require.Len(t, l.launches, 16, "a run that is complete asks nothing more")
	require.Contains(t, said, "$16.00 of $100.00 is spent")
}

func TestTheLimitOfAFinalRunHoldsAcrossStops(t *testing.T) {
	l := newLab(t, twoModels)
	l.env["MARMOT_EVAL_MAX_USD"] = "6"
	said, err := l.run(t.Context())
	require.NoError(t, err)
	require.Len(t, l.launches, 6)
	require.Contains(t, said, "3 of 4 rounds are not complete")
	left := func(i int) string { return l.launches[i]["MARMOT_EVAL_MAX_USD"] }
	require.Equal(t, []string{"6", "3", "2", "1"}, []string{left(0), left(3), left(4), left(5)})

	_, err = l.run(t.Context())
	require.NoError(t, err)
	require.Len(t, l.launches, 6, "what was spent before the stop still counts")

	l.env["MARMOT_EVAL_MAX_USD"] = "7.5"
	_, err = l.run(t.Context())
	require.NoError(t, err)
	require.Equal(t, "1.5", left(6))
	require.Equal(t, filepath.Join(l.out, "1", "b_32k"), l.launches[6]["MARMOT_EVAL_ASKED"], "what has an answer is not asked again")
	require.Equal(t, filepath.Join(l.out, "1", "b_32k", "2", "chat-laundry"), l.launches[6]["MARMOT_EVAL_OUT"])
}

func TestAFinalRunGoesOnAfterAStop(t *testing.T) {
	l := newLab(t, twoModels)
	ctx, cancel := context.WithCancel(t.Context())
	l.at[2] = func(_ string, meta *report.Meta) error {
		cancel()
		meta.Finished = false
		return errors.New("signal: interrupt")
	}
	_, err := l.run(ctx)
	require.ErrorContains(t, err, "the same command carries on")
	require.Len(t, l.launches, 2)
	said, err := l.run(t.Context())
	require.NoError(t, err)
	require.Len(t, l.launches, 2+16)
	require.NotContains(t, said, "not complete")

	l = newLab(t, twoModels)
	l.at[1] = func(string, *report.Meta) error { return errors.New("exit status 1") }
	_, err = l.run(t.Context())
	require.NoError(t, err)
	require.Len(t, l.launches, 1+12+4, "the others are asked all the same, and it once more after them")

	l = newLab(t, twoModels)
	l.at[1] = func(string, *report.Meta) error { return errors.New("exit status 1") }
	l.at[14] = l.at[1]
	said, err = l.run(t.Context())
	require.ErrorContains(t, err, "round 1 of claude-a")
	require.Len(t, l.launches, 14)
	require.Contains(t, said, "1 of 4 rounds are not complete")
}

func TestARoundWithARunCutShortIsNotDone(t *testing.T) {
	l := newLab(t, "claude-a input=1 output=5 key=KEY_A\n")
	l.cutShort = 4
	said, err := l.run(t.Context())
	require.NoError(t, err)
	require.Contains(t, said, "1 of 2 rounds are not complete")
	_, err = l.run(t.Context())
	require.NoError(t, err)
	require.Len(t, l.launches, 8+4)
}

func TestADirectoryIsOfTheSameCases(t *testing.T) {
	l := newLab(t, twoModels)
	l.env["MARMOT_EVAL_SET"] = "tuning"
	_, err := l.run(t.Context())
	require.NoError(t, err)
	l.env["MARMOT_EVAL_SET"] = "all"
	_, err = l.run(t.Context())
	require.ErrorContains(t, err, "started for other cases")
	require.Len(t, l.launches, 16)
}

func TestARoundThatMidnightStoppedGoesOnWithANewStack(t *testing.T) {
	l := newLab(t, twoModels)
	l.at[2] = func(_ string, meta *report.Meta) error {
		l.day = l.day.Add(2 * time.Hour)
		meta.DayOver, meta.NotRun = true, 3
		return nil
	}
	_, err := l.run(t.Context())
	require.NoError(t, err)
	require.Len(t, l.launches, 4+16)
	require.Equal(t, filepath.Join(l.out, "1", "claude-a", "2", "chat-laundry"), l.launches[4]["MARMOT_EVAL_OUT"])
}

func TestAFileOfModelsThatCannotWorkStartsNothing(t *testing.T) {
	for want, models := range map[string]string{
		"names no model":                "# none\n",
		"never the key itself":          "claude-a input=1 output=5 key=sk-made-up-key\n",
		"is empty":                      "claude-a input=1 output=5 key=KEY_C\n",
		"a setting that is none of":     "claude-a input=1 output=5 sk-made-up-key\n",
		"MARMOT_EVAL_PRICE_OUTPUT":      "claude-a input=1 key=KEY_A\n",
		"needs key=":                    "claude-a input=1 output=5\n",
		"with the name of the variable": "b input=1 output=5 url=https://models.example/v1\n",
		"input is not an amount":        "claude-a input=sk-made-up-key output=5 key=KEY_A\n",
		"twice":                         twoModels + "claude-a input=1 output=5 key=KEY_A\n",
	} {
		l := newLab(t, models)
		said, err := l.run(t.Context())
		require.ErrorContains(t, err, want)
		require.NotContains(t, said+err.Error(), "made-up-key")
		require.Empty(t, l.launches)
	}
	l := newLab(t, "b input=1 output=5 url=https://models.example/v1\n")
	l.env["MARMOT_EVAL_API_KEY"] = "made-up-key-of-another"
	_, err := l.run(t.Context())
	require.ErrorContains(t, err, "needs key=", "a key goes to no address it was not named for")
	l = newLab(t, twoModels)
	for _, limit := range []string{"", "0", "NaN", "abc"} {
		l.env["MARMOT_EVAL_MAX_USD"] = limit
		_, err := l.run(t.Context())
		require.ErrorContains(t, err, "MAX_USD", limit)
	}
	l = newLab(t, "gpt-oss-32k:latest\n")
	_, err = l.run(t.Context())
	require.NoError(t, err)
	require.Len(t, l.launches, 8)
	require.Equal(t, "", l.launches[0]["MARMOT_EVAL_MAX_USD"], "a model of this machine without prices costs nothing: "+strconv.Itoa(len(l.launches)))
}
