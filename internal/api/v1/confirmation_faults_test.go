package v1

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/knowledge"
)

// confirmed is a fact alice wrote and put in force herself.
func (s *factServer) confirmed(title string) string {
	s.t.Helper()
	w := s.as["alice"]("POST", "/api/v1/knowledge/entries", `{"kind":"fact","title":"`+title+`","content":"`+title+`","fields":{"as_of":"2026-12-24"}}`)
	require.Equal(s.t, http.StatusCreated, w.Code, w.Body.String())
	var made knowledge.Entry
	require.NoError(s.t, json.Unmarshal(w.Body.Bytes(), &made))
	s.decide(made.AssetID, `{"to":"active"}`)
	require.Equal(s.t, "alice", s.confirmedBy(made.AssetID))
	return made.AssetID
}

func TestSayingThatAnEntryStillHoldsDoesNotEndItsConfirmation(t *testing.T) {
	s := newFactServer(t)
	id := s.confirmed("orders is in pence")
	w := s.as["alice"]("POST", "/api/v1/knowledge/entries/"+id+"/reviewed", `{}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "alice", s.confirmedBy(id))
}

func TestRemovingTheTextOfAnEntryEndsItsConfirmation(t *testing.T) {
	s := newFactServer(t)
	id := s.confirmed("orders is in pence")
	w := s.app("DELETE", "/api/v1/docs/pages/"+s.text(`SELECT dp.id::text FROM doc_pages dp JOIN assets a ON a.mrn = dp.entity_id WHERE a.id = $1`, id), "")
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Empty(t, s.confirmedBy(id))
}

// An edit takes its time before it waits for the asset, which someone may confirm meanwhile.
func TestAnEditWrittenAfterTheConfirmationEndsIt(t *testing.T) {
	s := newFactServer(t)
	began := time.Now()
	id := s.confirmed("orders is in pence")
	assets := asset.NewPostgresRepository(s.db, noMetrics{})
	a, err := assets.Get(t.Context(), id)
	require.NoError(t, err)
	name := "orders is in pounds"
	a.Name, a.UpdatedAt = &name, began
	require.NoError(t, assets.Update(t.Context(), a))
	assert.Empty(t, s.confirmedBy(id))
}

func TestANoteOnARefusedFactGoesWithTheAccountOnceTheFactIsDeleted(t *testing.T) {
	s := newFactPeople(t)
	id := s.suggestTo("bob", "orders leaves out refunds")
	require.Equal(t, http.StatusOK, s.code("bob", id, "answer", `{"keep":false,"note":"said in anger"}`))
	require.Equal(t, http.StatusNoContent, s.as["ada"]("DELETE", "/api/v1/assets/"+id, "").Code)
	require.Equal(t, http.StatusNoContent, s.as["ada"]("DELETE", "/api/v1/users/"+s.ids["bob"], "").Code)
	assert.Equal(t, "0", s.text(`SELECT COUNT(*)::text FROM knowledge_status_events WHERE note = 'said in anger'`))
}
