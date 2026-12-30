package tasks

import (
	"errors"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

func done(text string) func(llm.Turn) *llm.Reply {
	return reply(toolCall("s", "submit_result", map[string]any{"outcome": "completed", "summary": text}))
}

// A task keeps to the model its owner chose: when that connection is gone it stops, says why and never falls back on another.
func TestATaskWhoseModelWasRemovedIsPausedAndNeverFallsBack(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	own := &scripted{replies: []func(llm.Turn) *llm.Reply{done("Done.")}}
	h.models.byID = map[string]*modelconn.Resolved{"conn-own": {Model: own, Connection: modelconn.Connection{ID: "conn-own", Name: "Local model", ContextTokens: 64000}}}

	in := ordersTask()
	in.ModelConnectionID = "conn-none"
	_, err := h.svc.Create(ctx, h.alice, in)
	wantInvalid(t, err, "model_connection_id")

	in.ModelConnectionID = "conn-own"
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if task.ModelConnectionID != "conn-own" || task.Model != "Local model" {
		t.Errorf("the task names its model: %q %q", task.ModelConnectionID, task.Model)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	run := h.runOne(t)
	if run.Status != StatusSucceeded || run.ModelConnectionID != "conn-own" || run.ModelConnectionName != "Local model" || len(own.turns) != 1 {
		t.Fatalf("the run used the chosen connection: %+v", run)
	}

	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	h.models.byID = nil
	run = h.runOne(t)
	if run.Status != StatusFailed || run.ErrorCode != CodeModelUnavailable {
		t.Errorf("run: %s %s", run.Status, run.ErrorCode)
	}
	if len(own.turns) != 1 || len(h.model.turns) != 0 {
		t.Error("another model was asked instead")
	}
	got, _ := h.svc.Get(ctx, task.ID)
	if got.Enabled || got.DisabledReason != msgModelRemoved || got.Model != "" {
		t.Errorf("paused, with why: enabled=%v reason=%q model=%q", got.Enabled, got.DisabledReason, got.Model)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); !errors.Is(err, ErrModelRemoved) {
		t.Errorf("running it: %v", err)
	}
	if _, err := h.svc.Resume(ctx, h.alice, task.ID); !errors.Is(err, ErrModelRemoved) {
		t.Errorf("resuming it: %v", err)
	}
}

// Without a model a task that starts on its own fails and stays on, so connecting one is all it takes.
func TestNoModelFailsTheRunAndKeepsTheTaskOn(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	h.models.err = modelconn.ErrNoModel
	if run := h.runOne(t); run.ErrorCode != CodeNoModel {
		t.Errorf("run: %s %s", run.Status, run.ErrorCode)
	}
	if got, _ := h.svc.Get(ctx, task.ID); !got.Enabled {
		t.Error("the task was paused")
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); !errors.Is(err, ErrNoModel) {
		t.Errorf("run now: %v", err)
	}
	if _, err := h.svc.Draft(ctx, h.alice, DraftInput{Description: "Count orders"}); !errors.Is(err, ErrDraftUnavailable) {
		t.Errorf("draft: %v", err)
	}
	if c := h.svc.Capabilities(ctx); c.Enabled || c.Reason != ReasonNoModel || c.Model != "" {
		t.Errorf("capabilities: %+v", c)
	}
	h.models.err = errors.New("the stored key cannot be read")
	if c := h.svc.Capabilities(ctx); c.Enabled || c.Reason != ReasonModelUnavailable {
		t.Errorf("capabilities: %+v", c)
	}
	h.models.err = nil
	if c := h.svc.Capabilities(ctx); !c.Enabled || c.Reason != "" || c.Model != "Default model" {
		t.Errorf("capabilities: %+v", c)
	}
	h.models.err = modelconn.ErrNoDefault
	if c := h.svc.Capabilities(ctx); c.Enabled || c.Reason != ReasonNoDefault || c.Model != "" {
		t.Errorf("capabilities: %+v", c)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); !errors.Is(err, ErrNoDefaultModel) || !errors.Is(err, ErrNoModel) {
		t.Errorf("run now: %v", err)
	}
	if _, err := h.svc.Draft(ctx, h.alice, DraftInput{Description: "Count orders"}); !errors.Is(err, ErrDraftNoDefault) || !errors.Is(err, ErrDraftUnavailable) {
		t.Errorf("draft: %v", err)
	}
}

func TestAContextWindowTooSmallEndsTheRunBeforeAnythingIsSent(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	h.models.contextTokens = 9000
	run := h.runOne(t)
	if run.ErrorCode != CodeContextTooSmall || !strings.Contains(run.Error, "context window") {
		t.Errorf("run: %s %q", run.ErrorCode, run.Error)
	}
	if _, err := h.svc.Draft(ctx, h.alice, DraftInput{Description: "Count orders"}); !errors.Is(err, ErrDraftModelTooSmall) {
		t.Errorf("draft: %v", err)
	}
	if len(h.model.turns) != 0 {
		t.Error("the model was called")
	}
}

func TestTextThatHoldsACredentialIsRefusedAndNotStored(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	const key = "AKIAIOSFODNN7421ABCD"
	for field, set := range map[string]func(*Input){
		"name":        func(in *Input) { in.Name = "rotate " + key },
		"description": func(in *Input) { in.Description = "uses " + key },
		"prompt":      func(in *Input) { in.Prompt = "Sign in with " + key },
	} {
		in := ordersTask()
		set(&in)
		_, err := h.svc.Create(ctx, h.alice, in)
		wantInvalid(t, err, field)
		if !errors.Is(err, ErrSecretRefused) || strings.Contains(err.Error(), key) {
			t.Errorf("%s: %v", field, err)
		}
	}
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Rename(ctx, h.alice, task.ID, "rotate "+key); !errors.Is(err, ErrSecretRefused) {
		t.Errorf("rename: %v", err)
	}
	in := ordersTask()
	in.Prompt = "Sign in with " + key
	if _, err := h.svc.Update(ctx, h.alice, task.ID, in); !errors.Is(err, ErrSecretRefused) {
		t.Errorf("update: %v", err)
	}
	for _, d := range []DraftInput{{Description: "Sign in with " + key}, {Description: "Count orders", Guidance: "use " + key}} {
		if _, err := h.svc.Draft(ctx, h.alice, d); !errors.Is(err, ErrSecretRefused) {
			t.Errorf("draft: %v", err)
		}
	}
	var stored int
	if err := h.svc.store.db.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM tasks t WHERE t::text LIKE '%'||$1||'%') + (SELECT COUNT(*) FROM task_drafts) + (SELECT COUNT(*) FROM task_action_events l WHERE l::text LIKE '%'||$1||'%')`, key).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 || len(h.model.turns) != 0 {
		t.Errorf("%d rows hold it and the model was called %d times", stored, len(h.model.turns))
	}
}

// Text that comes with an event is stored with its run, so a credential in it goes first, before it is cut to size.
func TestEventDetailIsRedacted(t *testing.T) {
	got := untrustedDetail("db password=hunter2hunter2 refused, key AKIAIOSFODNN7421ABCD, 3 attempts")
	if strings.Contains(got, "AKIA") || !strings.Contains(got, "3 attempts") {
		t.Errorf("detail %q", got)
	}
	if got := untrustedDetail(strings.Repeat("x", maxAlertDetail-11) + " AKIAIOSFODNN7421ABCD"); strings.Contains(got, "AKIA") {
		t.Error("half a credential is left at the cut")
	}
}
