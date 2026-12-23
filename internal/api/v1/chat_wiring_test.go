package v1

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	core "github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

// A chat token is tried on every route the server has, over the network and from inside the process, for an admin who asks in a channel read by people who may do little.
func testChatTokens(t *testing.T, s *Server, db *pgxpool.Pool) {
	ctx := t.Context()
	users := user.NewService(user.NewPostgresRepository(db))
	tokens := auth.NewService(auth.NewPostgresRepository(db), users)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	person := func(name, role string) *user.User {
		t.Helper()
		u, err := users.Create(ctx, user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		u, err = users.Get(ctx, u.ID)
		require.NoError(t, err)
		return u
	}
	exec(`INSERT INTO roles (name, description) VALUES ('little', '')`)
	exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = 'little' AND p.resource_type = 'assets' AND p.action = 'view'`)
	ada, rita := person("ada", "admin"), person("rita", "little")
	team := uuid.NewString()
	exec(`INSERT INTO teams (id, name) VALUES ($1, 'Readers')`, team)
	for _, id := range []string{ada.ID, rita.ID} {
		exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, team, id)
	}

	direct, err := tokens.GenerateChatToken(ctx, ada, "", time.Minute*10)
	require.NoError(t, err)
	channel, err := tokens.GenerateChatToken(ctx, ada, team, time.Minute*10)
	require.NoError(t, err)
	session, err := tokens.GenerateToken(ctx, rita, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	inside := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(origin.WithAssistant(r.Context())))
	})
	outside := map[string]caller{"direct": signedIn(mux, direct), "channel": signedIn(mux, channel)}
	garbage := signedIn(mux, "not-a-token")
	asDirect, asChannel, asRita := signedIn(inside, direct), signedIn(inside, channel), signedIn(inside, session)

	for name, call := range map[string]caller{"direct": asDirect, "channel": asChannel, "reader": asRita} {
		assert.Equal(t, http.StatusOK, call(http.MethodGet, "/api/v1/assets/summary", "").Code, "%s cannot read the catalog at all", name)
	}
	assert.Equal(t, http.StatusOK, asDirect(http.MethodGet, "/api/v1/users/me", "").Code)

	open := []string{"assets", "docs", "glossary", "ingestion/runs", "knowledge", "lineage", "mcp", "metrics", "mrn", "owners", "products", "runs", "search", "teams"}
	// These answer 401 for reasons of their own, whatever token comes with the request.
	unasked := []string{"/api/v1/users/login", "/api/v1/hooks/tasks/{endpoint}", "/auth/exchange", "/oauth/authorize"}
	param := regexp.MustCompile(`\{[^}]*\}`)
	tried := 0
	for _, h := range s.handlers {
		for _, route := range h.Routes() {
			if route.Path == "/api/v1/users/sign-out" {
				continue // it ends whatever token it is sent, which is all it can do with this one
			}
			path := param.ReplaceAllString(route.Path, uuid.NewString())
			name := route.Method + " " + route.Path
			refused := garbage(route.Method, path, "{}")
			if refused.Code == http.StatusTooManyRequests {
				t.Errorf("%s: too many requests to tell", name)
				continue
			}
			for kind, call := range outside {
				got := call(route.Method, path, "{}")
				if got.Code != refused.Code {
					t.Errorf("%s: a %s token over the network got %d, one that is no token %d", name, kind, got.Code, refused.Code)
				}
			}
			if refused.Code != http.StatusUnauthorized || slices.Contains(unasked, route.Path) {
				continue // it asks for nobody, so a token changes nothing
			}
			tried++
			rest, _ := strings.CutPrefix(route.Path, "/api/v1/")
			mayOpen := slices.ContainsFunc(open, func(p string) bool { return rest == p || strings.HasPrefix(rest, p+"/") })
			// Where the least of the audience is refused, so is the admin who asks before them.
			if mayOpen && asRita(route.Method, path, "{}").Code != http.StatusForbidden {
				continue
			}
			if got := asChannel(route.Method, path, "{}").Code; got != http.StatusForbidden {
				t.Errorf("%s: a channel got %d", name, got)
			}
		}
	}
	assert.Greater(t, tried, 150, "most routes were not tried")

	// What the assistant can ask for and a channel cannot have is what answers with the person's own.
	_, ops, err := core.Operations()
	require.NoError(t, err)
	var closed []string
	for _, op := range ops {
		rest, _ := strings.CutPrefix(op.Path, "/api/v1/")
		if !slices.ContainsFunc(open, func(p string) bool { return strings.TrimSuffix(rest, "/") == p || strings.HasPrefix(rest, p+"/") }) {
			closed = append(closed, strings.SplitN(rest, "/", 2)[0])
		}
	}
	slices.Sort(closed)
	assert.Equal(t, []string{"notifications", "query", "task-proposals", "task-runs", "tasks", "users"}, slices.Compact(closed))

	id := uuid.NewString()
	for _, c := range [][2]string{
		// The assistant itself, decisions, and what makes a credential or a session
		{"GET", "/api/v1/assistant/status"},
		{"GET", "/api/v1/assistant/conversations"},
		{"POST", "/api/v1/assistant/messages"},
		{"POST", "/api/v1/assistant/actions/" + id + "/approve"},
		{"POST", "/api/v1/assistant/actions/" + id + "/undo"},
		{"POST", "/api/v1/actions/" + id + "/approve"},
		{"POST", "/api/v1/actions/" + id + "/reject"},
		{"POST", "/api/v1/actions/" + id + "/undo"},
		{"POST", "/api/v1/users/apikeys"},
		{"POST", "/api/v1/users/apikeys/" + id + "/rotate"},
		{"POST", "/api/v1/users"},
		{"PUT", "/api/v1/users/" + id},
		{"POST", "/api/v1/service-accounts/" + id + "/api-keys"},
		{"POST", "/api/v1/users/password/require-change/" + id},
	} {
		for kind, call := range map[string]caller{"direct": asDirect, "channel": asChannel} {
			if w := call(c[0], c[1], `{"name":"key","username":"eve","password":"a-long-password","version":"1","text":"hi"}`); w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with a %s token = %d %s", c[0], c[1], kind, w.Code, w.Body)
			}
		}
	}

	// What the token reaches follows the people it is for, not the time it was made.
	exec(`DELETE FROM team_members WHERE team_id = $1`, team)
	assert.Equal(t, http.StatusUnauthorized, asChannel(http.MethodGet, "/api/v1/assets/summary", "").Code, "a team with nobody in it reads nothing")
	exec(`UPDATE users SET active = false WHERE id = $1`, ada.ID)
	require.Eventually(t, func() bool {
		return asDirect(http.MethodGet, "/api/v1/assets/summary", "").Code == http.StatusUnauthorized
	}, 10*time.Second, 100*time.Millisecond)
}
