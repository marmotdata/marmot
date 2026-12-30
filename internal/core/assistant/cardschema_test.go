package assistant

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// TestMessagesMatchTheirSchemas holds the messages whose bodies have no Go type to their schemas (web/marmot/src/lib/assistant/schemas), both ways: each one the server writes is valid, and together they use every field the schema names. The cards that have a type are held to theirs in cardschema_types_test.go.
func TestMessagesMatchTheirSchemas(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(
			call("c1", toolCallAPI, map[string]any{"operation": "getAssetsID", "path_params": map[string]string{"id": "a1"}}),
			call("c2", toolCallAPI, map[string]any{"operation": "getTeamsID", "path_params": map[string]string{"id": "t1"}}),
			call("c3", toolNavigate, map[string]any{"path": "/pipelines/new?plugin=kafka", "label": "Connect Kafka"}),
			call("c4", toolNavigate, map[string]any{"path": "/pipelines"}),
			call("c5", "answer", askedIn{Question: "why", About: "a1"}),
		),
		answer("Connect Kafka to see its topics."),
	)
	h.answersWith([]string{"a1"}, false)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "How do I add Kafka?", nil, e); err != nil {
		t.Fatal(err)
	}
	conv := conversationID(t, e)
	h.svc.notice(t.Context(), conv, movedNotice("Claude", true, false), e)
	h.svc.errorMessage(t.Context(), conv, errStopped, e)
	h.svc.errorMessage(t.Context(), conv, errModelFailed, e, "Marmot could not reach the model.")
	h.svc.refused(t.Context(), t.Context(), h.alice, conv, &session{}, "Marmot did not send this to the model.", true, e)
	h.svc.busyMessage(t.Context(), conv, &llm.RateLimitError{StatusCode: 429, RetryAfter: time.Minute}, e)

	for _, role := range []string{"step", "navigate", "notice", "error"} {
		t.Run(role, func(t *testing.T) {
			path := filepath.Join("..", "..", "..", "web", "marmot", "src", "lib", "assistant", "schemas", role+".json")
			schema, err := jsonschema.NewCompiler().Compile(path)
			if err != nil {
				t.Fatal(err)
			}
			used := map[string]bool{}
			for _, data := range e.data {
				m, ok := data.(*Message)
				if !ok || m.Role != role {
					continue
				}
				var body map[string]any
				if err := json.Unmarshal(m.Body, &body); err != nil {
					t.Fatal(err)
				}
				if err := schema.Validate(body); err != nil {
					t.Errorf("%s: %v", m.Body, err)
				}
				for field := range body {
					used[field] = true
				}
			}
			if got, want := slices.Sorted(maps.Keys(used)), slices.Sorted(maps.Keys(schema.Properties)); !slices.Equal(got, want) {
				t.Errorf("the server sent the fields %v and the schema has %v", got, want)
			}
		})
	}
}

// TestSchemasNameWhatTheServerWrites holds the values a schema lists to the server's own lists of them.
func TestSchemasNameWhatTheServerWrites(t *testing.T) {
	read := func(card string, at ...string) []string {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "web", "marmot", "src", "lib", "assistant", "schemas", card+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var node map[string]any
		if err := json.Unmarshal(raw, &node); err != nil {
			t.Fatal(err)
		}
		for _, key := range at {
			node, _ = node[key].(map[string]any)
		}
		var values []string
		for _, v := range node["enum"].([]any) {
			values = append(values, v.(string))
		}
		slices.Sort(values)
		return values
	}
	for name, tc := range map[string]struct{ got, want []string }{
		"a row's states":    {read("items", "definitions", "item", "properties", "state"), slices.Sorted(maps.Keys(pillStates))},
		"an error's codes":  {read("error", "properties", "code"), slices.Sorted(slices.Values(allErrorCodes))},
		"a change's status": {read("change", "properties", "status"), slices.Sorted(slices.Values([]string{ActionPending, ActionRunning, ActionDone, ActionFailed, ActionRejected, ActionExpired, ActionDismissed, ActionWaiting, ActionStale}))},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s: the schema has %s and the server %s", name, strings.Join(tc.got, ", "), strings.Join(tc.want, ", "))
		}
	}
}
