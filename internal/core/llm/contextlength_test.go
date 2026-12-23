package llm

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// ollama is a server that answers the two questions as Ollama does; an empty answer is not found.
func ollama(t *testing.T, ps, show string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := map[string]string{"GET /api/ps": ps, "POST /api/show": show}[r.Method+" "+r.URL.Path]
		if answer == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func TestContextNote(t *testing.T) {
	const (
		loaded = `{"models":[{"name":"mistral-small:24b","model":"mistral-small:24b","context_length":4096},{"name":"registry.local:5000/team/tiny:latest","model":"registry.local:5000/team/tiny:latest","context_length":65536},{"name":"qwen-long:latest","model":"qwen-long:latest","context_length":40960},{"name":"qwen-long:8b","model":"qwen-long:8b","context_length":2048}]}`
		plain  = `{"parameters":"temperature 1","model_info":{"llama.context_length":131072}}`
		sets   = `{"parameters":"num_ctx 16384","model_info":{"llama.context_length":131072}}`
	)
	tests := []struct {
		name, ps, show, model string
		tokens                int
		warns, unchecked      bool
	}{
		{"loaded smaller than entered, and the model sets nothing", loaded, plain, "mistral-small:24b", 4096, true, false},
		{"loaded large enough", loaded, plain, "qwen-long", 40960, false, false},
		{"a name without a tag is the latest, not another tag", loaded, "", "qwen-long:latest", 40960, false, false},
		{"another tag of the same model", loaded, plain, "qwen-long:8b", 2048, true, false},
		{"a registry with a port is not a tag", loaded, plain, "registry.local:5000/team/tiny", 65536, false, false},
		{"what is loaded counts over what the model sets", loaded, sets, "qwen-long", 40960, false, false},
		{"not loaded, but the model sets a size", loaded, sets, "gemma:7b", 16384, true, false},
		{"not loaded and nothing set", loaded, plain, "gemma:7b", 0, false, true},
		{"an older Ollama that lists no size", `{"models":[{"name":"gemma:7b","model":"gemma:7b"}]}`, plain, "gemma:7b", 0, false, true},
		{"another kind of server", "", "", "gpt-large", 0, false, true},
		{"a server that answers any path with a page", "<html>", "<html>", "gpt-large", 0, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens, warning, unchecked := ContextNote(t.Context(), ollama(t, tc.ps, tc.show), tc.model, 32768)
			if tokens != tc.tokens || (warning != "") != tc.warns || (unchecked != "") != tc.unchecked {
				t.Errorf("tokens %d, warning %q, unchecked %q", tokens, warning, unchecked)
			}
			if tc.unchecked && !strings.Contains(unchecked, "could not check") {
				t.Errorf("unchecked does not say so: %q", unchecked)
			}
		})
	}
}
