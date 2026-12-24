package v1

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/user"
)

func TestNobodyIsNamedForAnOrdinaryFactThatSaysSomethingElseNow(t *testing.T) {
	s := newFactServer(t)
	for name, change := range map[string]func(id, page string) *httptest.ResponseRecorder{
		"name": func(id, _ string) *httptest.ResponseRecorder {
			return s.app("PUT", "/api/v1/assets/"+id, `{"name":"orders is in pounds"}`)
		},
		"summary": func(id, _ string) *httptest.ResponseRecorder {
			return s.app("PUT", "/api/v1/assets/"+id, `{"user_description":"in pounds"}`)
		},
		"title": func(_, page string) *httptest.ResponseRecorder {
			return s.app("PUT", "/api/v1/docs/pages/"+page, `{"title":"orders is in pounds"}`)
		},
		"text": func(_, page string) *httptest.ResponseRecorder {
			return s.app("PUT", "/api/v1/docs/pages/"+page, `{"content":"orders is in pounds"}`)
		},
		"put in force again by an app": func(id, _ string) *httptest.ResponseRecorder {
			s.app("PUT", "/api/v1/knowledge/entries/"+id, `{"status":"draft","fields":{"as_of":"2026-12-24"}}`)
			return s.app("PUT", "/api/v1/knowledge/entries/"+id, `{"status":"active","fields":{"as_of":"2026-12-24"}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			title := "orders is in pence, " + name
			w := s.as["alice"]("POST", "/api/v1/knowledge/entries", `{"kind":"fact","title":"`+title+`","content":"`+title+`","fields":{"as_of":"2026-12-24"}}`)
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			var made knowledge.Entry
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &made))
			s.decide(made.AssetID, `{"to":"active"}`)
			require.Equal(t, "alice", s.confirmedBy(made.AssetID))
			w = change(made.AssetID, s.text(`SELECT dp.id::text FROM doc_pages dp JOIN assets a ON a.mrn = dp.entity_id WHERE a.id = $1`, made.AssetID))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Empty(t, s.confirmedBy(made.AssetID))
		})
	}
}

func TestANoteOnARefusedFactGoesWithTheAccount(t *testing.T) {
	s := newFactPeople(t)
	id := s.suggestTo("bob", "orders leaves out refunds")
	require.Equal(t, http.StatusOK, s.code("bob", id, "answer", `{"keep":false,"note":"said in anger"}`))
	w := s.as["ada"]("DELETE", "/api/v1/users/"+s.ids["bob"], "")
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Equal(t, "0", s.text(`SELECT COUNT(*)::text FROM knowledge_status_events WHERE note = 'said in anger'`))
}

func TestAnEditorIsNotToldThatAFactWaitsForSomeoneElse(t *testing.T) {
	s := newFactPeople(t)
	id := s.suggestTo("bob", "orders leaves out refunds")
	for _, body := range []string{`{"to":"active"}`, `{"to":"active","from":"draft"}`, `{"to":"nonsense"}`} {
		assert.Equal(t, s.code("carol", uuid.NewString(), "status", body), s.code("carol", id, "status", body), body)
	}
}

func TestAModelIsNotGivenAHeldBackFactAmongWhatSomeoneOwns(t *testing.T) {
	s := newFactServer(t)
	id := s.suggest("orders is in pence")
	s.decide(id, `{"to":"active","from":"in_review"}`)
	s.exec(`UPDATE knowledge_entries SET review_reason = 'orders no longer has the column total.' WHERE asset_id = $1`, id)
	key, err := user.NewService(user.NewPostgresRepository(s.db)).CreateAPIKey(t.Context(), s.ids["alice"], "a model", nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	s.server.RegisterRoutes(mux)
	for tool, args := range map[string]string{"get_my_assets": `{}`, "find_ownership": `{"username":"alice"}`} {
		r := httptest.NewRequest("POST", "/api/v1/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`))
		r.Header.Set("X-API-Key", key.Key)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		if got := w.Body.String(); strings.Contains(got, "orders is in pence") {
			assert.Contains(t, got, "no longer has the column total", "%s gives it without a word", tool)
		}
	}
}
