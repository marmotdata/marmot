package v1

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/user"
)

var signIns atomic.Int64

// join adds someone who signs in as themselves.
func (s *factServer) join(name string, roles ...string) {
	s.t.Helper()
	const password = "a-long-password"
	u, err := user.NewService(user.NewPostgresRepository(s.db)).Create(s.t.Context(), user.CreateUserInput{Username: name, Name: name, Password: password, RoleNames: roles})
	require.NoError(s.t, err)
	s.exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
	mux := http.NewServeMux()
	s.server.RegisterRoutes(mux)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/v1/users/login", strings.NewReader(`{"username":"`+name+`","password":"`+password+`"}`))
	// Sign-ins from one address are limited, for all servers of a process together
	r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", signIns.Add(1)%250+1)
	mux.ServeHTTP(w, r)
	var in struct {
		Token string `json:"access_token"`
	}
	require.NoError(s.t, json.Unmarshal(w.Body.Bytes(), &in), w.Body.String())
	require.NotEmpty(s.t, in.Token, w.Body.String())
	s.ids[name], s.as[name] = u.ID, signedIn(mux, in.Token)
}

func (s *factServer) suggestTo(name, statement string) string {
	s.t.Helper()
	u, err := user.NewService(user.NewPostgresRepository(s.db)).Get(s.t.Context(), s.ids[name])
	require.NoError(s.t, err)
	e, err := s.suggested.Suggest(s.t.Context(), auth.NewUserPrincipal(u), notes.Suggestion{Statement: statement, About: []notes.About{{Asset: "orders"}}}, []string{"no, " + statement},
		knowledge.Origin{Via: "assistant", Reason: "corrected", ConversationID: "conversation-1", TurnID: "turn-1"})
	require.NoError(s.t, err)
	return e.AssetID
}

// whoReads returns, of everyone, those that some route gives the words of a suggestion to.
func (s *factServer) whoReads(id, words string) []string {
	s.t.Helper()
	var out []string
	for _, name := range []string{"ada", "alice", "bob", "carol", "dan"} {
		for _, path := range []string{"/entries?suggested=true", "/entries?suggested=true&status=retired", "/entries/" + id + "?suggested=true", "/about/orders?suggested=true",
			"/entries", "/entries/" + id, "/about/orders", "/entries?q=" + strings.ReplaceAll(words, " ", "+")} {
			if strings.Contains(s.as[name]("GET", "/api/v1/knowledge"+path, "").Body.String(), words) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// alice, carol and ada may edit knowledge, and bob and dan may only read it.
func newFactPeople(t *testing.T) *factServer {
	s := newFactServer(t)
	s.join("carol", "user", "editor")
	s.join("dan", "user")
	return s
}

func (s *factServer) code(name, id, action, body string) int {
	return s.as[name]("POST", "/api/v1/knowledge/entries/"+id+"/"+action, body).Code
}

func TestOnlyItsPersonSeesAFactUntilTheyAnswer(t *testing.T) {
	s := newFactPeople(t)
	for _, name := range []string{"alice", "bob"} {
		id := s.suggestTo(name, "orders counts test shops for "+name)
		assert.Equal(t, []string{name}, s.whoReads(id, "test shops for "+name))
		for _, other := range []string{"ada", "carol", "dan"} {
			for _, body := range []string{`{"to":"active"}`, `{"to":"retired","note":"no"}`} {
				assert.Contains(t, []int{http.StatusNotFound, http.StatusForbidden}, s.code(other, id, "status", body), "%s publishes what %s has not kept", other, name)
			}
			assert.Equal(t, http.StatusNotFound, s.code(other, id, "answer", `{"keep":true}`), other)
		}
		assert.Equal(t, "in_review", s.text(`SELECT status FROM knowledge_entries WHERE asset_id = $1`, id))
	}
}

func TestAnEditorsOwnFactIsInForceWhenKept(t *testing.T) {
	s := newFactPeople(t)
	id := s.suggestTo("alice", "orders is in pence")
	require.Equal(t, http.StatusOK, s.code("alice", id, "answer", `{"keep":true}`))
	assert.Equal(t, "alice", s.confirmedBy(id))
	assert.Equal(t, []string{"ada", "alice", "bob", "carol", "dan"}, s.whoReads(id, "orders is in pence"))
	assert.Equal(t, http.StatusNotFound, s.code("alice", id, "answer", `{"keep":false}`), "it is an entry as any other from then on")
}

func TestAReadersFactIsPassedOnWhenKept(t *testing.T) {
	s := newFactPeople(t)
	id := s.suggestTo("bob", "orders is in pence")
	w := s.as["bob"]("POST", "/api/v1/knowledge/entries/"+id+"/answer", `{"keep":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"passed_on":true`)
	assert.Contains(t, w.Body.String(), `"status":"in_review"`)
	assert.Equal(t, http.StatusOK, s.code("bob", id, "answer", `{"keep":true}`), "twice is once")
	assert.Equal(t, []string{"ada", "alice", "bob", "carol"}, s.whoReads(id, "orders is in pence"), "those who may edit, and him")

	seen := s.as["carol"]("GET", "/api/v1/knowledge/entries/"+id+"?suggested=true", "").Body.String()
	assert.Contains(t, seen, `"said_by_name":"bob"`)
	assert.NotContains(t, seen, "no, orders is in pence")
	assert.NotContains(t, seen, "conversation-1")

	assert.Equal(t, http.StatusForbidden, s.code("bob", id, "status", `{"to":"active"}`))
	assert.Equal(t, http.StatusForbidden, s.code("dan", id, "status", `{"to":"active"}`))
	require.Equal(t, http.StatusOK, s.code("carol", id, "status", `{"to":"active","from":"in_review"}`))
	assert.Equal(t, "carol", s.confirmedBy(id))
}

func TestARefusedFactStaysBetweenTheTwo(t *testing.T) {
	s := newFactPeople(t)
	id := s.suggestTo("bob", "orders leaves out refunds")
	require.Equal(t, http.StatusOK, s.code("bob", id, "answer", `{"keep":true}`))
	require.Equal(t, http.StatusOK, s.code("carol", id, "status", `{"to":"retired","from":"in_review","note":"finance disagrees"}`))
	for _, words := range []string{"leaves out refunds", "finance disagrees"} {
		assert.Equal(t, []string{"bob", "carol"}, s.whoReads(id, words))
	}
	assert.Equal(t, http.StatusConflict, s.code("bob", id, "answer", `{"keep":true}`))

	own := s.suggestTo("bob", "orders counts test shops too")
	require.Equal(t, http.StatusOK, s.code("bob", own, "answer", `{"keep":false,"note":"said in anger"}`))
	assert.Equal(t, []string{"bob"}, s.whoReads(own, "counts test shops"))
}

func TestWhatOneSaidIsNoNewsToAnother(t *testing.T) {
	s := newFactPeople(t)
	a, b := s.suggestTo("alice", "orders is in pence"), s.suggestTo("bob", "orders is in pence")
	assert.NotEqual(t, a, b, "bob is not told that alice said it too")
}
