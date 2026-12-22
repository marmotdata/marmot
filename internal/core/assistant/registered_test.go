package assistant

import (
	"context"
	"encoding/json"
	"net/http"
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
