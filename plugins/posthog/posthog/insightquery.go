package posthog

import (
	"encoding/json"
	"sort"
)

// wrapperKinds are query nodes that hold the real query in their source.
var wrapperKinds = map[string]bool{"InsightVizNode": true, "DataVisualizationNode": true, "DataTableNode": true}

// queryKind is the kind of query an insight runs, such as TrendsQuery or HogQLQuery, looking through the node that wraps it for display.
func queryKind(raw json.RawMessage) string {
	var node struct {
		Kind   string          `json:"kind"`
		Source json.RawMessage `json:"source"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &node) != nil {
		return ""
	}
	if wrapperKinds[node.Kind] && len(node.Source) > 0 {
		if inner := queryKind(node.Source); inner != "" {
			return inner
		}
	}
	return node.Kind
}

// queryEvents returns the names of the events an insight's query reads, sorted: each EventsNode series, the event of an EventsQuery, and retention's target and returning events. All events (a null event), actions and SQL queries name no event, so they add none.
func queryEvents(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	seen := map[string]bool{}
	walkQuery(v, seen)
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func walkQuery(v any, seen map[string]bool) {
	switch n := v.(type) {
	case map[string]any:
		kind, _ := n["kind"].(string)
		switch kind {
		case "EventsNode", "EventsQuery", "FunnelExclusionEventsNode":
			if name, ok := n["event"].(string); ok && name != "" {
				seen[name] = true
			}
		}
		// Retention names its entities by id with a type instead of a kind.
		if typ, _ := n["type"].(string); typ == "events" && kind == "" {
			if name, ok := n["id"].(string); ok && name != "" {
				seen[name] = true
			}
		}
		for _, child := range n {
			walkQuery(child, seen)
		}
	case []any:
		for _, child := range n {
			walkQuery(child, seen)
		}
	}
}
