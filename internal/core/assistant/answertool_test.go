package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

type askedIn struct {
	Question string `json:"question"`
	About    string `json:"about"`
}

// answersWith gives the harness a catalogue whose answer tool names these assets, or fails.
func (h *harness) answersWith(named []string, fails bool) {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "answer", Description: "Answer.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in askedIn) (*mcpsdk.CallToolResult, answerNames, error) {
			out := &mcpsdk.CallToolResult{IsError: fails, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "Upstream of \"refunds\", 1 thing has a bad result."}}}
			return out, answerNames{IDs: named}, nil
		})
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
}

// askedWhy is a turn that asked the answer tool.
func askedWhy(t *testing.T, named []string, fails bool) (*harness, *events) {
	t.Helper()
	h := newHarness(t, PlanLimits{},
		calls(call("a1", "answer", askedIn{Question: "why", About: "refunds"})),
		answer("**refunds** is late because the job that fills it failed."),
	)
	h.answersWith(named, fails)
	e := &events{}
	require.NoError(t, h.svc.Send(t.Context(), h.alice, "", "Why is refunds late?", nil, e))
	return h, e
}

// answerStep is the step of the answer tool as it was kept, read as the browser does.
func answerStep(t *testing.T, h *harness, e *events) map[string]any {
	t.Helper()
	d, err := h.svc.Conversation(t.Context(), h.alice.UserID, conversationID(t, e))
	require.NoError(t, err)
	for _, m := range d.Messages {
		var body map[string]any
		if m.Role == "step" && json.Unmarshal(m.Body, &body) == nil && body["tool"] == "answer" {
			return body
		}
	}
	t.Fatal("the answer tool left no step")
	return nil
}

func TestAStepKeepsWhatItsAnswerNamed(t *testing.T) {
	h, e := askedWhy(t, []string{"cause", "between", "refunds"}, false)
	assert.Equal(t, []any{"cause", "between", "refunds"}, answerStep(t, h, e)["named"], "in the answer's own order")
}

func TestAStepOfNothingNamedSaysNothing(t *testing.T) {
	h, e := askedWhy(t, nil, false)
	assert.NotContains(t, answerStep(t, h, e), "named")
}

func TestAStepOfAnAnswerThatFailedNamesNothing(t *testing.T) {
	h, e := askedWhy(t, []string{"cause"}, true)
	body := answerStep(t, h, e)
	assert.Equal(t, "error", body["status"])
	assert.NotContains(t, body, "named")
}

func TestAStepKeepsNoMoreThanAPageCanShow(t *testing.T) {
	many := make([]string, 3*maxStepNamed)
	for i := range many {
		many[i] = fmt.Sprint("a", i)
	}
	h, e := askedWhy(t, many, false)
	kept := answerStep(t, h, e)["named"].([]any)
	assert.Len(t, kept, maxStepNamed)
	assert.Equal(t, "a0", kept[0])
}

// The title of a knowledge entry in the tool's answer is judged as the entry is, as over the API.
func TestAnEntryNamedByTheAnswerToolIsJudgedAsTheEntry(t *testing.T) {
	const secret = "mrn://asset/decision/marmot/pay"
	tr := &transport{api: &fakeAPI{get: map[string]string{"/api/v1/assets/e1": `{"id":"e1","mrn":"` + secret + `"}`}}, token: "t"}
	of := func(text string, entries ...string) sensitivity.Origin {
		a, ok := namesIn(map[string]any{"ids": append([]string{"a1"}, entries...), "entries": entries})
		require.True(t, ok)
		return answerOrigin(t.Context(), tr, text, a)
	}
	assert.Equal(t, sensitivity.Clean, classOf(t, of("It needs 2 things.")))
	assert.Equal(t, sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{secret}}, of("canary", "e1"))
	assert.NotEqual(t, sensitivity.Clean, classOf(t, of("canary", "gone")), "nor is one that can't be looked up let through")
	assert.NotEqual(t, sensitivity.Clean, classOf(t, of("ask jo@example.com")), "nor an address")
}
