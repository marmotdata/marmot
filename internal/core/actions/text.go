package actions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/safetext"
)

// What a plugin returns can carry text anyone who writes to the target system wrote. It is cleaned before it is saved, so what an approver reads is what is there, and so the database, which takes no NUL in JSON, never refuses to record how an action ended.

// maxShownJSON bounds each side of a before and after.
const maxShownJSON = 64 * 1024

func cleanLine(s string, n int) string { return safetext.Truncate(safetext.Line(s), n) }

func cleanText(s string, n int) string { return safetext.Truncate(safetext.Clean(s), n) }

func cleanLines(in []string) []string {
	const most = 20
	var out []string
	for _, s := range in[:min(len(in), most)] {
		out = append(out, cleanLine(s, 500))
	}
	return out
}

// cleanJSON cleans every string in raw, names included. Anything that is not one JSON value is dropped.
func cleanJSON(raw json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	v, err := decodeJSON(raw)
	if err != nil {
		return nil
	}
	out, err := json.Marshal(cleanValue(v))
	if err != nil {
		return nil
	}
	return out
}

func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

func cleanValue(v any) any {
	switch t := v.(type) {
	case string:
		return safetext.Clean(t)
	case []any:
		for i := range t {
			t[i] = cleanValue(t[i])
		}
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[safetext.Clean(k)] = cleanValue(e)
		}
		return out
	}
	return v
}

// shownJSON is cleanJSON within maxShownJSON. What does not fit is left out and warned about, so nobody takes a missing side for an empty one.
func shownJSON(raw json.RawMessage, what string, warnings *[]string) json.RawMessage {
	out := cleanJSON(raw)
	if len(out) > maxShownJSON {
		*warnings = append(*warnings, fmt.Sprintf("The state %s is too large to show.", what))
		return nil
	}
	return out
}

func planOf(p *pluginsdk.ToolPlan) *Plan {
	if p == nil {
		return &Plan{}
	}
	out := &Plan{
		Target: cleanLine(p.Target, 512), TargetKind: cleanLine(string(p.TargetKind), 100), Summary: cleanLine(p.Summary, 1000),
		Diff: cleanText(p.Diff, maxShownJSON), Precondition: p.Precondition, Warnings: cleanLines(p.Warnings),
	}
	if len(p.Diff) > maxShownJSON {
		out.Warnings = append(out.Warnings, "The diff is too large to show in full.")
	}
	out.Before = shownJSON(p.Before, "before the change", &out.Warnings)
	out.After = shownJSON(p.After, "after the change", &out.Warnings)
	return out
}

func resultOf(r *pluginsdk.ToolResult) *Result {
	if r == nil {
		return nil
	}
	out := &Result{Target: cleanLine(r.Target, 512), TargetKind: cleanLine(string(r.TargetKind), 100), Summary: cleanLine(r.Summary, 1000), Warnings: cleanLines(r.Warnings)}
	out.Before = shownJSON(r.Before, "before the change", &out.Warnings)
	out.After = shownJSON(r.After, "after the change", &out.Warnings)
	if r.Undo != nil {
		out.Undo = &UndoCall{Action: r.Undo.Tool, Params: r.Undo.Params}
	}
	return out
}

// hasHidden returns the name of a parameter whose text holds characters nobody can see, which an approver would be shown a different value for than the one sent.
func hasHidden(params map[string]any) (string, bool) {
	hidden := func(s string) bool { return safetext.Clean(s) != s }
	for name, v := range params {
		switch t := v.(type) {
		case string:
			if hidden(t) {
				return name, true
			}
		case []string:
			for _, s := range t {
				if hidden(s) {
					return name, true
				}
			}
		case []any:
			for _, e := range t {
				if s, ok := e.(string); ok && hidden(s) {
					return name, true
				}
			}
		}
	}
	return "", false
}

// decodeParams reads saved parameters with whole numbers as int64, so the approval digest covers exactly the values that were planned.
func decodeParams(data []byte) (map[string]any, error) {
	if len(data) == 0 {
		return map[string]any{}, nil
	}
	v, err := decodeJSON(data)
	if err != nil {
		return nil, fmt.Errorf("decoding parameters: %w", err)
	}
	out, ok := v.(map[string]any)
	if !ok {
		return map[string]any{}, nil
	}
	for k, v := range out {
		if n, ok := v.(json.Number); ok {
			i, err := n.Int64()
			if err != nil {
				return nil, fmt.Errorf("parameter %s is not a whole number", k)
			}
			out[k] = i
		}
	}
	return out, nil
}

// checkParams holds params to the tool's manifest and returns them with every whole number as int64.
func checkParams(spec pluginsdk.ToolSpec, params map[string]any) (map[string]any, error) {
	if err := pluginsdk.ValidateParams(spec, params); err != nil {
		return nil, err
	}
	out := make(map[string]any, len(params))
	for k, v := range params {
		switch n := v.(type) {
		case float64:
			v = int64(n)
		case int:
			v = int64(n)
		case int32:
			v = int64(n)
		case json.Number:
			i, err := n.Int64()
			if err != nil {
				return nil, fmt.Errorf("%s must be a whole number", k)
			}
			v = i
		}
		out[k] = v
	}
	return out, nil
}
