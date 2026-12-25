package fault_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/fault"
)

// logged is what is logged from now on.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&b)
	t.Cleanup(func() { log.Logger = before })
	return &b
}

// lines are what was logged.
func lines(t *testing.T, b *bytes.Buffer) []map[string]string {
	t.Helper()
	var out []map[string]string
	for dec := json.NewDecoder(b); dec.More(); {
		var line map[string]string
		require.NoError(t, dec.Decode(&line))
		out = append(out, line)
	}
	return out
}

func breaksHere() error { panic("SELECT card FROM people WHERE name = 'Ada'") }

func TestAPanicIsAnErrorAndLoggedOnce(t *testing.T) {
	b := logged(t)
	err := fault.Try(fault.About{"task": "sweep"}, "A task failed", breaksHere)
	require.ErrorIs(t, err, fault.Err)
	assert.NotContains(t, b.String(), "Ada", "what a panic says can be a person's")
	got := lines(t, b)
	require.Len(t, got, 1)
	assert.Equal(t, "error", got[0]["level"])
	assert.Equal(t, "sweep", got[0]["task"])
	assert.Equal(t, "A task failed", got[0]["message"])
	assert.Equal(t, "string", got[0]["panic"])
	assert.Contains(t, got[0]["stack"], "breaksHere", "the stack leads to where it happened")
}

func TestTheRuntimesOwnWordsAreLogged(t *testing.T) {
	b := logged(t)
	var none []int
	require.ErrorIs(t, fault.Try(nil, "x", func() error { none[3]++; return nil }), fault.Err)
	assert.Contains(t, lines(t, b)[0]["panic"], "index out of range [3]")
}

func TestWithoutAPanicNothingChanges(t *testing.T) {
	b := logged(t)
	mine := errors.New("mine")
	require.Equal(t, mine, fault.Try(nil, "x", func() error { return mine }))
	require.NoError(t, fault.Try(nil, "x", func() error { return nil }))
	func() { defer fault.Caught(nil, "x", func() { t.Error("it ran") }) }()
	assert.Empty(t, b.String())
}

func TestAPanicWhileTidyingUpIsCaughtAndTheRestRuns(t *testing.T) {
	b := logged(t)
	ran := false
	func() {
		defer fault.Caught(nil, "x", func() { panic("again") }, func() { ran = true })
		panic("first")
	}()
	assert.True(t, ran)
	assert.Equal(t, 2, strings.Count(b.String(), `"stack"`))
}
