package assistant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Every example the model is shown passes the check its call will meet, so following an example never ends in an error.
func TestEveryExampleBodyPassesItsOwnCheck(t *testing.T) {
	_, list, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range list {
		body := exampleBody(op)
		if body == nil {
			continue
		}
		if err := checkBody([]byte(plainJSON(body)), op.Body); err != nil {
			t.Errorf("%s: the example %s fails: %v", op.Name, plainJSON(body), err)
		}
	}
}

func TestABodyInTheWrongShapeNamesTheRightOne(t *testing.T) {
	prefs := func(body string) error {
		_, err := prepare(apiCall{Operation: "putUsersPreferences", Body: json.RawMessage(body)})
		return err
	}
	const example = `{"preferences":{"theme":"dark"}}`
	for body, want := range map[string]string{
		`{"theme":"dark"}`:                  "preferences is required",
		``:                                  "preferences is required",
		`{"preferences":"dark"}`:            "preferences must be an object",
		`{"preferences":{"theme":"peat"}}`:  `preferences.theme must be one of light, dark, auto, not "peat"`,
		`{"preferences":{"theme":true}}`:    "preferences.theme must be a string",
		`{"preferences":{},"theme":"dark"}`: `the body has no field "theme"`,
		`{"preferences":{"notifications":{"mention":"no"}}}`: "preferences.notifications.mention must be true or false",
	} {
		err := prefs(body)
		if err == nil {
			t.Errorf("%s was taken", body)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, want) || !strings.Contains(msg, "theme?: light|dark|auto") || !strings.Contains(msg, example) {
			t.Errorf("%s: %s", body, msg)
		}
	}
	for _, body := range []string{example, `{"preferences":{"language":"en","tour":{"status":"done"}}}`} {
		if err := prefs(body); err != nil {
			t.Errorf("%s was refused: %v", body, err)
		}
	}

	if _, err := prepare(apiCall{Operation: "postAssetsTagsID", PathParams: map[string]string{"id": "a1"}, Body: json.RawMessage(`{"tag":3}`)}); err == nil || !strings.Contains(err.Error(), "tag must be a string") {
		t.Errorf("a number for a string was taken: %v", err)
	}
}

func TestFindOperationAndTheHintsShowThePreferencesBody(t *testing.T) {
	var out []struct {
		Name    string         `json:"name"`
		Body    map[string]any `json:"body"`
		Example map[string]any `json:"example_call"`
	}
	if err := json.Unmarshal([]byte(findOperations("putUsersPreferences")), &out); err != nil || len(out) == 0 {
		t.Fatalf("%v %v", out, err)
	}
	if got := plainJSON(out[0].Example["body"]); got != `{"preferences":{"theme":"dark"}}` {
		t.Errorf("example body = %s", got)
	}
	if out[0].Body["required"] == nil {
		t.Errorf("the schema does not say preferences is required: %v", out[0].Body)
	}

	matched, _ := match("Switch me to peat mode", nil, nil)
	hints := hintLines(matched)
	if !strings.Contains(hints, `putUsersPreferences (call_api operation)`) || !strings.Contains(hints, `body such as {"preferences":{"theme":"dark"}}`) || !strings.Contains(hints, "Peat is dark") {
		t.Errorf("hints = %s", hints)
	}
}

// A body the API would refuse, or take and ignore, comes back to the model as an error and never becomes a card; the corrected call does, and once it runs the model hears that the app already shows it.
func TestAWrongBodyNeverBecomesACard(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolCallAPI, map[string]any{"operation": "putUsersPreferences", "body": map[string]any{"theme": "dark"}, "reason": "Dark mode."})),
		func(turn llm.Turn) *llm.Reply {
			if len(turn.Results) != 1 || !turn.Results[0].IsError || !strings.Contains(turn.Results[0].Content, `{"preferences":{"theme":"dark"}}`) {
				t.Errorf("the model was not told the shape: %+v", turn.Results)
			}
			return calls(call("c2", toolCallAPI, map[string]any{"operation": "putUsersPreferences", "body": map[string]any{"preferences": map[string]any{"theme": "dark"}}, "reason": "Dark mode."}))
		},
		func(turn llm.Turn) *llm.Reply {
			if len(turn.Results) != 1 || turn.Results[0].IsError || !strings.Contains(turn.Results[0].Content, "Do not tell the person to reload") {
				t.Errorf("the model was not told the theme already changed: %+v", turn.Results)
			}
			return answer("Done: you're on the dark theme.")
		},
	)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Switch me to dark mode", nil, e); err != nil {
		t.Fatal(err)
	}
	cards := 0
	for _, name := range e.list {
		if name == "action" {
			cards++
		}
	}
	if cards != 1 {
		t.Fatalf("%d cards for one change: %v", cards, e.list)
	}
	a := pendingAction(t, e)
	if string(a.Body) != `{"preferences":{"theme":"dark"}}` {
		t.Errorf("card body = %s", a.Body)
	}
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}
	if w := h.api.writes(); len(w) != 1 || w[0].body != `{"preferences":{"theme":"dark"}}` {
		t.Fatalf("writes = %+v", w)
	}
}
