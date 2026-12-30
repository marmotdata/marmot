package modelconn

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// What a provider put on its replies is for whoever holds the key it was given under, at the address and model it came from.
func TestWhatAProviderAddedEndsWithTheKeyItCameUnder(t *testing.T) {
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = append(sent, string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"kelp","choices":[{"message":{"content":"Two.","extra_content":{"signature":"kestrel"}},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)

	s := newService(t, true)
	in := ollamaInput("Home")
	in.BaseURL, in.Model, in.APIKey = srv.URL+"/v1", "kelp", str("sk-first")
	c, err := s.Create(t.Context(), in, "")
	require.NoError(t, err)
	say := func(history json.RawMessage) (string, json.RawMessage) {
		res, err := s.Resolve(t.Context(), PurposeChat, c.ID)
		require.NoError(t, err)
		chat, err := res.Model.Chat("c", "s", nil, history)
		require.NoError(t, err)
		_, err = chat.Send(t.Context(), llm.Turn{Text: "How many?"})
		require.NoError(t, err)
		stored, err := chat.History()
		require.NoError(t, err)
		return sent[len(sent)-1], stored
	}
	_, stored := say(nil)
	require.Contains(t, string(stored), "kestrel")

	in.Name, in.APIKey = "Renamed", nil
	_, err = s.Update(t.Context(), c.ID, in)
	require.NoError(t, err)
	body, _ := say(stored)
	assert.Contains(t, body, "kestrel", "a new name changes nothing")

	in.APIKey = str("sk-second")
	_, err = s.Update(t.Context(), c.ID, in)
	require.NoError(t, err)
	body, _ = say(stored)
	assert.NotContains(t, body, "kestrel")
	listed, err := s.List(t.Context())
	require.NoError(t, err)
	raw, err := json.Marshal(listed)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "sk-")
}
