package githubapp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
)

// documented is a GitHub that answers as docs.github.com says, over HTTP.
type documented struct {
	mux     *http.ServeMux
	mu      sync.Mutex
	tokens  map[string]bool
	revoked chan string
}

func newDocumented(t *testing.T, token string) (*documented, *Service, string) {
	t.Helper()
	d := &documented{mux: http.NewServeMux(), tokens: map[string]bool{}, revoked: make(chan string, 10)}
	client, _ := newTestGitHub(t, d.mux)
	say := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	repo := map[string]any{"id": 10, "name": "a", "full_name": "acme/a", "private": true, "owner": map[string]any{"login": "acme"}}
	d.mux.HandleFunc("POST /app/installations/77/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		var ask struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		if json.NewDecoder(r.Body).Decode(&ask) != nil || len(ask.RepositoryIDs) == 0 {
			say(w, http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"})
			return
		}
		made := token
		if len(ask.Permissions) == 1 {
			made = "ghs_lookup"
		}
		d.mu.Lock()
		d.tokens["Bearer "+made] = true
		d.mu.Unlock()
		say(w, http.StatusCreated, map[string]any{"token": made, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": ask.Permissions, "repository_selection": "selected", "repositories": []any{repo}})
	})
	d.mux.HandleFunc("GET /app/installations/77", func(w http.ResponseWriter, _ *http.Request) {
		say(w, http.StatusOK, map[string]any{"id": 77, "account": map[string]any{"login": "acme", "type": "Organization"}, "permissions": appPermissions})
	})
	with := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			d.mu.Lock()
			good := d.tokens[r.Header.Get("Authorization")]
			d.mu.Unlock()
			if !good {
				say(w, http.StatusUnauthorized, map[string]any{"message": "Bad credentials"})
				return
			}
			handler(w, r)
		}
	}
	d.mux.HandleFunc("GET /repos/acme/a", with(func(w http.ResponseWriter, _ *http.Request) { say(w, http.StatusOK, repo) }))
	d.mux.HandleFunc("GET /repos/acme/was", with(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://"+r.Host+"/repositories/10")
		say(w, http.StatusMovedPermanently, map[string]any{"message": "Moved Permanently"})
	}))
	d.mux.HandleFunc("GET /repositories/10", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("a redirect was followed")
		say(w, http.StatusOK, repo)
	})
	d.mux.HandleFunc("GET /installation/repositories", with(func(w http.ResponseWriter, _ *http.Request) {
		say(w, http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{repo}})
	}))
	d.mux.HandleFunc("GET /repos/acme/a/collaborators/alice-gh/permission", with(func(w http.ResponseWriter, _ *http.Request) {
		say(w, http.StatusOK, map[string]any{"permission": "read", "role_name": "triage", "user": map[string]any{"login": "alice-gh", "id": 501}})
	}))
	d.mux.HandleFunc("DELETE /installation/token", with(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		delete(d.tokens, r.Header.Get("Authorization"))
		d.mu.Unlock()
		d.revoked <- strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.WriteHeader(http.StatusNoContent)
	}))
	s := newTestService(t, &fakeGitHub{})
	s.newClient = func(*record, *secrets) (gitHub, error) {
		return client, nil
	}
	setUpApp(t, s, 4242)
	return d, s, signed(t, s, Grant{PersonID: 501, Person: "alice-gh"})
}

func TestAToolCallAgainstGitHubAsItIsDocumented(t *testing.T) {
	for form, token := range map[string]string{
		"the short form": "ghs_" + strings.Repeat("aB3", 12),
		"the long form":  "ghs_4242_eyJ" + strings.Repeat("hbGciOiJSUzI1NiJ9", 15) + ".eyJ" + strings.Repeat("pc3MiOiI0MjQyIn0", 10) + "." + strings.Repeat("c2lnbmF0dXJl", 6),
	} {
		t.Run(form, func(t *testing.T) {
			d, s, grant := newDocumented(t, token)
			tok, err := s.ToolToken(context.Background(), grant, toolCall("read_file", "a"))
			require.NoError(t, err)
			assert.Equal(t, token, tok.Value)
			tok.Revoke()
			select {
			case ended := <-d.revoked:
				assert.Equal(t, token, ended, "it signs its own end")
			case <-time.After(5 * time.Second):
				t.Fatal("the token was not ended")
			}
			_, err = s.ToolToken(context.Background(), grant, toolCall("read_file", "was"))
			_ = refusedFor(t, err, githubconnect.ReasonNotConnected)
			list, err := s.ToolRepositories(context.Background(), grant)
			require.NoError(t, err)
			assert.Equal(t, []githubconnect.ToolRepository{{ID: 10, Name: "acme/a", Private: true}}, list)
		})
	}
}

// GitHub refuses with 403 both when it is asked too much and when the App is suspended.
func TestARateLimitIsNotALostConnection(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		header  [2]string
		message string
		limited bool
	}{
		"the hourly limit":             {403, [2]string{"X-RateLimit-Remaining", "0"}, "API rate limit exceeded for installation ID 77.", true},
		"a secondary limit":            {403, [2]string{"Retry-After", "60"}, "You have exceeded a secondary rate limit.", true},
		"a secondary limit, no header": {403, [2]string{"X-RateLimit-Remaining", "4200"}, "You have exceeded a secondary rate limit.", true},
		"429":                          {429, [2]string{}, "", true},
		"suspended":                    {403, [2]string{"X-RateLimit-Remaining", "4200"}, "This installation has been suspended", false},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := newTestGitHub(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.header[0] != "" {
					w.Header().Set(tc.header[0], tc.header[1])
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": tc.message})
			}))
			s := newTestService(t, &fakeGitHub{})
			s.newClient = func(*record, *secrets) (gitHub, error) { return client, nil }
			setUpApp(t, s, 4242)
			grant := signed(t, s, Grant{PersonID: 501, Person: "alice-gh"})
			_, discovery := s.Token(context.Background(), grant, false)
			_, tool := s.ToolToken(context.Background(), grant, toolCall("read_file", "a"))
			for _, err := range []error{discovery, tool} {
				want := githubconnect.ReasonConnectAgain
				if tc.limited {
					want = githubconnect.ReasonLimited
				}
				refused := refusedFor(t, err, want)
				assert.Equal(t, !tc.limited, strings.Contains(refused.Message, "connect to GitHub again"), refused.Message)
			}
		})
	}
}
