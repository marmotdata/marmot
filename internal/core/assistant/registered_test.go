package assistant

import (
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
