package assistant

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// defaultStep is what the panel says for a read whose operation names no step of its own.
const defaultStep = "Looked something up"

// apiStep is what the panel says after a read: the operation's own past-tense words, with {name} filled in from what it found, and the id of what it found so the panel can leave the step out when that thing is only the target of a change it shows as a card. hidden is true for housekeeping no one needs to see.
func apiStep(ctx context.Context, tr *transport, op *Operation, res *apiResult) (label, ref string, hidden bool) {
	if op.HideStep {
		return "", "", true
	}
	label = op.Step
	if label == "" {
		label = defaultStep
	}
	if !strings.Contains(label, "{name}") {
		return label, "", false
	}
	if res == nil || res.Status >= 400 {
		return "Looked for it", "", false
	}
	name, ref := foundName(ctx, tr, op, res.Body)
	if name == "" {
		if strings.HasPrefix(label, "Found {name}") {
			return "Found it", ref, false
		}
		name = "it"
	}
	return strings.ReplaceAll(label, "{name}", truncate(name, 60)), ref, false
}

// foundName is the name of what a lookup found and its id. An MRN says only what kind of thing it names and its id, so that thing is read once more, as the person, for its name.
func foundName(ctx context.Context, tr *transport, op *Operation, body []byte) (name, id string) {
	var r struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Title string `json:"title"`
		Kind  string `json:"kind"`
	}
	if json.Unmarshal(body, &r) != nil {
		return "", ""
	}
	if op.Name == "getMRNResolve" {
		kind := ""
		switch k := strings.ToLower(r.Kind); {
		case k == "asset":
			kind = "asset"
		case strings.Contains(k, "glossary") || strings.Contains(k, "term"):
			kind = "glossary_term"
		case strings.Contains(k, "product"):
			kind = "data_product"
		case k == "team":
			kind = "team"
		}
		if kind == "" || r.ID == "" || tr == nil {
			return "", r.ID
		}
		it, ok := resolveItem(ctx, tr, itemRef{Kind: kind, ID: r.ID})
		if !ok {
			return "", r.ID
		}
		return flat(it.Name), r.ID
	}
	n := r.Name
	if n == "" {
		n = r.Title
	}
	return flat(n), r.ID
}

// extraStep words a call of a tool from outside the assistant. One that ran a pipeline's tool names both, which exist once it has answered; before that they are only what the model wrote.
func extraStep(call llm.ToolCall, failed bool) string {
	var in struct {
		Pipeline string `json:"pipeline"`
		Tool     string `json:"tool"`
	}
	if call.Name == "run_action" && !failed && json.Unmarshal(call.Input, &in) == nil && in.Pipeline != "" && in.Tool != "" {
		return "Used " + truncate(oneLine(strings.ReplaceAll(in.Tool, "_", " ")), 60) + " on " + truncate(oneLine(in.Pipeline), 60)
	}
	return "Used " + strings.ReplaceAll(call.Name, "_", " ")
}
