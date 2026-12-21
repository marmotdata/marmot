package plugins

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A community plugin's ID holds a slash, which a client sends escaped as %2F. Every route that takes a plugin ID in its path must hand the handler the whole ID, and a raw slash must not reach a handler as an ID, mounted on the standard mux the way the server mounts it.
func TestPluginIDRoutesTakeAnEscapedSlash(t *testing.T) {
	mux := http.NewServeMux()
	var got string
	matched := 0
	for _, route := range NewHandler(nil, nil, nil).Routes() {
		mux.HandleFunc(route.Method+" "+route.Path, func(w http.ResponseWriter, r *http.Request) {
			got = r.PathValue("id")
			matched++
		})
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/api/v1/plugins/versions/alice%2Ffoo"},
		{http.MethodDelete, "/api/v1/plugins/versions/alice%2Ffoo"},
		{http.MethodPut, "/api/v1/plugins/versions/alice%2Ffoo/pin"},
		{http.MethodPost, "/api/v1/plugins/versions/alice%2Ffoo/rollback"},
		{http.MethodPost, "/api/v1/plugins/installs/alice%2Ffoo"},
		{http.MethodDelete, "/api/v1/plugins/installs/alice%2Ffoo"},
	} {
		got, matched = "", 0
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.path, nil))
		if matched != 1 || got != "alice/foo" {
			t.Errorf("%s %s: matched %d, id %q; want the handler to get alice/foo", tc.method, tc.path, matched, got)
		}
	}
	got, matched = "", 0
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, "/api/v1/plugins/versions/alice/foo", nil))
	if matched != 0 {
		t.Errorf("an unescaped slash reached a handler with id %q", got)
	}
}
