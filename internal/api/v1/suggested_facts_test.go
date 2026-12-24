package v1

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/pkg/config"
)

type noMetrics struct{ metrics.Recorder }

func (noMetrics) RecordDBQuery(context.Context, string, time.Duration, bool) {}

// factServer is a whole server where alice may edit the catalog, bob may only read it and app acts for alice.
type factServer struct {
	*slackServer
	suggested *notes.Service
	person    auth.Principal
	app       func(method, path, body string) *httptest.ResponseRecorder
}

func newFactServer(t *testing.T) *factServer {
	var cfg *config.Config
	s := newSlackServer(t, func(c *config.Config) { cfg = c })
	users := user.NewService(user.NewPostgresRepository(s.db))
	key, err := crypto.DecodeKey(cfg.Server.EncryptionKey)
	require.NoError(t, err)
	box, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	s.exec(`INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, schema) VALUES ('orders', 'orders', 'mrn://asset/table/postgresql/shop.orders', 'Table', '{PostgreSQL}', '{}', 'test', '{}')`)
	s.exec(`INSERT INTO roles (name, description) VALUES ('editor', 'Edits the catalog')`)
	s.exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = 'editor' AND p.resource_type = 'assets'`)
	s.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = 'editor'`, s.ids["alice"])
	alice, err := users.Get(t.Context(), s.ids["alice"])
	require.NoError(t, err)
	token, err := auth.NewService(auth.NewPostgresRepository(s.db), users, auth.WithSigningKeyEncryptor(box)).GenerateTokenForClient(t.Context(), alice, "some-app", "", nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	s.server.RegisterRoutes(mux)
	return &factServer{
		slackServer: s,
		suggested: notes.New(asset.NewService(asset.NewPostgresRepository(s.db, noMetrics{})), knowledge.NewService(knowledge.NewPostgresRepository(s.db)),
			docs.NewService(docs.NewPostgresRepository(s.db)), team.NewService(team.NewPostgresRepository(s.db))),
		person: auth.NewUserPrincipal(alice),
		app: func(method, path, body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			return w
		},
	}
}

// suggest has a fact about orders suggested from what alice wrote, and returns its id.
func (s *factServer) suggest(statement string) string {
	s.t.Helper()
	e, err := s.suggested.Suggest(s.t.Context(), s.person, notes.Suggestion{Statement: statement, About: []notes.About{{Asset: "orders"}}}, []string{"no, " + statement},
		knowledge.Origin{Via: "assistant", Reason: "corrected", ConversationID: "conversation-1", TurnID: "turn-1"})
	require.NoError(s.t, err)
	return e.AssetID
}

func (s *factServer) text(sql string, args ...any) string {
	s.t.Helper()
	var out string
	require.NoError(s.t, s.db.QueryRow(s.t.Context(), sql, args...).Scan(&out))
	return out
}

func (s *factServer) decide(id, body string) {
	s.t.Helper()
	w := s.as["alice"]("POST", "/api/v1/knowledge/entries/"+id+"/status", body)
	require.Equal(s.t, http.StatusOK, w.Code, w.Body.String())
}

// confirmedBy is who the entry says confirmed it, or nothing.
func (s *factServer) confirmedBy(id string) string {
	s.t.Helper()
	w := s.as["bob"]("GET", "/api/v1/knowledge/entries/"+id, "")
	require.Equal(s.t, http.StatusOK, w.Code, w.Body.String())
	var e knowledge.Entry
	require.NoError(s.t, json.Unmarshal(w.Body.Bytes(), &e))
	if e.Confirmed == nil {
		return ""
	}
	return e.Confirmed.By
}

func TestAReaderIsNotShownAFactSomeoneElseHasNotKept(t *testing.T) {
	s := newFactServer(t)
	waits, refused := s.suggest("orders counts test shops too"), s.suggest("orders leaves out refunds")
	s.decide(refused, `{"to":"retired","from":"in_review","note":"said in anger"}`)

	for _, path := range []string{
		"/entries?suggested=true",
		"/entries?suggested=true&status=retired",
		"/entries/" + waits + "?suggested=true",
		"/entries/" + refused + "?suggested=true",
		"/about/orders?suggested=true",
	} {
		w := s.as["bob"]("GET", "/api/v1/knowledge"+path, "")
		for _, words := range []string{"counts test shops", "leaves out refunds", "said in anger"} {
			assert.NotContains(t, w.Body.String(), words, "%s answered %d", path, w.Code)
		}
	}
	assert.Contains(t, s.as["alice"]("GET", "/api/v1/knowledge/entries?suggested=true", "").Body.String(), "counts test shops", "alice still finds her own")
}

func TestNobodyIsNamedForAFactAnAppPutInForce(t *testing.T) {
	s := newFactServer(t)
	w := s.app("POST", "/api/v1/knowledge/entries", `{"kind":"fact","title":"orders is in pounds","content":"orders is in pounds","fields":{"as_of":"2026-12-24"}}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var made knowledge.Entry
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &made))
	w = s.app("POST", "/api/v1/knowledge/entries/"+made.AssetID+"/status", `{"to":"active"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, s.confirmedBy(made.AssetID))
}

func TestANewTitleOnTheWriteUpEndsTheConfirmation(t *testing.T) {
	s := newFactServer(t)
	id := s.suggest("orders is in pence")
	s.decide(id, `{"to":"active","from":"in_review"}`)
	require.Equal(t, "alice", s.confirmedBy(id))
	page := s.text(`SELECT dp.id::text FROM doc_pages dp JOIN assets a ON a.mrn = dp.entity_id WHERE a.id = $1`, id)
	w := s.app("PUT", "/api/v1/docs/pages/"+page, `{"title":"No longer so: orders is in pounds"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, s.confirmedBy(id))
}

func TestWhatAPersonWroteGoesWithTheirAccount(t *testing.T) {
	s := newFactServer(t)
	waits, refused, kept := s.suggest("orders counts test shops too"), s.suggest("orders leaves out refunds"), s.suggest("orders is in pence")
	s.decide(refused, `{"to":"retired","from":"in_review"}`)
	s.decide(kept, `{"to":"active","from":"in_review"}`)
	w := s.as["ada"]("DELETE", "/api/v1/users/"+s.ids["alice"], "")
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	for name, id := range map[string]string{"waiting": waits, "turned down": refused, "kept": kept} {
		assert.Empty(t, s.text(`SELECT COALESCE((SELECT concat(origin->>'evidence', origin->>'conversation_id') FROM knowledge_entries WHERE asset_id = $1), '')`, id), name)
	}
}
