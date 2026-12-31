package dataplex

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A listing that leaves out unreachable locations fails the run, whichever page names them and even when that page is empty.
func TestDiscover_FailsOnUnreachableLocations(t *testing.T) {
	for name, listing := range map[string]struct{ path, items string }{
		"entry groups": {"/v1/" + loc + "/entryGroups", `"entryGroups":[]`},
		"glossaries":   {"/v1/" + loc + "/glossaries", `"glossaries":[{"name":"` + glossaryID + `"}]`},
		"categories":   {"/v1/" + glossaryID + "/categories", `"categories":[{"name":"` + glossaryID + `/categories/sales"}]`},
		"terms":        {"/v1/" + glossaryID + "/terms", `"terms":[{"name":"` + glossaryID + `/terms/order"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				body := "{}"
				switch token := r.URL.Query().Get("pageToken"); {
				case r.URL.Path == listing.path && token == "":
					body = `{` + listing.items + `,"unreachableLocations":["us-east1"],"nextPageToken":"2"}`
				case r.URL.Path == listing.path && token == "2":
					body = `{"unreachableLocations":["europe-west1","us-east1"],"nextPageToken":"3"}`
				case r.URL.Path == listing.path:
					body = `{` + listing.items + `}`
				case strings.HasSuffix(r.URL.Path, "/glossaries"):
					body = `{"glossaries":[{"name":"` + glossaryID + `"}]}`
				}
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()

			raw := baseConfig()
			raw["endpoint"] = srv.URL
			raw["disable_auth"] = true
			_, err := (&Source{}).Discover(context.Background(), raw)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "could not reach these locations: europe-west1, us-east1")
		})
	}
}

// Every page of a listing is read when all locations answer.
func TestListEntryGroups_ReadsEveryPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		assert.Equal(t, "1000", r.URL.Query().Get("pageSize"))
		body := `{"entryGroups":[{"name":"a"}],"nextPageToken":"2"}`
		if r.URL.Query().Get("pageToken") == "2" {
			body = `{"entryGroups":[{"name":"b"}]}`
		}
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	g, err := newGoogleAPI(context.Background(), &Config{Endpoint: srv.URL, DisableAuth: true})
	require.NoError(t, err)
	defer g.close()

	groups, err := g.listEntryGroups(context.Background(), loc)
	require.NoError(t, err)
	require.Len(t, groups, 2)
	assert.Equal(t, "a", groups[0].GetName())
	assert.Equal(t, "b", groups[1].GetName())
}

// Glossary and lineage calls retry when Google is busy.
func TestGoogleAPI_RetriesWhenBusy(t *testing.T) {
	calls := map[string]func(context.Context, *googleAPI) error{
		"listGlossaries": func(ctx context.Context, g *googleAPI) error { _, err := g.listGlossaries(ctx, loc); return err },
		"listCategories": func(ctx context.Context, g *googleAPI) error { _, err := g.listCategories(ctx, glossaryID); return err },
		"listTerms":      func(ctx context.Context, g *googleAPI) error { _, err := g.listTerms(ctx, glossaryID); return err },
		"searchLinks":    func(ctx context.Context, g *googleAPI) error { _, err := g.searchLinks(ctx, loc, "gcs:b"); return err },
		"linkProcesses": func(ctx context.Context, g *googleAPI) error {
			_, err := g.linkProcesses(ctx, loc, []string{loc + "/links/l1"})
			return err
		},
		"getProcess": func(ctx context.Context, g *googleAPI) error {
			_, err := g.getProcess(ctx, loc+"/processes/p")
			return err
		},
	}
	for name, call := range calls {
		for _, code := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
			t.Run(name+" "+http.StatusText(code), func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if requests.Add(1) == 1 {
						w.WriteHeader(code)
					}
					_, _ = io.WriteString(w, "{}")
				}))
				defer srv.Close()
				g, err := newGoogleAPI(context.Background(), &Config{Endpoint: srv.URL, DisableAuth: true})
				require.NoError(t, err)
				defer g.close()

				require.NoError(t, call(context.Background(), g))
				assert.EqualValues(t, 2, requests.Load())
			})
		}
	}
}
