package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

func failedRun() PipelineRun {
	started := time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC)
	finished := started.Add(3 * time.Minute)
	return PipelineRun{
		Pipeline: "shop-postgres", Source: "postgresql", Status: "failed",
		StartedAt: started, FinishedAt: &finished,
		AssetsCreated: 17, Error: "connection refused " + strings.Repeat("x", 1000),
	}
}

// The agent can answer "did anything fail to load" from the runs
// themselves, and repeat a number they give without a query behind it.
func TestRecentPipelineRunsAnswerWhatFailedToLoad(t *testing.T) {
	model := &llmtest.Scripted{Replies: []any{
		calls(call("c1", toolPipelineRuns, map[string]any{"hours": 999, "status": "failed", "pipeline": " shop-postgres ", "limit": 500})),
		calls(call("c2", toolSubmitResult, map[string]any{"outcome": OutcomeCompleted, "summary": "shop-postgres failed overnight after creating 17 assets."})),
	}}
	backend := &fakeBackend{runs: &PipelineRunPage{Runs: []PipelineRun{failedRun()}, More: true}}
	rec := &recorder{}

	out := runOn(context.Background(), model, backend, rec, testConfig())
	if out.Failure != nil {
		t.Fatalf("failed: %v", out.Failure)
	}
	got := backend.runSearch[0]
	want := PipelineRunSearch{Since: testConfig().Now.Add(-168 * time.Hour), Status: "failed", Pipeline: "shop-postgres", Limit: 50}
	if got != want {
		t.Errorf("search = %+v, want %+v", got, want)
	}
	content := resultText(model.Turns[1], 0)
	if !strings.Contains(content, `"error": "connection refused`) || strings.Contains(content, strings.Repeat("x", 400)) {
		t.Errorf("the failure's reason must be given, cut short: %q", content)
	}
	if !strings.Contains(content, "More runs started") {
		t.Errorf("a cut page must say so: %q", content)
	}
	step := rec.find(toolPipelineRuns, StepOK)
	if step == nil || !strings.Contains(step.Output, `"assets_created": 17`) {
		t.Fatalf("the runs read must be kept with the run: %+v", step)
	}
}

func TestRecentPipelineRunsRefusesAnUnknownStatusAndPassesRefusalsOn(t *testing.T) {
	model := &llmtest.Scripted{Replies: []any{
		calls(call("c1", toolPipelineRuns, map[string]any{"status": "broken"})),
		calls(call("c2", toolPipelineRuns, map[string]any{})),
		calls(submitCall("c3", "Nothing to report.")),
	}}
	backend := &fakeBackend{runsErr: &ToolError{Denied: true, Message: "The principal this task runs as may not see pipeline runs."}}
	rec := &recorder{}

	if out := runOn(context.Background(), model, backend, rec, testConfig()); out.Failure != nil {
		t.Fatalf("failed: %v", out.Failure)
	}
	if !strings.Contains(resultText(model.Turns[1], 0), "status must be one of") || len(backend.runSearch) != 1 {
		t.Errorf("an unknown status must be refused before the backend: %q", resultText(model.Turns[1], 0))
	}
	if got := backend.runSearch[0]; got.Limit != 20 || !got.Since.Equal(testConfig().Now.Add(-24*time.Hour)) {
		t.Errorf("defaults = %+v", got)
	}
	if rec.find(toolPipelineRuns, StepDenied) == nil {
		t.Error("a refusal must be recorded as denied")
	}
}
