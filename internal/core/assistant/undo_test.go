package assistant

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// What a change left is compared with what is there now, by the fields the undo would write and nothing else.
func TestChangeStands(t *testing.T) {
	id := map[string]string{"id": "x1"}
	const asset, terms, me, members = "/api/v1/assets/x1", "/api/v1/assets/terms/x1", "/api/v1/users/me", "/api/v1/products/resolved-assets/x1"
	addTag := apiCall{Operation: "postAssetsTagsID", PathParams: id, Body: body(map[string]string{"tag": "pii"})}
	removeTag := apiCall{Operation: "deleteAssetsTagsID", PathParams: id, Body: body(map[string]string{"tag": "pii"})}
	link := apiCall{Operation: "postAssetsTermsID", PathParams: id, Body: body(map[string][]string{"term_ids": {"g1"}})}
	unlink := apiCall{Operation: "deleteAssetsTermsID", PathParams: id, Body: body(map[string]string{"term_id": "g1"})}
	describe := apiCall{Operation: "putAssetsID", PathParams: id, Body: body(map[string]string{"user_description": "Every order. "})}
	leave := apiCall{Operation: "deleteProductsAssetsIDAssetID", PathParams: map[string]string{"id": "x1", "assetId": "a1"}}
	dark := apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"theme": "dark"}})}
	mute := apiCall{Operation: "putUsersPreferences", Body: body(map[string]any{"preferences": map[string]any{"notifications": map[string]bool{"mention": false}}})}
	for name, tc := range map[string]struct {
		change        apiCall
		at, now       string
		stands, known bool
	}{
		"the tag and another added since":      {addTag, asset, `{"id":"x1","tags":["pii","someone else's"]}`, true, true},
		"the tag was taken off since":          {addTag, asset, `{"id":"x1","tags":["someone else's"]}`, false, true},
		"the removed tag is still off":         {removeTag, asset, `{"id":"x1","tags":["other"]}`, true, true},
		"the removed tag was added again":      {removeTag, asset, `{"id":"x1","tags":["pii"]}`, false, true},
		"the term and another linked since":    {link, terms, `[{"term_id":"g1"},{"term_id":"g2"}]`, true, true},
		"the term was unlinked since":          {link, terms, `[{"term_id":"g2"}]`, false, true},
		"the unlinked term is still off":       {unlink, terms, `[]`, true, true},
		"the unlinked term was linked again":   {unlink, terms, `[{"term_id":"g1"}]`, false, true},
		"the description, with its tags new":   {describe, asset, `{"id":"x1","user_description":"Every order.","tags":["new"]}`, true, true},
		"the description was edited since":     {describe, asset, `{"id":"x1","user_description":"Every order, by Bob."}`, false, true},
		"the description was cleared since":    {describe, asset, `{"id":"x1"}`, false, true},
		"the asset is still out":               {leave, members, `{"manual_assets":["a2"],"dynamic_assets":["a3"],"total":2}`, true, true},
		"the asset was added back":             {leave, members, `{"manual_assets":["a1"],"total":1}`, false, true},
		"more assets than the API lists":       {leave, members, `{"manual_assets":["a2"],"total":300}`, false, false},
		"the theme, with the language new":     {dark, me, `{"preferences":{"theme":"dark","language":"es"}}`, true, true},
		"the theme was changed since":          {dark, me, `{"preferences":{"theme":"auto"}}`, false, true},
		"the notification, beside others":      {mute, me, `{"preferences":{"notifications":{"mention":false,"system":true}}}`, true, true},
		"the notification was turned on since": {mute, me, `{"preferences":{"notifications":{"mention":true,"system":true}}}`, false, true},
		"a record the person cannot read now":  {describe, "/elsewhere", `{}`, false, false},
		"a change with nothing to compare by":  {apiCall{Operation: "postGlossary", Body: body(map[string]string{"name": "ARR", "definition": "Recurring revenue."})}, asset, `{}`, false, false},
	} {
		p, err := prepare(tc.change)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		stands, known := changeStands(t.Context(), &transport{api: readsAPI{tc.at: tc.now}, token: "t"}, p, tc.change.PathParams)
		if stands != tc.stands || known != tc.known {
			t.Errorf("%s: stands, known = %v, %v, want %v, %v", name, stands, known, tc.stands, tc.known)
		}
	}
}

// A stored change gives back the call it was made from, whatever its ids hold.
func TestAStoredChangeIsReadBack(t *testing.T) {
	c := apiCall{Operation: "deleteProductsAssetsIDAssetID", PathParams: map[string]string{"id": "a/b", "assetId": "c d?e"}}
	p, err := prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	got, params, err := restore(&Action{Operation: c.Operation, Method: p.method, Path: p.target, Body: p.body})
	if err != nil || got.op != p.op || params["id"] != "a/b" || params["assetId"] != "c d?e" {
		t.Errorf("restored %+v %v, %v", got, params, err)
	}
	if _, _, err := restore(&Action{Operation: "deleteUsersID", Path: "/api/v1/users/u1"}); err == nil {
		t.Error("an operation that is not allowed was restored")
	}
}

func TestUndoLeavesALaterEditAlone(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"},
			"body": map[string]string{"user_description": "Every order."}})),
		answer("Done."),
	)
	is := func(text string) {
		h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","user_description":"` + text + `"}`}
	}
	is("Orders.")
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Describe orders as every order", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	// Someone edits it while the card waits: that is what an undo has to put back
	is("Orders, by Bob.")
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}

	is("Every order, checked by Carol.")
	if _, err := h.svc.Undo(t.Context(), h.alice, a.ID); !errors.Is(err, ErrUndoChanged) {
		t.Fatalf("undo over a later edit = %v", err)
	}
	h.api.get = nil
	if w := h.api.writes(); len(w) != 1 {
		t.Fatalf("a refused undo wrote: %+v", w)
	}

	// The refusal did not spend it
	is("Every order.")
	if got, err := h.svc.Undo(t.Context(), h.alice, a.ID); err != nil || got.UndoneAt == nil {
		t.Fatalf("undo = %+v, %v", got, err)
	}
	w := h.api.writes()
	if len(w) != 2 || w[1].method != http.MethodPut || w[1].body != `{"user_description":"Orders, by Bob."}` {
		t.Errorf("writes = %+v", w)
	}
}

// A tag someone else added while the card waited is theirs: the change adds nothing, so there is nothing of it to undo.
func TestAChangeThatAddedNothingHasNoUndo(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolCallAPI, map[string]any{"operation": "postAssetsTagsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{"tag": "pii"}})),
		answer("Done."),
	)
	h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","tags":[]}`}
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Tag orders as pii", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	if a.Undo == nil {
		t.Fatal("no undo was offered")
	}
	h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","tags":["pii"]}`}
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Undo(t.Context(), h.alice, a.ID); !errors.Is(err, ErrUndoClosed) {
		t.Fatalf("undo = %v", err)
	}
}

// A description is taken back even when it was the asset's first, and the empty fields a model sends beside it neither show on the card nor cost the undo.
func TestAFirstDescriptionCanBeTakenBack(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"},
			"body": map[string]any{"user_description": "Every order.", "environments": map[string]any{}, "tags": []string{}}})),
		answer("Done."),
	)
	is := func(described string) {
		h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","description":"From the source."` + described + `}`}
	}
	is("")
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Describe orders as every order", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	if want := []FieldChange{{Field: "Description", Before: "From the source.", After: "Every order."}}; !slices.Equal(a.Display.Changes, want) {
		t.Errorf("changes = %+v, want %+v", a.Display.Changes, want)
	}
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}
	is(`,"user_description":"Every order."`)
	if _, err := h.svc.Undo(t.Context(), h.alice, a.ID); err != nil {
		t.Fatal(err)
	}
	w := h.api.writes()
	if len(w) != 2 || w[1].body != `{"user_description":""}` {
		t.Errorf("writes = %+v", w)
	}
}

// A description written where the asset's source would write over it, or under one people wrote, is asked for again in the field people write.
func TestADescriptionIsWrittenWhereItLasts(t *testing.T) {
	for name, c := range map[string]struct {
		record string
		asks   int
	}{
		"from a source":         {`,"sources":[{"name":"PostgreSQL"}]`, 2},
		"described by a person": {`,"user_description":"By Bob."`, 2},
		"added by hand":         {``, 1},
	} {
		t.Run(name, func(t *testing.T) {
			update := func(field string) *llm.Reply {
				return calls(call("c-"+field, toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{field: "Every order."}}))
			}
			h := newHarness(t, PlanLimits{}, update("description"), update("user_description"))
			h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","description":"Orders."` + c.record + `}`}
			e := &events{}
			if err := h.svc.Send(t.Context(), h.alice, "", "Describe orders as every order", nil, e); err != nil {
				t.Fatal(err)
			}
			if len(h.model.Turns) != c.asks {
				t.Fatalf("the model was asked %d times, want %d", len(h.model.Turns), c.asks)
			}
			want := `{"user_description":"Every order."}`
			if c.asks == 1 {
				want = `{"description":"Every order."}`
			}
			if a := pendingAction(t, e); string(a.Body) != want {
				t.Errorf("the card asks for %s, want %s", a.Body, want)
			}
		})
	}
}

// The panel offers Undo from the card the approval sends, before any reload.
func TestAnApprovedChangeSaysWhenItWasDecided(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolCallAPI, map[string]any{"operation": "putUsersPreferences", "body": map[string]any{"preferences": map[string]any{"theme": "dark"}}})),
		answer("Dark mode is on."),
	)
	h.api.get = map[string]string{"/api/v1/users/me": `{"id":"u1","preferences":{"theme":"light"}}`}
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Dark mode please", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	e = &events{}
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, e); err != nil {
		t.Fatal(err)
	}
	sent, ok := e.last("action").(*Action)
	if !ok || sent.Undo == nil || sent.DecidedAt == nil || !sent.DecidedAt.Equal(h.clock) {
		t.Errorf("the card = %+v", sent)
	}
}
