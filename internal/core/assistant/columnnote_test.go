package assistant

import (
	"encoding/json"
	"strings"
	"testing"
)

// The person is only asked about a column the table has, and its card compares with the markers the schema tab shows.
func TestANoteOnAColumnIsCheckedBeforeThePersonIsAsked(t *testing.T) {
	const asset = `{"id":"a1","name":"orders","type":"Table","providers":["postgres"],"schema":{"columns":"[{\"column_name\":\"email\"},{\"column_name\":\"total\"}]"}}`
	note := func(schema, path string) map[string]any {
		return map[string]any{"operation": "putAssetsFieldAnnotationsID", "path_params": map[string]any{"id": "a1"}, "body": map[string]any{"schema": schema, "path": path, "pii": true}, "reason": "Asked."}
	}
	h := newHarness(t, PlanLimits{}, calls(call("c1", toolCallAPI, note("", "emial"))), calls(call("c2", toolCallAPI, note("", "email"))), answer("Marked."))
	h.api.get = map[string]string{
		"/api/v1/assets/a1":                   asset,
		"/api/v1/assets/field-annotations/a1": `{"annotations":[{"schema":"columns","path":"email","pii":false,"certified":true,"description":"Where receipts go"}]}`,
	}
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "mark the emial column of orders as personal data", nil, e); err != nil {
		t.Fatal(err)
	}
	refused := h.model.Turns[1].Results
	if len(refused) != 1 || !refused[0].IsError || !strings.Contains(refused[0].Content, "Did you mean email?") || !strings.Contains(refused[0].Content, "not asked") {
		t.Fatalf("the model heard %+v", refused)
	}
	a := pendingAction(t, e)
	var body struct{ Schema, Path string }
	if err := json.Unmarshal(a.Body, &body); err != nil || body.Schema != "columns" || body.Path != "email" {
		t.Fatalf("the card is for %s (%v)", a.Body, err)
	}
	if n := len(h.api.writes()); n != 0 {
		t.Fatalf("%d writes before anyone agreed", n)
	}
}
