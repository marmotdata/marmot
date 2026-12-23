package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/consolepages"
	"github.com/marmotdata/marmot/internal/core/marmotdocs"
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
	usual := guidance
	t.Cleanup(func() { guidance = usual })
	guidance = append(slices.Clone(usual), "## Jobs\nA job runs once a night.", "## Orders\nAn order is read only.")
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

// A build whose console lists pipelines on another page: every link and instruction names that page, and none the usual one.
func TestPipelinesCanBeOnAnotherPage(t *testing.T) {
	docs, err := marmotdocs.Bundled()
	if err != nil {
		t.Fatal(err)
	}
	usual := systemPrompt(nil, docs, "", DocsSelfHosted)
	patterns, routes, page := pagePatterns, pageRoutes, consolepages.Pipelines
	t.Cleanup(func() {
		pagePatterns, pageRoutes, consolepages.Pipelines = patterns, routes, page
		delete(routeWords, "flows")
	})
	RegisterPages("/flows", "/flows/[id]")
	consolepages.Pipelines = "/flows"
	const id = "66f51745-c0f2-4579-a873-b53f4e8f975b"
	for in, want := range map[string]string{"/plugins": "/flows", "/pipelines/" + id + "?tab=runs": "/flows/" + id + "?tab=runs"} {
		if got, ok := cleanPath(in); !ok || got != want {
			t.Errorf("%s: got %q (%v), want %s", in, got, ok, want)
		}
	}
	tr := &transport{token: "t", api: readsAPI{
		"/api/v1/ingestion/schedules/s1": `{"id":"s1","name":"Nightly","plugin_id":"Snowflake"}`,
		"/api/v1/ingestion/runs/r1":      `{"schedule_id":"s1","pipeline_name":"Nightly","status":"failed"}`,
		"/api/v1/ingestion/runs/r2":      `{"pipeline_name":"By hand","status":"failed"}`,
		"/api/v1/runs/r3":                `{"pipeline_name":"Reported","status":"failed"}`,
		"/api/v1/runs/r4":                `{"pipeline_name":"Nightly","status":"failed"}`,
		"/api/v1/ingestion/schedules":    `{"schedules":[{"id":"s1","name":"Nightly","plugin_id":"Snowflake"}]}`,
	}}
	shown, _ := showItems(t.Context(), tr, []itemRef{{Kind: "pipeline", ID: "s1"}, {Kind: "run", ID: "r1"}, {Kind: "run", ID: "r2"}, {Kind: "run", ID: "r3"}, {Kind: "run", ID: "r4"}})
	var hrefs []string
	for _, it := range shown {
		hrefs = append(hrefs, it.Href)
	}
	if got, want := strings.Join(hrefs, " "), "/flows/s1 /flows/s1 /flows /flows /flows/s1"; got != want {
		t.Errorf("rows link to %s, want %s", got, want)
	}
	if got := attentionRefs("1 thing needs you:\n- [Nightly](https://marmot.example/flows/s1): pipeline, last run failed"); len(got) != 1 || got[0] != (itemRef{Kind: "pipeline", ID: "s1", Status: "failed"}) {
		t.Errorf("what needs attention reads as %+v", got)
	}
	if got := pluginOfPath(t.Context(), tr, "/flows/s1"); got != "snowflake" {
		t.Errorf("a button to the pipeline shows the logo of %q", got)
	}
	if got := systemPrompt(nil, docs, "", DocsSelfHosted); strings.Count(got, "/flows") != 3 || got != strings.ReplaceAll(usual, page, "/flows") {
		t.Errorf("the instructions name /flows %d times, or still name %s", strings.Count(got, "/flows"), page)
	}
}
