//go:build eval

package evals

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/evals/report"
	"github.com/marmotdata/marmot/internal/evals/spend"
)

// outsideSteps is how many replies an agent may take to answer one question.
const outsideSteps = 30

// signedIn sends every request with a token.
type signedIn struct{ token string }

func (s signedIn) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+s.token)
	return http.DefaultTransport.RoundTrip(r)
}

// TestOutsideAgentEval asks the questions of a cases file as somebody's own coding agent would, with Marmot connected over MCP: the model gets what the server tells every client and the tools that only read, and nothing of Ask Marmot. The Marmot it asks must be built without the tag evalstack, which answers every client as Ask Marmot. It takes the settings of TestAssistantEval, asks only a case's first question and judges nothing: the replies are in results.json for whoever has the truth.
func TestOutsideAgentEval(t *testing.T) {
	l := readLaunch(t)
	model, err := newModel(l.api, l.key)
	if err != nil {
		t.Fatal(err)
	}
	cases, truth, hash := loadCases(t)
	meta := measuredOn(t, l.api, l.prices, truth, hash)
	meta.Suite = "outside"
	out, err := report.Create(os.Getenv("MARMOT_EVAL_OUT"), l.secret)
	if err != nil {
		t.Fatal(err)
	}
	marmot := strings.TrimRight(env("MARMOT_EVAL_URL", "http://localhost:8080"), "/")
	token := os.Getenv("MARMOT_EVAL_TOKEN")
	if token == "" {
		token = signIn(t, marmot)
	}
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "marmot-evals", Version: "1"}, nil).Connect(t.Context(), &mcpsdk.StreamableClientTransport{
		Endpoint: marmot + "/api/v1/mcp", HTTPClient: &http.Client{Transport: signedIn{token}}, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close() //nolint:errcheck // the test is over
	tools := readTools(t, session)
	system := "You are a coding agent working for an engineer. Their company's Marmot server is connected over MCP, and its tools are yours to use. Answer the engineer's question.\n\nThe server says of itself:\n" + session.InitializeResult().Instructions

	var results []report.Result
	spent := &spend.Spending{Pricing: l.prices}
	save := func() {
		meta.USD = spent.Total()
		if err := out.Save(meta.Meta, results); err != nil {
			t.Fatal(err)
		}
	}
	for at, c := range cases {
		for run := 1; run <= l.runs; run++ {
			if spent.Refuse() != nil {
				meta.NotRun = (len(cases)-at)*l.runs - run + 1
				save()
				t.Fatalf("stopping with %d not run: %v", meta.NotRun, spent.Refuse())
			}
			rec := &recorder{ChatModel: spent.Limit(model)}
			start := time.Now()
			r := report.Result{Case: c.ID, Group: c.Group, Run: run, ByHand: c.ByHand}
			if r.Reply, r.Called, err = askOutside(t, session, rec, fmt.Sprintf("%s-%d", c.ID, run), system, c.Question, tools); err != nil {
				r.Problems = append(r.Problems, err.Error())
				r.CutShort = errors.Is(err, spend.ErrSpent) || errors.Is(err, spend.ErrUnmetered)
				if !r.CutShort {
					r.Provider = "failed: " + err.Error()
				}
			}
			r.Seconds = time.Since(start).Seconds()
			count(&r, rec.since(0))
			r.USD = l.prices.Cost(llm.TokenUsage{Input: r.Input, Output: r.Output, CacheRead: r.CacheRead, CacheWrite: r.CacheWrite})
			results = append(results, r)
			meta.saw(rec, marmot, r)
			b, _ := json.MarshalIndent(transcript{Case: c.ID, Run: run, Model: l.api.Model, USD: r.USD, Seconds: r.Seconds, Problems: r.Problems, Tools: tools, Turns: []transcriptTurn{{Question: c.Question, Steps: rec.since(0)}}}, "", "  ")
			if err := out.Write(filepath.Join(report.TranscriptsDir, fmt.Sprintf("%s-%s-%d.json", safeName(l.api.Model), c.ID, run)), b); err != nil {
				t.Fatal(err)
			}
			save()
			say(t, l.secret, "%s run %d: steps=%d tokens=%d/%d $%.4f called=%v %v", c.ID, run, r.Steps, r.Input, r.Output, r.USD, r.Called, r.Problems)
		}
	}
	meta.Finished = true
	save()
	say(t, l.secret, "cost: $%.4f", spent.Total())
}

// readTools are the server's tools that change nothing.
func readTools(t *testing.T, session *mcpsdk.ClientSession) []llm.ToolDef {
	t.Helper()
	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []llm.ToolDef
	for _, tool := range list.Tools {
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			continue
		}
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]any
			Required   []string
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		out = append(out, llm.ToolDef{Name: tool.Name, Description: tool.Description, Schema: schema.Properties, Required: schema.Required})
	}
	if len(out) == 0 {
		t.Fatal("the server offers no tool that only reads")
	}
	return out
}

// askOutside takes one question to its answer.
func askOutside(t *testing.T, session *mcpsdk.ClientSession, model llm.ChatModel, scope, system, question string, tools []llm.ToolDef) (reply string, called []string, err error) {
	t.Helper()
	chat, err := model.Chat(scope, system, tools, nil)
	if err != nil {
		return "", nil, err
	}
	turn := llm.Turn{Text: question}
	for range outsideSteps {
		said, err := chat.SendStream(t.Context(), turn, nil)
		if err != nil {
			return "", called, err
		}
		if len(said.Calls) == 0 {
			return said.Text, called, nil
		}
		turn = llm.Turn{}
		for _, call := range said.Calls {
			called = append(called, call.Name)
			result := llm.ToolResult{CallID: call.ID}
			var args map[string]any
			if err := json.Unmarshal(call.Input, &args); err != nil && len(call.Input) > 0 {
				result.Content, result.IsError = "the arguments are not a JSON object", true
			} else if res, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: call.Name, Arguments: args}); err != nil {
				result.Content, result.IsError = err.Error(), true
			} else {
				for _, content := range res.Content {
					if text, ok := content.(*mcpsdk.TextContent); ok {
						result.Content += text.Text + "\n"
					}
				}
				result.IsError = res.IsError
			}
			turn.Results = append(turn.Results, result)
		}
	}
	return "", called, nil
}
