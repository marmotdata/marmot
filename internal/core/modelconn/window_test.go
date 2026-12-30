package modelconn

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// llama.cpp's server with a key lists its models only to who has it. The key goes to the connection's own address and to no other, not even one it points to.
func TestTheWindowIsAskedForWithTheConnectionsKey(t *testing.T) {
	const key = "sk-home"
	var elsewhere, keyed []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		elsewhere = append(elsewhere, r.Header.Get("Authorization"))
	}))
	t.Cleanup(other.Close)
	away := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "llama.cpp")
		if r.Header.Get("Authorization") != "" {
			keyed = append(keyed, r.URL.Path)
		}
		switch {
		case r.URL.Path == "/v1/chat/completions":
			_, _ = io.WriteString(w, `{"model":"q","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`)
		case r.URL.Path != "/v1/models":
			http.NotFound(w, r)
		case r.Header.Get("Authorization") != "Bearer "+key:
			w.WriteHeader(http.StatusUnauthorized)
		case away:
			http.Redirect(w, r, other.URL+"/v1/models", http.StatusTemporaryRedirect)
		default:
			_, _ = io.WriteString(w, `{"data":[{"id":"q","owned_by":"llamacpp","meta":{"n_ctx":8192,"n_ctx_train":262144}}]}`)
		}
	}))
	t.Cleanup(srv.Close)

	s := newService(t, true)
	in := ollamaInput("Home")
	in.BaseURL, in.Model = srv.URL+"/v1", "q"
	in.APIKey = str("sk-mistyped")
	c, err := s.Create(t.Context(), in, "")
	require.NoError(t, err)
	assert.Equal(t, 32768, s.window(t.Context(), *c, askWindowFrom), "it does not say")
	in.APIKey = str(key)
	c, err = s.Update(t.Context(), c.ID, in)
	require.NoError(t, err)
	keyed = nil

	res, err := s.Test(t.Context(), c.ID, "")
	require.NoError(t, err)
	assert.Equal(t, 8192, res.ServerContextTokens)
	assert.Equal(t, 8192, s.window(t.Context(), *c, askWindowFrom))
	assert.Equal(t, []string{"/v1/chat/completions", "/v1/models", "/v1/models"}, keyed, "Ollama's questions carry none")

	away = true
	res, err = s.Test(t.Context(), c.ID, "")
	require.NoError(t, err)
	assert.Zero(t, res.ServerContextTokens)
	assert.Empty(t, elsewhere)

	moved := *c
	moved.BaseURL = other.URL + "/v1"
	s.window(t.Context(), moved, askWindowFrom)
	require.NotEmpty(t, elsewhere, "it is asked")
	for _, sent := range elsewhere {
		assert.Empty(t, sent)
	}
}
