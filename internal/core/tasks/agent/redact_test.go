package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

const (
	// awsKey is recognised wherever it stands; its digits are 7421.
	awsKey = "AKIAIOSFODNN7421ABCD"
	// loosePassword is recognised only beside a name such as password; its digits are 6093.
	loosePassword = "Hunterpass6093"
)

// everything is all a run keeps or says, as one text to search for what must not be in it.
func everything(t *testing.T, out Outcome, rec *recorder, model *llmtest.Scripted) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"outcome": out.Result, "failure": out.Failure, "steps": rec.steps, "turns": model.Turns, "system": model.System})
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if out.Result != nil {
		text += ChatText(out.Result, 0) + PlainText(out.Result, 0)
	}
	return text
}

func keepsNoCredential(t *testing.T, text string) {
	t.Helper()
	for _, secret := range []string{awsKey, loosePassword} {
		if strings.Contains(text, secret) {
			t.Errorf("a credential was kept: %s", text)
		}
	}
}

// What the model is shown and what a figure or a table cites are one text.
func TestACellWithACredentialIsCitedAsTheModelSawIt(t *testing.T) {
	backend := &fakeBackend{queryFn: func(string, string) (*QueryData, error) {
		return &QueryData{
			QueryID: "id-1",
			Columns: []QueryColumn{{Name: "note"}, {Name: "password"}, {Name: "settings"}, {Name: "total"}},
			Rows: [][]any{
				{"key is " + awsKey, loosePassword, map[string]any{"password": loosePassword}, int64(1284)},
				{[]byte("dsn postgres://app:" + loosePassword + "@db/x"), "changeme", nil, int64(16)},
			},
		}, nil
	}}
	fig := func(id string, row int, column string) map[string]any {
		return map[string]any{"id": id, "label": id, "query": "q1", "row": row, "column": column}
	}
	model := &llmtest.Scripted{Replies: []any{
		calls(query("c1", "SELECT note, password, settings, total FROM notes")),
		calls(call("c2", toolSubmitResult, map[string]any{
			"outcome": OutcomeCompleted, "summary": "{{a}} {{b}} {{c}} {{d}} {{total}} {{table:all}}",
			"figures": []any{fig("a", 1, "note"), fig("b", 1, "password"), fig("c", 1, "settings"), fig("d", 2, "note"), fig("total", 1, "total")},
			"tables":  []any{map[string]any{"id": "all", "query": "q1"}},
		})),
	}}
	rec := &recorder{}
	out := runOn(context.Background(), model, backend, rec, testConfig())
	if out.Failure != nil {
		t.Fatal(out.Failure)
	}
	keepsNoCredential(t, everything(t, out, rec, model))
	want := map[string]string{
		"a": "key is [redacted credential]", "b": "[redacted]", "c": `{"password":"[redacted]"}`,
		"d": "dsn postgres://app:[redacted]@db/x", "total": "1284",
	}
	shown := resultText(model.Turns[1], 0)
	for _, f := range out.Result.Figures {
		if f.Display != want[f.ID] {
			t.Errorf("figure %s = %q, want %q", f.ID, f.Display, want[f.ID])
		}
		cell, _ := json.Marshal(f.Value)
		if !strings.Contains(shown, string(cell)) {
			t.Errorf("figure %s cites %s, which the model was not shown: %s", f.ID, cell, shown)
		}
	}
	if got := out.Result.Tables[0].Rows; got[0][0] != want["a"] || got[1][1] != "changeme" || got[1][3] != int64(16) {
		t.Errorf("table rows = %v", got)
	}
	if !strings.Contains(out.Result.Summary, "1284") {
		t.Errorf("an ordinary number no longer reaches the summary: %q", out.Result.Summary)
	}
}

// A credential cut in half is not recognised, so it goes before the cut.
func TestACredentialAtTheEndOfALongCellIsRedacted(t *testing.T) {
	got, _ := boundCell("note", strings.Repeat("x", maxCellRunes-11)+" "+awsKey).(string)
	if strings.Contains(got, "AKIA") {
		t.Errorf("half a credential is left: %q", got[len(got)-40:])
	}
}

func TestACredentialInTheModelsOwnWordsIsRedacted(t *testing.T) {
	model := &llmtest.Scripted{Replies: []any{
		&llm.Reply{Text: "I found " + awsKey, Calls: []llm.ToolCall{query("c1", "SELECT '"+awsKey+"' AS k")}, Stop: llm.StopToolUse, Usage: llm.TokenUsage{Input: 9, Output: 9}},
		calls(call("c2", toolSubmitResult, map[string]any{
			// The markup hides the key until it is removed
			"outcome": OutcomeCompleted, "summary": "Rotate AKIAIOSF<b>ODNN7421ABCD now. Failures by token: {{n}}.",
			"figures": []any{map[string]any{"id": "n", "label": "Uses of " + awsKey, "query": "q1", "row": 1, "column": "orders"}},
		})),
	}}
	rec := &recorder{}
	out := runOn(context.Background(), model, &fakeBackend{}, rec, testConfig())
	if out.Failure != nil {
		t.Fatal(out.Failure)
	}
	text := everything(t, Outcome{Result: out.Result}, rec, &llmtest.Scripted{})
	keepsNoCredential(t, text)
	if !strings.Contains(out.Result.Summary, "token: 1284.") {
		t.Errorf("a figure beside the word token is lost: %q", out.Result.Summary)
	}
}

// A number read from an observation may be repeated, unless it is part of what was redacted from it.
func TestANumberInsideACredentialIsNotTheAnswersToRepeat(t *testing.T) {
	backend := &secretBackend{}
	observe := call("c1", toolObserve, map[string]any{"source": "k8s", "action": "workload_status", "params": map[string]any{}})
	for summary, accepted := range map[string]bool{
		"The api restarted 4816 times.":    true,
		"The key ends in 7421.":            false,
		"The password has 6093 at its end": false,
	} {
		model := &llmtest.Scripted{Replies: []any{calls(observe), calls(submitCall("c2", summary)), calls(submitCall("c3", "Done."))}}
		rec := &recorder{}
		out := runOn(context.Background(), model, backend, rec, actingConfig())
		if out.Failure != nil {
			t.Fatal(out.Failure)
		}
		if refused := rec.find(toolSubmitResult, StepRejected) != nil; refused == accepted {
			t.Errorf("%q: refused = %v", summary, refused)
		}
		keepsNoCredential(t, everything(t, out, rec, model))
		step := rec.find(toolObserve, StepOK)
		if step == nil || !strings.Contains(step.Output, "restarts=4816") || !strings.Contains(step.Output, "[redacted") {
			t.Errorf("the stored output is not the redacted one: %+v", step)
		} else if !strings.Contains(resultText(model.Turns[1], 0), step.Output) {
			t.Error("the stored output is not what the model was shown")
		}
	}
}

type secretBackend struct{ actingBackend }

func (b *secretBackend) Observe(context.Context, ObserveCall) (*Observation, error) {
	return &Observation{Target: "deployment/api", Summary: "env AWS=" + awsKey, Output: "restarts=4816 key=" + awsKey + " password=" + loosePassword}, nil
}

func TestACredentialInAnErrorIsRedacted(t *testing.T) {
	message := "connecting to postgres://app:" + loosePassword + "@db:5432/x failed"
	runs := failedRun()
	runs.Error = message
	backend := &fakeBackend{
		runs:    &PipelineRunPage{Runs: []PipelineRun{runs}},
		queryFn: func(string, string) (*QueryData, error) { return nil, &ToolError{Message: message} },
	}
	model := &llmtest.Scripted{Replies: []any{
		calls(query("c1", "SELECT 1")),
		calls(call("c2", toolPipelineRuns, map[string]any{})),
		&llm.Reply{Stop: llm.StopRefusal, Detail: message, Usage: llm.TokenUsage{Input: 9, Output: 9}},
	}}
	rec := &recorder{}
	out := runOn(context.Background(), model, backend, rec, testConfig())
	if out.Failure == nil || !strings.Contains(out.Failure.Message, "failed") {
		t.Fatalf("failure = %+v", out.Failure)
	}
	keepsNoCredential(t, everything(t, out, rec, model)+out.Failure.Error())
	if step := rec.find(toolRunQuery, StepError); step == nil || !strings.Contains(step.Summary, "failed") {
		t.Errorf("the error is still recorded: %+v", step)
	}
}

func TestACredentialInTheTaskItselfIsNotSent(t *testing.T) {
	cfg := testConfig()
	cfg.Goal = "Use password=" + loosePassword + " and report 42 orders."
	model := &llmtest.Scripted{Replies: []any{calls(submitCall("c1", "The code is 6093.")), calls(submitCall("c2", "There are 42."))}}
	rec := &recorder{}
	out := runOn(context.Background(), model, &fakeBackend{}, rec, cfg)
	if out.Failure != nil || rec.find(toolSubmitResult, StepRejected) == nil {
		t.Errorf("failure %v; a number in a redacted part of the task was accepted", out.Failure)
	}
	keepsNoCredential(t, everything(t, out, rec, model))
}

func TestCleanJSONKeepsOtherContentAndOrder(t *testing.T) {
	in := `{"z":"a \"quoted\" value","a":{"password":"x\n"},"n":12345678,"text":"{\"password\":\"` + loosePassword + `\"}"}`
	want := `{"z":"a \"quoted\" value","a":{"password":"x\n"},"n":12345678,"text":"{\"password\":\"[redacted]\"}"}`
	if got := cleanJSON([]byte(in)); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A server that reports no usage must not leave a run without a token limit.
func TestTokenLimitHoldsWithoutReportedUsage(t *testing.T) {
	long := strings.Repeat("word ", 7000)
	var replies []any
	for i := range 8 {
		replies = append(replies, &llm.Reply{Text: long, Calls: []llm.ToolCall{call(fmt.Sprint("c", i), toolListSources, map[string]any{})}, Stop: llm.StopToolUse})
	}
	cfg := testConfig()
	cfg.Limits.MaxTokens = 50000
	rec := &recorder{}
	out := runOn(context.Background(), &llmtest.Scripted{Replies: replies}, &fakeBackend{}, rec, cfg)
	if out.Failure == nil || out.Failure.Code != CodeTokenLimit {
		t.Fatalf("failure = %v, want %s", out.Failure, CodeTokenLimit)
	}
	// Each reply is about 10,000 tokens and is sent again with the next call, so three calls pass 50,000 and two do not.
	if out.Usage.Steps != 3 || out.Usage.OutputTokens < 28000 || out.Usage.OutputTokens > 32000 || out.Usage.InputTokens < 30000 {
		t.Errorf("usage = %+v", out.Usage)
	}
	notes := 0
	for _, s := range rec.steps {
		if s.Kind == StepNote && strings.Contains(s.Summary, "estimate") {
			notes++
		}
	}
	if notes != 1 {
		t.Errorf("%d notes say the tokens are estimated, want 1", notes)
	}
}

func TestShortCutOffRepliesDoNotBlameTheContextWindowWithoutReportedUsage(t *testing.T) {
	cut := &llm.Reply{Stop: llm.StopMaxTokens}
	model := &llmtest.Scripted{Replies: []any{cut, cut, cut, calls(submitCall("c1", "Done."))}}
	if out := runOn(context.Background(), model, &fakeBackend{}, &recorder{}, testConfig()); out.Failure != nil {
		t.Errorf("failure = %v, want the run to go on", out.Failure)
	}
}

func TestAFailedModelCallKeepsItsErrorOutOfTheRun(t *testing.T) {
	rec := &recorder{}
	model := &llmtest.Scripted{Replies: []any{errors.New("401 for key " + awsKey)}}
	out := runOn(context.Background(), model, &fakeBackend{}, rec, testConfig())
	keepsNoCredential(t, everything(t, out, rec, model))
}
