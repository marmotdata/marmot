package assistant

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/llm"
)

// entryAPI knows two tables called orders and one decision.
func entryAPI() map[string]string {
	return map[string]string{
		"/api/v1/assets/t1":     `{"id":"t1","name":"orders","type":"Table","providers":["PostgreSQL"]}`,
		"/api/v1/assets/t2":     `{"id":"t2","name":"orders","type":"Table","providers":["BigQuery"]}`,
		"/api/v1/assets/d1":     `{"id":"d1","name":"Read refunds from refunds","type":"Decision","providers":["Marmot"]}`,
		"/api/v1/assets/nobody": `{}`,
		"/api/v1/mrn/resolve?mrn=mrn%3A%2F%2Fasset%2Ftable%2Fpostgresql%2Forders":                   `{"kind":"asset","id":"t1"}`,
		"/api/v1/mrn/resolve?mrn=mrn%3A%2F%2Fasset%2Fdecision%2Fmarmot%2Fread-refunds-from-refunds": `{"kind":"asset","id":"d1"}`,
	}
}

func asksForEntry(body any) *llm.Reply {
	return calls(call("c1", toolCallAPI, map[string]any{"operation": opCreateEntry, "body": body}))
}

func askedToWrite(t *testing.T, h *harness) *events {
	t.Helper()
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "write down what we decided here", nil, e); err != nil {
		t.Fatal(err)
	}
	return e
}

func lines(d *Display) map[string]string {
	out := map[string]string{}
	for _, c := range d.Changes {
		out[c.Field] = c.After
	}
	return out
}

// The card holds the whole of a long entry and names what it is linked to, and nothing is made until it is approved.
func TestAnEntryIsShownWholeAndMadeOnceApproved(t *testing.T) {
	text := "Refunds are read from refunds_v2.\n\n" + strings.Repeat("Sam and Bob went through every report that reads the old table. ", 200) + "\nThe end\u200b."
	h := newHarness(t, PlanLimits{}, asksForEntry(map[string]any{
		"kind": "decision", "title": "Read refunds from refunds_v2", "summary": strings.Repeat("Where refunds are. ", 10), "content": text,
		"fields": map[string]any{"deciders": []string{"Sam", "Bob"}}, "links": []any{map[string]string{"target_id": "mrn://asset/table/postgresql/orders"}, map[string]string{"target_id": "t2", "relation": "documents"}},
		"supersedes": "d1", "review_by": "2027-01-31", "effective_from": "",
	}), answer("I wrote it down."))
	h.api.get = entryAPI()
	a := pendingAction(t, askedToWrite(t, h))
	if got := h.api.writes(); len(got) != 0 {
		t.Fatalf("made before it was approved: %+v", got)
	}
	if !a.Display.Whole || a.Undo != nil || a.Destructive {
		t.Errorf("display = %+v, undo = %v", a.Display, a.Undo)
	}
	want := map[string]string{
		"Title": "Read refunds from refunds_v2", "Kind": "Decision", "Status": "Proposed, not in force yet", "Summary": strings.TrimSpace(strings.Repeat("Where refunds are. ", 10)),
		"Decided by": "Sam\nBob", "Asset link: applies to": "orders (Table, PostgreSQL)", "Asset link: documents": "orders (Table, BigQuery)",
		"Replaces": "Read refunds from refunds, which stays as it is for now", "Review by": "2027-01-31", "Owner": "The person who approves it", "Text": text,
	}
	if got := lines(a.Display); !reflect.DeepEqual(got, want) {
		t.Errorf("card = %q\nwant   %q", got, want)
	}
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}
	w := h.api.writes()
	if len(w) != 1 || w[0].method != "POST" || w[0].path != "/api/v1/knowledge/entries" || w[0].auth != "Bearer alice-token" {
		t.Fatalf("writes = %+v", w)
	}
	var sent notes.CreateInput
	if err := json.Unmarshal([]byte(w[0].body), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Content != text || sent.Status != "proposed" || !slices.Equal(sent.Links, []knowledge.LinkInput{{Relation: "applies_to", TargetID: "t1"}, {Relation: "documents", TargetID: "t2"}}) {
		t.Errorf("sent = %+v", sent)
	}
}

func TestADeclinedEntryIsNotMade(t *testing.T) {
	h := newHarness(t, PlanLimits{}, asksForEntry(map[string]any{"kind": "fact", "title": "Refunds", "content": "x"}), answer("Left it."))
	h.api.get = entryAPI()
	a := pendingAction(t, askedToWrite(t, h))
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, false, &events{}); err != nil {
		t.Fatal(err)
	}
	if w := h.api.writes(); len(w) != 0 {
		t.Fatalf("writes = %+v", w)
	}
}

// What Marmot would refuse goes back to the model, so nobody is asked to approve what cannot be made or what the card could not say.
func TestTheModelHearsWhatIsWrongWithAnEntry(t *testing.T) {
	good := func(more map[string]any) map[string]any {
		b := map[string]any{"kind": "decision", "title": "Refunds", "content": "x"}
		for k, v := range more {
			b[k] = v
		}
		return b
	}
	h := newHarness(t, PlanLimits{})
	h.api.get = entryAPI()
	for name, c := range map[string]struct {
		body map[string]any
		says string
	}{
		"a title taken":       {good(map[string]any{"title": "Read refunds from refunds"}), `already exists, with the id "d1"`},
		"an asset made up":    {good(map[string]any{"links": []any{map[string]string{"target_id": "nobody"}}}), `no asset "nobody"`},
		"a field made up":     {good(map[string]any{"fields": map[string]string{"decided": "today"}}), "getKnowledgeKinds"},
		"a nested one":        {good(map[string]any{"links": []any{map[string]string{"target_id": "t1", "note": "hidden"}}}), "unknown field"},
		"a missing date":      {good(map[string]any{"status": "accepted"}), "Decided on"},
		"a bad date":          {good(map[string]any{"review_by": "next year"}), "YYYY-MM-DD"},
		"an owner":            {good(map[string]any{"owners": []any{map[string]string{"type": "user", "id": "bob"}}}), "leave owners out"},
		"replacing no entry":  {good(map[string]any{"supersedes": "t1"}), "no decision"},
		"a password":          {good(map[string]any{"content": "Log in.\npostgres://app:hunter2-Xk9pQ7vL@db/orders"}), "password or key"},
		"more links than fit": {good(map[string]any{"links": slices.Repeat([]any{map[string]string{"target_id": "t1"}}, maxEntryLinks+1)}), "at most 20"},
	} {
		t.Run(name, func(t *testing.T) {
			told := ""
			h.model.Replies = append(h.model.Replies, asksForEntry(c.body), func(turn llm.Turn) *llm.Reply {
				told = turn.Results[0].Content
				return answer("I could not.")
			})
			e := askedToWrite(t, h)
			if e.last("action") != nil || len(h.api.writes()) != 0 {
				t.Fatalf("the person was asked: %v", e.last("action"))
			}
			if !strings.Contains(told, c.says) || !strings.Contains(told, "nothing changed") {
				t.Errorf("the model heard %q, want %q", told, c.says)
			}
		})
	}
}

// Every field an entry can be given has a line on its card, so one added later cannot be written unseen.
func TestTheCardSaysEveryFieldOfAnEntry(t *testing.T) {
	date := "2027-01-31"
	old := "d1"
	all := notes.CreateInput{
		Kind: "decision", Title: "T", Summary: "S", Content: "C", Status: "accepted", Fields: map[string]any{"decided_at": "2026-12-23"}, EffectiveFrom: &date, ReviewBy: &date, Supersedes: &old,
		Links: []knowledge.LinkInput{{Relation: "applies_to", TargetID: "t1"}}, Rules: []knowledge.RuleInput{{Relation: "applies_to", SelectorType: "tag", SelectorValue: "pii"}}, Owners: &[]notes.Owner{},
	}
	card := func(in notes.CreateInput) string {
		return fmt.Sprint(newDescriber(t.Context(), nil, &preparedCall{body: mustJSON(in)}, nil).newEntry())
	}
	full := reflect.ValueOf(&all).Elem()
	for i := range full.NumField() {
		name := full.Type().Field(i).Name
		if name == "Via" || name == "Kind" || name == "Owners" {
			// Via is never read from a request, a kind decides the rest of the card and owners are refused before it
			continue
		}
		less := all
		reflect.ValueOf(&less).Elem().Field(i).SetZero()
		if card(all) == card(less) {
			t.Errorf("the card says nothing of %s", name)
		}
	}
	for _, k := range knowledge.Kinds() {
		for _, f := range k.Fields {
			var v any = "seen"
			switch f.Type {
			case knowledge.FieldList:
				v = []any{"seen"}
			case knowledge.FieldTable:
				row := map[string]any{}
				for _, c := range f.Columns {
					row[c.Key] = "seen " + c.Key
				}
				v = []any{row}
			}
			got := card(notes.CreateInput{Kind: k.ID, Title: "T", Fields: map[string]any{f.Key: v}})
			if !strings.Contains(got, "seen") {
				t.Errorf("the card says nothing of a %s's %s", k.ID, f.Key)
			}
			for _, c := range f.Columns {
				if !strings.Contains(got, "seen "+c.Key) {
					t.Errorf("the card says nothing of a %s's %s %s", k.ID, f.Key, c.Key)
				}
			}
		}
	}
}
