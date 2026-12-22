package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// early is what the page index held when a page was registered before any of the package's init functions ran, as it is from an init function of a file sorted before pages.go.
var early = func() (got struct {
	patterns, routes int
	page             string
}) {
	patterns, routes := pagePatterns, pageRoutes
	RegisterPages("/extras/things")
	got.patterns, got.routes = len(pagePatterns), len(pageRoutes)
	got.page = samePageName("/settings/api-keys")
	pagePatterns, pageRoutes = patterns, routes
	delete(routeWords, "extras")
	delete(routeWords, "things")
	return got
}()

func TestAPageRegisteredBeforeAnyInitKeepsTheIndexInStep(t *testing.T) {
	if early.patterns != early.routes {
		t.Errorf("%d patterns but %d routes", early.patterns, early.routes)
	}
	if early.page != "/account/api-keys" {
		t.Errorf("/settings/api-keys means %q, want /account/api-keys", early.page)
	}
}

// A build whose attention list also links to orders adds the kind, how to read one and the page it is on.
func TestAnAddedKindOfThingBecomesARow(t *testing.T) {
	itemResolvers["order"] = func(ctx context.Context, tr *transport, id string) (Item, bool) {
		var r namedRecord
		if !getJSON(ctx, tr, "/api/v1/orders/"+id, &r) {
			return Item{}, false
		}
		return Item{Name: r.Name, Href: "/knowledge/" + r.ID}, true
	}
	attentionPages["orders"] = "order"
	t.Cleanup(func() {
		delete(itemResolvers, "order")
		delete(attentionPages, "orders")
	})
	var asked []string
	tr := &transport{token: "t", api: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.EscapedPath())
		if r.URL.Path != "/api/v1/orders/o 1" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(namedRecord{ID: "o1", Name: "Order one"})
	})}
	refs := attentionRefs("2 things need you:\n- [Order one](https://marmot.example/orders/o%201): order, proposed\n- [Hidden](https://marmot.example/orders/o2): order, proposed")
	shown, dropped := showItems(t.Context(), tr, append(refs, itemRef{Kind: "parcel", ID: "o1"}))
	if len(shown) != 1 || dropped != 2 {
		t.Fatalf("shown %+v, dropped %d", shown, dropped)
	}
	if got := shown[0]; got.Kind != "order" || got.Name != "Order one" || got.State != "proposed" || got.Href != "/knowledge/o1" {
		t.Errorf("row = %+v", got)
	}
	if len(asked) != 2 || asked[0] != "/api/v1/orders/o%201" {
		t.Errorf("asked for %v", asked)
	}
}

// A build's own operation has a card in its own words, and its undo is offered and then made only while its own rule says the change still stands.
func TestAnAddedChangeHasItsOwnCardAndUndo(t *testing.T) {
	change := &preparedCall{op: &Operation{Name: "startJob", Effect: EffectChange, Summary: "Start a job"}}
	params := map[string]string{"id": " j1 "}
	tr := &transport{token: "t", api: readsAPI{"/api/v1/jobs/j1": `{"name":"Nightly","running":true}`}}
	if d, undo := describeChange(t.Context(), tr, change, params); d.Title != "Start a job" || undo != nil {
		t.Errorf("with no card of its own: %+v, undo %+v", d, undo)
	}
	if stands, known := changeStands(t.Context(), tr, change, params); stands || known {
		t.Error("a change with no rule was taken to stand")
	}

	type job struct {
		Name    string `json:"name"`
		Running bool   `json:"running"`
	}
	describers["startJob"] = func(d *describer) (*Display, *apiCall) {
		var j job
		if !d.get("/api/v1/jobs/"+d.params["id"], &j) {
			return nil, &apiCall{Operation: "stopJob"}
		}
		return &Display{Title: "Start " + j.Name, Verb: "Start"}, &apiCall{Operation: "stopJob", PathParams: d.params}
	}
	standing["startJob"] = func(d *describer) (bool, bool) {
		var j job
		known := d.get("/api/v1/jobs/"+d.params["id"], &j)
		return j.Running, known
	}
	t.Cleanup(func() {
		delete(describers, "startJob")
		delete(standing, "startJob")
	})
	if d, undo := describeChange(t.Context(), tr, change, params); d.Title != "Start Nightly" || undo == nil || undo.Operation != "stopJob" || undo.PathParams["id"] != "j1" {
		t.Errorf("card %+v, undo %+v", d, undo)
	}
	for name, c := range map[string]struct {
		api           readsAPI
		stands, known bool
	}{
		"still running":  {readsAPI{"/api/v1/jobs/j1": `{"running":true}`}, true, true},
		"stopped since":  {readsAPI{"/api/v1/jobs/j1": `{"running":false}`}, false, true},
		"no longer read": {readsAPI{}, false, false},
	} {
		if stands, known := changeStands(t.Context(), &transport{token: "t", api: c.api}, change, params); stands != c.stands || known != c.known {
			t.Errorf("%s: stands %v, known %v", name, stands, known)
		}
	}
	// A card that could not be built falls back to the summary, and an undo beside it is not offered
	if d, undo := describeChange(t.Context(), &transport{token: "t", api: readsAPI{}}, change, params); d.Title != "Start a job" || undo != nil {
		t.Errorf("unreadable: %+v, undo %+v", d, undo)
	}
}

func TestAddedGuidanceIsInTheInstructionsBeforeTheLastReminder(t *testing.T) {
	before := systemPrompt(nil, nil, "https://marmot.example", DocsSelfHosted)
	guidance = []string{"## Jobs\nA job runs once a night.", "## Orders\nAn order is read only."}
	t.Cleanup(func() { guidance = nil })
	got := systemPrompt(nil, nil, "https://marmot.example", DocsSelfHosted)
	added := "\n## Jobs\nA job runs once a night.\n\n## Orders\nAn order is read only.\n"
	at := strings.Index(got, added)
	if at < 0 || !strings.HasPrefix(got[at+len(added):], "\n## Before you finish") {
		t.Fatalf("the sections are missing or not before the last reminder: %d", at)
	}
	if strings.Replace(got, added, "", 1) != before {
		t.Error("the rest of the instructions changed")
	}
}
