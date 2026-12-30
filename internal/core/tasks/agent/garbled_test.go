package agent

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

// A call the model's own server could not read is asked for once more, and a second one in a row ends the run.
func TestACallTheServerCouldNotReadIsAskedForAgain(t *testing.T) {
	garbled := errors.New("status 500: error parsing tool call: invalid character 'W' looking for beginning of value")
	model := &llmtest.Scripted{Replies: []any{garbled, calls(submitCall("c1", "Nothing to report."))}}
	out := runOn(t.Context(), model, &fakeBackend{}, &recorder{}, testConfig())
	if out.Failure != nil || !strings.HasPrefix(model.Turns[1].Text, llm.CallAgain) {
		t.Errorf("failure = %+v, second turn = %q", out.Failure, model.Turns[1].Text)
	}
	model = &llmtest.Scripted{Replies: []any{garbled, garbled, calls(submitCall("c1", "Nothing to report."))}}
	if out = runOn(t.Context(), model, &fakeBackend{}, &recorder{}, testConfig()); out.Failure == nil || out.Failure.Code != CodeModelError {
		t.Errorf("failure = %+v, want a model error", out.Failure)
	}
}

// A call whose input could not be read reaches the run as a JSON string. A tool that takes no input does not run on it either.
func TestACallWithUnreadableInputRunsNothing(t *testing.T) {
	for _, tool := range []string{toolListSources, toolCheckChanges, toolPipelineRuns} {
		model := &llmtest.Scripted{Replies: []any{
			calls(llm.ToolCall{ID: "c1", Name: tool, Input: json.RawMessage(`"{\"hours\": oops"`)}),
			calls(submitCall("c2", "Nothing to report.")),
		}}
		if out := runOn(t.Context(), model, &actingBackend{}, &recorder{}, actingConfig()); out.Failure != nil {
			t.Fatal(out.Failure)
		}
		if r := model.Turns[1].Results[0]; !r.IsError || !strings.Contains(r.Content, "not valid JSON for this tool") {
			t.Errorf("%s was told %+v", tool, r)
		}
	}
}
