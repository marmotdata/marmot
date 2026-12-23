package agent

import (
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
	out := Run(t.Context(), model, &fakeBackend{}, &recorder{}, testConfig())
	if out.Failure != nil || !strings.HasPrefix(model.Turns[1].Text, llm.CallAgain) {
		t.Errorf("failure = %+v, second turn = %q", out.Failure, model.Turns[1].Text)
	}
	model = &llmtest.Scripted{Replies: []any{garbled, garbled, calls(submitCall("c1", "Nothing to report."))}}
	if out = Run(t.Context(), model, &fakeBackend{}, &recorder{}, testConfig()); out.Failure == nil || out.Failure.Code != CodeModelError {
		t.Errorf("failure = %+v, want a model error", out.Failure)
	}
}
