package assistant

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const (
	ana     = "7a0f5d0e-3b8e-4d0c-8f47-0f1f6c1f0a01"
	marek   = "7a0f5d0e-3b8e-4d0c-8f47-0f1f6c1f0a02"
	support = "7a0f5d0e-3b8e-4d0c-8f47-0f1f6c1f0a03"
	unknown = "7a0f5d0e-3b8e-4d0c-8f47-0f1f6c1f0a09"
)

func ownersAPI() readsAPI {
	return readsAPI{
		"/api/v1/users/me":                                    `{"id":"` + ana + `","name":"Ana Ruiz","username":"ana"}`,
		"/api/v1/teams/" + support:                            `{"id":"` + support + `","name":"Support"}`,
		"/api/v1/assets/t1":                                   `{"id":"t1","name":"tickets"}`,
		"/api/v1/assets/owners/?asset_id=t1":                  `{"owners":[{"type":"user","id":"` + marek + `","name":"Marek Nowak","username":"marek"}]}`,
		"/api/v1/owners/search?limit=50&q=marek":              `{"owners":[{"type":"user","id":"` + marek + `","name":"Marek Nowak","username":"marek"},{"type":"user","id":"x","name":"Marek Novotny","username":"marek.n"}]}`,
		"/api/v1/owners/search?limit=50&q=support":            `{"owners":[{"type":"team","id":"` + support + `","name":"Support"}]}`,
		"/api/v1/owners/search?limit=50&q=Mar":                `{"owners":[{"type":"user","id":"` + marek + `","name":"Marek Nowak","username":"marek"},{"type":"team","id":"y","name":"Marketing"}]}`,
		"/api/v1/owners/search?limit=50&q=Kim":                `{"owners":[{"type":"user","id":"k1","name":"Kim","username":"kim.a"},{"type":"user","id":"k2","name":"Kim","username":"kim.b"}]}`,
		"/api/v1/owners/search?limit=50&q=" + "Nobody+At+All": `{"owners":[]}`,
	}
}

func addOwner(kind, id string) apiCall {
	return apiCall{Operation: opAddOwner, Query: map[string]any{"asset_id": "t1"}, Body: body(map[string]string{"owner_type": kind, "owner_id": id})}
}

// An owner is found from what a person calls them, and one Marmot cannot name is never put on a card.
func TestAnOwnerIsFoundByWhatTheyAreCalled(t *testing.T) {
	tr := &transport{api: ownersAPI(), token: "t"}
	for name, tc := range map[string]struct {
		call            apiCall
		owner, id, kind string
		problem         string
	}{
		"the person asking":           {call: addOwner("user", "me"), owner: "Ana Ruiz", id: ana, kind: "user"},
		"the person asking, by id":    {call: addOwner("user", ana), owner: "Ana Ruiz", id: ana, kind: "user"},
		"a username":                  {call: addOwner("user", "marek"), owner: "Marek Nowak", id: marek, kind: "user"},
		"a team given as a user":      {call: addOwner("user", "support"), owner: "Support", id: support, kind: "team"},
		"a team by id":                {call: addOwner("team", support), owner: "Support", id: support, kind: "team"},
		"an owner it has, by id":      {call: addOwner("user", marek), owner: "Marek Nowak", id: marek, kind: "user"},
		"an id nothing names":         {call: addOwner("user", unknown), problem: "no name was found"},
		"part of a name":              {call: addOwner("user", "Mar"), problem: "nobody is called exactly \"Mar\"; there is\n<data-ab12>\nuser Marek Nowak (marek), team Marketing\n</data-ab12>\n"},
		"a name two people have":      {call: addOwner("user", "Kim"), problem: "user Kim (kim.a), user Kim (kim.b)"},
		"a name nobody has":           {call: addOwner("team", "Nobody At All"), problem: "there is no person or team called"},
		"no owner":                    {call: addOwner("user", ""), problem: "owner_id is required"},
		"an operation spelt its way":  {call: apiCall{Operation: "post_assets_owners", Query: map[string]any{"asset_id": "t1"}, Body: body(map[string]string{"owner_id": "me"})}, owner: "Ana Ruiz", id: ana, kind: "user"},
		"a removal, from its query":   {call: apiCall{Operation: opRemoveOwner, Query: map[string]any{"asset_id": "t1", "owner_type": "user", "owner_id": "marek"}}, owner: "Marek Nowak", id: marek, kind: "user"},
		"another operation's own ids": {call: apiCall{Operation: "postAssetsTagsID", PathParams: map[string]string{"id": "t1"}, Body: body(map[string]string{"tag": "me"})}},
	} {
		t.Run(name, func(t *testing.T) {
			c := tc.call
			owner, problem := nameOwner(t.Context(), tr, &c)
			if owner != tc.owner || (tc.problem == "") != (problem == nil) || !strings.Contains(problem.under("ab12"), tc.problem) {
				t.Fatalf("owner = %q, problem = %q", owner, problem.under("ab12"))
			}
			if tc.id == "" {
				return
			}
			kind, id, _, _ := ownerOf(&c)
			if id != tc.id || kind != tc.kind {
				t.Errorf("the call names %s %s, want %s %s", kind, id, tc.kind, tc.id)
			}
		})
	}
}

func TestOwnerCards(t *testing.T) {
	tr := &transport{api: ownersAPI(), token: "t"}
	for name, tc := range map[string]struct {
		call apiCall
		want Display
		undo string
	}{
		"added": {addOwner("user", "me"), Display{Title: "Add Ana Ruiz as an owner of tickets", DoneTitle: "Added Ana Ruiz as an owner of tickets", Verb: "Add owner",
			Changes: []FieldChange{{Field: "Owners", Before: "Marek Nowak", After: "Marek Nowak, Ana Ruiz"}}}, opRemoveOwner},
		"one it has already": {addOwner("user", "marek"), Display{Title: "Add Marek Nowak as an owner of tickets", DoneTitle: "Added Marek Nowak as an owner of tickets", Verb: "Add owner",
			Changes: []FieldChange{{Field: "Owners", Before: "Marek Nowak", After: "Marek Nowak"}}}, ""},
		"removed": {apiCall{Operation: opRemoveOwner, Query: map[string]any{"asset_id": "t1", "owner_type": "user", "owner_id": "marek"}},
			Display{Title: "Remove Marek Nowak as an owner of tickets", DoneTitle: "Removed Marek Nowak as an owner of tickets", Verb: "Remove owner",
				Changes: []FieldChange{{Field: "Owners", Before: "Marek Nowak", After: "None"}}}, opAddOwner},
	} {
		t.Run(name, func(t *testing.T) {
			c := tc.call
			owner, problem := nameOwner(t.Context(), tr, &c)
			p, err := prepare(c)
			if err != nil || problem != nil {
				t.Fatal(err, problem)
			}
			p.owner = owner
			got, undo := describeChange(t.Context(), tr, p, c.PathParams)
			if !reflect.DeepEqual(*got, tc.want) {
				t.Errorf("display = %+v\nwant %+v", *got, tc.want)
			}
			if (undo == nil) != (tc.undo == "") {
				t.Fatalf("undo = %+v", undo)
			}
			if undo == nil {
				return
			}
			back, err := prepare(*undo)
			if err != nil || back.op.Name != tc.undo {
				t.Fatalf("undo = %+v, %v", undo, err)
			}
			// It goes through the stored change, whose query is all that names the asset
			change, params, err := restore(&Action{Operation: p.op.Name, Method: p.method, Path: p.target, Body: p.body})
			if err != nil {
				t.Fatal(err)
			}
			if stands, known := changeStands(t.Context(), tr, change, params); stands || !known {
				t.Errorf("before it is made, stands, known = %v, %v", stands, known)
			}
		})
	}
}

// Asked for something it changes with another operation, one says which, so the model does not write it into a field that takes any text.
func TestAFieldChangedElsewhereNamesItsOperation(t *testing.T) {
	id := map[string]string{"id": "t1"}
	for name, tc := range map[string]struct {
		call apiCall
		want string
	}{
		"owners of an asset":  {apiCall{Operation: "putAssetsID", PathParams: id, Body: body(map[string]any{"owners": []string{"ana"}})}, "owners is changed with postAssetsOwners or deleteAssetsOwners"},
		"one owner":           {apiCall{Operation: "putAssetsID", PathParams: id, Body: body(map[string]any{"owner": "ana"})}, "owner is changed with postAssetsOwners"},
		"terms of an asset":   {apiCall{Operation: "putAssetsID", PathParams: id, Body: body(map[string]any{"glossary": "Refund", "terms": []string{"Refund"}})}, "terms is changed with postAssetsTermsID"},
		"assets of a product": {apiCall{Operation: "putProductsID", PathParams: id, Body: body(map[string]any{"assets": []string{"t1"}})}, "assets is changed with postProductsAssetsID"},
		"an id in the path":   {apiCall{Operation: opAddOwner, PathParams: id, Body: body(map[string]any{"owner_type": "user", "owner_id": ana})}, `has no path parameter "id"; it takes asset_id in query`},
		"an MRN for an id":    {apiCall{Operation: opAddOwner, Query: map[string]any{"asset_id": "mrn://asset/postgres/table/tickets"}, Body: body(map[string]any{"owner_type": "user", "owner_id": ana})}, "is an id, not an MRN"},
	} {
		_, err := prepare(tc.call)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestAskingToOwnATableIsACardThatCanBeUndone(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolCallAPI, map[string]any{"operation": opAddOwner, "query": map[string]string{"asset_id": "t1"}, "body": map[string]string{"owner_type": "user", "owner_id": "me"}})),
		answer("Done."),
	)
	owners := func(list string) {
		h.api.get = map[string]string{
			"/api/v1/users/me":       `{"id":"` + h.alice.UserID + `","name":"Alice","username":"alice"}`,
			"/api/v1/assets/t1":      `{"id":"t1","name":"tickets"}`,
			"/api/v1/assets/owners/": `{"owners":[` + list + `]}`,
		}
	}
	owners("")
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Put my name down as owner of tickets", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	if a.Display.Title != "Add Alice as an owner of tickets" || len(h.api.writes()) != 0 {
		t.Fatalf("card = %+v, writes = %+v", a.Display, h.api.writes())
	}
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}
	owners(`{"type":"user","id":"` + h.alice.UserID + `","name":"Alice"}`)
	alice := h.alice
	alice.SignedInRecently = true
	if _, err := h.svc.Undo(t.Context(), alice, a.ID); err != nil {
		t.Fatal(err)
	}
	w := h.api.writes()
	if len(w) != 2 || w[0].method != "POST" || w[1].method != "DELETE" || !strings.Contains(w[1].query, "owner_id="+h.alice.UserID) {
		t.Fatalf("writes = %+v", w)
	}
	var sent map[string]string
	if err := json.Unmarshal([]byte(w[0].body), &sent); err != nil || sent["owner_id"] != h.alice.UserID {
		t.Errorf("sent %q", w[0].body)
	}
}

func TestAnAnswerOfTheAPIDoesNotOfferAnOwnerWhoseAccountIsClosed(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE users SET active = false WHERE id = $1`, h.bob.UserID); err != nil {
		t.Fatal(err)
	}
	bob, alice := `{"id":"`+h.bob.UserID+`","name":"Bob","type":"user"}`, `{"id":"`+h.alice.UserID+`","name":"Alice","type":"user"}`
	for body, want := range map[string]string{
		`{"children":[{"name":"MRR","owners":[` + bob + `]}]}`:                               `{"children":[{"name":"MRR","owners":[]}]}`,
		`{"owners":[` + bob + `,` + alice + `],"n":10000000000000001}`:                       `{"n":10000000000000001,"owners":[` + alice + `]}`,
		`{"owners":[` + alice + `], "z":1, "a":2}`:                                           `{"owners":[` + alice + `], "z":1, "a":2}`,
		`{"owners":[` + bob + `],"metadata":{"n":10000000000000001,"owners":[` + bob + `]}}`: `{"metadata":{"n":10000000000000001,"owners":[` + bob + `]},"owners":[]}`,
		`{"owners":[]}`:                       `{"owners":[]}`,
		`{"owners":["` + h.bob.UserID + `"]}`: `{"owners":["` + h.bob.UserID + `"]}`,
		`{"facets":{"owners":[{"value":"` + h.bob.UserID + `","label":"Bob","kind":"user","count":9}]}}`:    `{"facets":{"owners":[]}}`,
		`{"members":[{"id":"baa0a510-f6b9-40c5-aa1d-027525a43a25","user_id":"` + h.bob.UserID + `"}]}`:      `{"members":[]}`,
		`{"owners":[` + bob + `],"metadata":{"owners":["bob"]},"sources":[{"properties":{"owner":"bob"}}]}`: `{"metadata":{"owners":["bob"]},"owners":[],"sources":[{"properties":{"owner":"bob"}}]}`,
	} {
		if got := string(h.svc.ownersToAsk(t.Context(), &apiResult{Status: 200, Body: []byte(body)}).Body); got != want {
			t.Errorf("%s\nis told as %s\nwant       %s", body, got, want)
		}
	}
}

// An answer whose owners can't be checked is told without them.
func TestNoOwnerIsToldUncheckedWhenAccountsCannotBeRead(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	bob := h.bob.UserID
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for body, want := range map[string]string{
		`{"name":"a","owners":[{"id":"` + bob + `","name":"Bob"}]}`:                      `{"name":"a"}`,
		`{"facets":{"owners":[{"value":"` + bob + `","label":"Bob"}]},"n":1}`:            `{"facets":{},"n":1}`,
		`{"members":[{"user_id":"` + bob + `","name":"Bob"}]}`:                           `{}`,
		`{"owners":[{"id":"` + bob + `"}],"metadata":{"owners":[{"id":"` + bob + `"}]}}`: `{"metadata":{"owners":[{"id":"` + bob + `"}]}}`,
		`{"members":[{"user_id":"` + bob + `"}],"metadata":{"owners":["bob"]}}`:          `{"metadata":{"owners":["bob"]}}`,
	} {
		if got := string(h.svc.ownersToAsk(ctx, &apiResult{Status: 200, Body: []byte(body)}).Body); got != want {
			t.Errorf("%s\nis told as %s\nwant       %s", body, got, want)
		}
	}
}
