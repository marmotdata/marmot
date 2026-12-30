package report

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// madeUp is no key of anything. It has the characters that JSON and addresses write in other ways.
const madeUp = `made-up<key>&for/this+test="only"`

func TestAFileThatHoldsTheKeyIsNeverWritten(t *testing.T) {
	secret, err := NewSecret(madeUp)
	require.NoError(t, err)
	inJSON, err := json.Marshal(map[string]string{"error": "Bearer " + madeUp})
	require.NoError(t, err)
	for name, b := range map[string][]byte{
		"as it is":      []byte("401: " + madeUp + " is not valid"),
		"in JSON":       inJSON,
		"in an address": []byte("https://example.org/?key=" + url.QueryEscape(madeUp)),
		"in a path":     []byte("https://example.org/" + url.PathEscape(madeUp)),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			d, err := Create(dir, secret)
			require.NoError(t, err)
			err = d.Write("server.log", b)
			require.ErrorIs(t, err, ErrHoldsKey)
			require.NotContains(t, err.Error(), madeUp)
			require.NoFileExists(t, filepath.Join(dir, "server.log"))
		})
	}
}

func TestSavingResultsThatHoldTheKeyWritesNeitherFile(t *testing.T) {
	secret, err := NewSecret(madeUp)
	require.NoError(t, err)
	dir := t.TempDir()
	d, err := Create(dir, secret)
	require.NoError(t, err)
	require.NoError(t, d.Save(Meta{Model: "one"}, []Result{{Case: "c", Reply: "fine"}}))
	before, err := os.ReadFile(filepath.Join(dir, ResultsFile))
	require.NoError(t, err)

	require.ErrorIs(t, d.Save(Meta{Model: "two"}, []Result{{Case: "c", Reply: "the key is " + madeUp}}), ErrHoldsKey)
	after, err := os.ReadFile(filepath.Join(dir, ResultsFile))
	require.NoError(t, err)
	require.Equal(t, before, after)
	launches, err := Load(dir)
	require.NoError(t, err)
	require.Equal(t, "one", launches[0].Meta.Model)
}

func TestTheKeyIsNeverShown(t *testing.T) {
	secret, err := NewSecret(madeUp)
	require.NoError(t, err)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		require.Equal(t, "(not shown)", fmt.Sprintf(verb, secret))
	}
}

func TestAKeyTooShortToLookForIsRefused(t *testing.T) {
	_, err := NewSecret("ollama")
	require.ErrorContains(t, err, KeyVariable)
	require.NotContains(t, err.Error(), "ollama")
}

func TestWithoutAKeyEverythingIsWritten(t *testing.T) {
	secret, err := NewSecret("")
	require.NoError(t, err)
	require.False(t, secret.In([]byte("anything")))
	require.False(t, secret.In(nil))
}
