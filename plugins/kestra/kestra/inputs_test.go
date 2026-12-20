package kestra

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ptr[T any](v T) *T { return &v }

var declaredInputs = []flowInput{
	{ID: "s", Type: "STRING", Required: ptr(false), MaxLength: ptr(5)},
	{ID: "n", Type: "INT", Required: ptr(false), Min: ptr(1.0), Max: ptr(10.0)},
	{ID: "f", Type: "FLOAT", Required: ptr(false)},
	{ID: "b", Type: "BOOL", Required: ptr(false)},
	{ID: "sel", Type: "SELECT", Required: ptr(false), Values: []string{"eu", "us"}},
	{ID: "multi", Type: "MULTISELECT", Required: ptr(false), Values: []string{"a", "b"}},
	{ID: "d", Type: "DATE", Required: ptr(false)},
	{ID: "dt", Type: "DATETIME", Required: ptr(false)},
	{ID: "tm", Type: "TIME", Required: ptr(false)},
	{ID: "dur", Type: "DURATION", Required: ptr(false)},
	{ID: "j", Type: "JSON", Required: ptr(false)},
	{ID: "arr", Type: "ARRAY", Required: ptr(false)},
	{ID: "mail", Type: "EMAIL", Required: ptr(false)},
	{ID: "uri", Type: "URI", Required: ptr(false)},
	{ID: "file", Type: "FILE", Required: ptr(false)},
	{ID: "secret", Type: "SECRET", Required: ptr(false)},
	{ID: "withdefault", Type: "STRING", Defaults: "x"},
}

func TestParseInputs(t *testing.T) {
	form, err := parseInputs(`{"s":"abc","n":3,"f":1.5,"b":true,"sel":"us","multi":["b","a"],"d":"2026-01-31","dt":"2026-01-31T06:00:00Z","tm":"06:00","dur":"PT15M","j":{"k": [1, 2]},"arr":[1,"x"],"mail":"a@b.co","uri":"s3://b/k"}`, declaredInputs)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"s": "abc", "n": "3", "f": "1.5", "b": "true", "sel": "us", "multi": `["b","a"]`, "d": "2026-01-31",
		"dt": "2026-01-31T06:00:00Z", "tm": "06:00", "dur": "PT15M", "j": `{"k":[1,2]}`, "arr": `[1,"x"]`, "mail": "a@b.co", "uri": "s3://b/k",
	}, formMap(form))
	assert.Equal(t, "arr", form[0][0], "fields are sorted by input ID")

	form, err = parseInputs("", declaredInputs)
	require.NoError(t, err)
	assert.Empty(t, form)
}

func TestParseInputsRefusals(t *testing.T) {
	cases := map[string]string{
		"not an object":    `[1]`,
		"two objects":      `{} {}`,
		"undeclared":       `{"nope": 1}`,
		"too long":         `{"s": "abcdef"}`,
		"string for int":   `{"n": "3"}`,
		"fraction for int": `{"n": 2.5}`,
		"below min":        `{"n": 0}`,
		"above max":        `{"n": 11}`,
		"string for bool":  `{"b": "true"}`,
		"not a choice":     `{"sel": "asia"}`,
		"multi not choice": `{"multi": ["c"]}`,
		"bad date":         `{"d": "31/01/2026"}`,
		"bad datetime":     `{"dt": "2026-01-31 06:00"}`,
		"bad duration":     `{"dur": "15 minutes"}`,
		"empty duration":   `{"dur": "P"}`,
		"nested array":     `{"arr": [[1]]}`,
		"bad email":        `{"mail": "nobody"}`,
		"relative uri":     `{"uri": "/x"}`,
		"file":             `{"file": "x"}`,
		"secret":           `{"secret": "hunter2"}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := parseInputs(raw, declaredInputs)
			require.Error(t, err)
			assert.True(t, errors.Is(err, errRefused))
		})
	}

	_, err := parseInputs(`{}`, []flowInput{{ID: "must", Type: "STRING"}})
	assert.ErrorContains(t, err, `input "must" is required and has no default`)
}
