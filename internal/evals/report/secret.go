package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
)

// KeyVariable is the one place the evals read a model's key from.
const KeyVariable = "MARMOT_EVAL_API_KEY"

// minKey is the shortest key taken: a shorter one would be found in ordinary text, so no result could be written.
const minKey = 16

// ErrHoldsKey is text or a file that holds the model's key, and so is never written or printed.
var ErrHoldsKey = errors.New("it holds the model's key")

// Secret is the model's key as something to look for in whatever is about to be written. It never shows the key, however it is printed.
type Secret struct{ forms [][]byte }

// NewSecret takes a key to look for, or none for a model that needs none.
func NewSecret(key string) (Secret, error) {
	if key == "" {
		return Secret{}, nil
	}
	if len(key) < minKey {
		return Secret{}, fmt.Errorf("%s is shorter than %d characters, so it is no real key and would be found in ordinary text: leave it unset for a server that needs none", KeyVariable, minKey)
	}
	// As it is, as JSON writes it with and without HTML's characters escaped, and as an address does
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(key); err != nil {
		return Secret{}, errors.New("the model's key is not text")
	}
	escaped, err := json.Marshal(key)
	if err != nil {
		return Secret{}, errors.New("the model's key is not text")
	}
	inner := func(b []byte) []byte {
		b = bytes.TrimSuffix(b, []byte("\n"))
		return b[1 : len(b)-1]
	}
	s := Secret{}
	for _, form := range [][]byte{[]byte(key), inner(plain.Bytes()), inner(escaped), []byte(url.QueryEscape(key)), []byte(url.PathEscape(key))} {
		if !slices.ContainsFunc(s.forms, func(f []byte) bool { return bytes.Equal(f, form) }) {
			s.forms = append(s.forms, form)
		}
	}
	return s, nil
}

// In reports whether text holds the key.
func (s Secret) In(b []byte) bool {
	return slices.ContainsFunc(s.forms, func(f []byte) bool { return bytes.Contains(b, f) })
}

func (Secret) String() string   { return "(not shown)" }
func (Secret) GoString() string { return "(not shown)" }
