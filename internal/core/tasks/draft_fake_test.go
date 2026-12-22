package tasks

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestFakeDraftModelDraftsFromTheCatalogue(t *testing.T) {
	cat := testCatalogue(t)
	cat.Sources = []draftSource{
		{Name: servedSource, Plugin: "kubernetes", Tools: []draftToolInfo{{Action: "workload_status", Title: "Read a workload's status", Kind: "read"}}},
		{Name: "chat", Plugin: "discord", Tools: []draftToolInfo{{Action: "post_report", Title: "Post a report", Kind: "write", Approvals: 1,
			Params: []draftParamInfo{{Name: "channel", Type: "string", Allowed: []string{"alerts", "homelab"}}}}}},
	}
	chat := cat.tools[toolKey("chat", "post_report")]
	chat.plugin = "discord"
	cat.tools[toolKey("chat", "post_report")] = chat
	user, err := draftUserTurn(cat, DraftInput{Description: "Morning report"})
	if err != nil {
		t.Fatal(err)
	}
	conv := NewFakeDraftModel().Start(draftSystemPrompt, []llm.ToolDef{draftToolDef()})
	reply, err := conv.Send(t.Context(), llm.Turn{Text: user})
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := draftInput(reply)
	if !ok {
		t.Fatalf("the fake proposes a task: %+v", reply)
	}
	var p proposedTask
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	d := cat.check(p, "Morning report")
	if len(d.Dropped) != 0 || len(d.Reads) != 1 || len(d.Writes) != 1 || d.Trigger.Type != TriggerSchedule {
		t.Fatalf("what it proposes passes the same checks as a real draft: %+v", d)
	}
	if d.Summary == "" || len(d.Steps) != 4 || len(d.Questions) != 2 || len(d.Questions[0].Options) != 2 {
		t.Errorf("it shows every part of the review: %+v", d)
	}
	if got := d.Writes[0].Binding.Params["channel"].Values; strings.Join(got, ",") != "homelab" || d.Writes[0].Plugin != "discord" {
		t.Errorf("the report goes to #homelab when the policy allows it: %v", got)
	}

	user, _ = draftUserTurn(cat, DraftInput{Description: "Morning report", Guidance: "Only when something is wrong"})
	reply, _ = NewFakeDraftModel().Start(draftSystemPrompt, []llm.ToolDef{draftToolDef()}).Send(t.Context(), llm.Turn{Text: user})
	raw, _ = draftInput(reply)
	_ = json.Unmarshal(raw, &p)
	if d := cat.check(p, "x"); len(d.Questions) != 0 || !strings.Contains(strings.Join(d.Assumptions, "|"), "Only when something is wrong") {
		t.Errorf("a redraft with answers asks nothing more: %+v", d)
	}

	if _, err := NewFakeDraftModel().Start("run", nil).Send(t.Context(), llm.Turn{Text: "go"}); !errors.Is(err, ErrFakeModel) {
		t.Errorf("the fake cannot run a task: %v", err)
	}
}

// Names in the catalogue come from the instance and its runners, so hidden characters in them are dropped before the drafting model reads them, as everywhere else catalogue text reaches a model.
func TestTheDraftTurnDropsHiddenCharactersFromNames(t *testing.T) {
	cat := testCatalogue(t)
	cat.People = []draftPerson{{Name: "Jo\u200bSmith", Username: "jo\U000E0041"}}
	cat.Sources = []draftSource{{Name: servedSource, Plugin: "kubernetes", Tools: []draftToolInfo{{Action: "workload_status", Title: "Read\u202e status", Kind: "read"}}}}
	user, err := draftUserTurn(cat, DraftInput{Description: "Morning report"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []rune{0x200B, 0xE0041, 0x202E} {
		if strings.ContainsRune(user, r) {
			t.Errorf("the draft turn carries U+%04X", r)
		}
	}
	if !strings.Contains(user, "JoSmith") || !strings.Contains(user, "Read status") {
		t.Errorf("the names lost their visible text: %s", user)
	}
}

// The fixes a review asks for quote catalogue and proposal names, so hidden characters in them are dropped before the drafting model reads them, whether the fix goes back as text or as a tool result.
func TestTheRepairTurnDropsHiddenCharacters(t *testing.T) {
	r := reviewedDraft{issues: []draftIssue{{Code: "x", Fix: "Use the source k8s\u200b, not prod\U000E0041.\u202e"}}}
	reply := &llm.Reply{Calls: []llm.ToolCall{{ID: "c1"}}}
	for name, turn := range map[string]llm.Turn{"text": repairTurn(reply, "", r), "result": repairTurn(reply, "c1", r)} {
		got := turn.Text
		if len(turn.Results) > 0 {
			got = turn.Results[0].Content
		}
		for _, ch := range []rune{0x200B, 0xE0041, 0x202E} {
			if strings.ContainsRune(got, ch) {
				t.Errorf("%s: the repair turn carries U+%04X", name, ch)
			}
		}
		if !strings.Contains(got, "Use the source k8s, not prod.") {
			t.Errorf("%s: the fix lost its visible text: %q", name, got)
		}
	}
}

func draftInput(reply *llm.Reply) (json.RawMessage, bool) {
	c, ok := draftToolCall(reply)
	return c.Input, ok
}
