package kestra

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"time"
)

const (
	// maxInputsLength bounds the inputs parameter, a JSON object of input ID to value.
	maxInputsLength = 8192
	maxInputs       = 64
)

var durationPattern = regexp.MustCompile(`^-?P(?:\d+(?:\.\d+)?[YMWD])*(?:T(?:\d+(?:\.\d+)?[HMS])+)?$`)

// supportedInputTypes are the input types trigger_execution fills. FILE needs an upload, SECRET would pass a secret through a tool parameter and the approval that shows it, and YAML, ION and FORM take free structure, so a flow needing one of them is started from Kestra itself.
var supportedInputTypes = []string{"STRING", "EMAIL", "URI", "INT", "FLOAT", "BOOL", "BOOLEAN", "SELECT", "ENUM", "MULTISELECT", "DATE", "DATETIME", "TIME", "DURATION", "JSON", "ARRAY"}

// parseInputs checks the inputs parameter against the inputs the flow declares and returns them as Kestra's form fields, sorted by input ID so equal inputs give an equal precondition.
func parseInputs(raw string, declared []flowInput) ([][2]string, error) {
	values := map[string]json.RawMessage{}
	if raw != "" {
		dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
		dec.UseNumber()
		var obj map[string]json.RawMessage
		if err := dec.Decode(&obj); err != nil || obj == nil {
			return nil, refuse("inputs must be a JSON object of input ID to value")
		}
		if dec.More() {
			return nil, refuse("inputs must be a single JSON object")
		}
		values = obj
	}
	if len(values) > maxInputs {
		return nil, refuse("at most %d inputs can be given", maxInputs)
	}
	byID := map[string]flowInput{}
	for _, in := range declared {
		byID[in.ID] = in
	}

	form := [][2]string{}
	for _, id := range sortedKeys(values) {
		in, ok := byID[id]
		if !ok {
			return nil, refuse("the flow declares no input %q", id)
		}
		v, err := inputValue(in, values[id])
		if err != nil {
			return nil, refuse("input %q: %v", id, err)
		}
		form = append(form, [2]string{id, v})
	}
	for _, in := range declared {
		if _, given := values[in.ID]; !given && in.required() && in.Defaults == nil {
			return nil, refuse("input %q is required and has no default", in.ID)
		}
	}
	return form, nil
}

// inputValue checks one value against its input's type and bounds and returns it as Kestra reads it from a form field.
func inputValue(in flowInput, raw json.RawMessage) (string, error) {
	if !slices.Contains(supportedInputTypes, in.Type) {
		return "", fmt.Errorf("inputs of type %s cannot be set by this tool", in.Type)
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", fmt.Errorf("not valid JSON")
	}
	str := func() (string, error) {
		s, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("must be a string")
		}
		if in.MinLength != nil && len([]rune(s)) < *in.MinLength {
			return "", fmt.Errorf("must be at least %d characters", *in.MinLength)
		}
		if in.MaxLength != nil && len([]rune(s)) > *in.MaxLength {
			return "", fmt.Errorf("must be at most %d characters", *in.MaxLength)
		}
		return s, nil
	}
	choices := in.Values
	if len(choices) == 0 {
		choices = in.Options
	}

	switch in.Type {
	case "STRING":
		return str()
	case "EMAIL":
		s, err := str()
		if err != nil {
			return "", err
		}
		if a, err := mail.ParseAddress(s); err != nil || a.Address != s {
			return "", fmt.Errorf("must be an email address")
		}
		return s, nil
	case "URI":
		s, err := str()
		if err != nil {
			return "", err
		}
		if u, err := url.Parse(s); err != nil || u.Scheme == "" {
			return "", fmt.Errorf("must be an absolute URI")
		}
		return s, nil
	case "INT", "FLOAT":
		n, ok := v.(json.Number)
		if !ok {
			return "", fmt.Errorf("must be a number")
		}
		f, err := n.Float64()
		if err != nil || math.IsInf(f, 0) {
			return "", fmt.Errorf("must be a number")
		}
		if in.Type == "INT" {
			if _, err := strconv.ParseInt(n.String(), 10, 64); err != nil {
				return "", fmt.Errorf("must be a whole number")
			}
		}
		if in.Min != nil && f < *in.Min {
			return "", fmt.Errorf("must be at least %v", *in.Min)
		}
		if in.Max != nil && f > *in.Max {
			return "", fmt.Errorf("must be at most %v", *in.Max)
		}
		return n.String(), nil
	case "BOOL", "BOOLEAN":
		b, ok := v.(bool)
		if !ok {
			return "", fmt.Errorf("must be true or false")
		}
		return strconv.FormatBool(b), nil
	case "SELECT", "ENUM":
		s, err := str()
		if err != nil {
			return "", err
		}
		if !in.AllowCustomValue && !slices.Contains(choices, s) {
			return "", fmt.Errorf("must be one of %v", choices)
		}
		return s, nil
	case "MULTISELECT":
		list, ok := v.([]any)
		if !ok {
			return "", fmt.Errorf("must be a list of strings")
		}
		out := make([]string, 0, len(list))
		for _, e := range list {
			s, ok := e.(string)
			if !ok {
				return "", fmt.Errorf("must be a list of strings")
			}
			if !in.AllowCustomValue && !slices.Contains(choices, s) {
				return "", fmt.Errorf("each value must be one of %v", choices)
			}
			out = append(out, s)
		}
		data, _ := json.Marshal(out)
		return string(data), nil
	case "DATE", "DATETIME", "TIME":
		s, err := str()
		if err != nil {
			return "", err
		}
		layouts := map[string][]string{"DATE": {"2006-01-02"}, "DATETIME": {time.RFC3339Nano}, "TIME": {"15:04:05", "15:04"}}[in.Type]
		for _, l := range layouts {
			if _, err := time.Parse(l, s); err == nil {
				return s, nil
			}
		}
		return "", fmt.Errorf("must be a %s such as %s", in.Type, map[string]string{"DATE": "2026-01-31", "DATETIME": "2026-01-31T06:00:00Z", "TIME": "06:00:00"}[in.Type])
	case "DURATION":
		s, err := str()
		if err != nil {
			return "", err
		}
		if !durationPattern.MatchString(s) || s == "P" || s == "-P" {
			return "", fmt.Errorf("must be an ISO-8601 duration such as PT15M")
		}
		return s, nil
	case "ARRAY":
		list, ok := v.([]any)
		if !ok {
			return "", fmt.Errorf("must be a list")
		}
		for _, e := range list {
			switch e.(type) {
			case string, json.Number, bool:
			default:
				return "", fmt.Errorf("must be a list of strings, numbers or booleans")
			}
		}
		data, _ := json.Marshal(list)
		return string(data), nil
	case "JSON":
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return "", fmt.Errorf("not valid JSON")
		}
		return compact.String(), nil
	}
	return "", fmt.Errorf("inputs of type %s cannot be set by this tool", in.Type)
}

// formMap is form fields as a map, for plans and results.
func formMap(form [][2]string) map[string]string {
	m := make(map[string]string, len(form))
	for _, kv := range form {
		m[kv[0]] = kv[1]
	}
	return m
}

// validationProblems collects what Kestra's own input check refused.
func validationProblems(v *inputValidation) []string {
	var out []string
	for _, in := range v.Inputs {
		for _, e := range in.Errors {
			out = append(out, clean(e.Message))
		}
	}
	sort.Strings(out)
	return out
}
