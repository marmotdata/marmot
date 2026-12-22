package llm

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDiscoverContextLength(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/show" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"parameters":"num_ctx                        8192\ntemperature 1","model_info":{"gpt-oss.context_length":131072,"gpt-oss.rope.scaling.original_context_length":4096}}`))
	}))
	defer srv.Close()
	cl, err := DiscoverContextLength(t.Context(), srv.URL+"/v1", "gpt-oss")
	if err != nil || cl.Tokens != 8192 || cl.Max != 131072 {
		t.Fatalf("%+v %v", cl, err)
	}
	if _, err := DiscoverContextLength(t.Context(), srv.URL+"/nothing", "gpt-oss"); err == nil {
		t.Error("a server that does not say gave a length")
	}
}
