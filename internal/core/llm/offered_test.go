package llm

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestOfferedOllama(t *testing.T) {
	can := map[string]string{"big:cloud": `["completion","tools"]`, "mine": `["completion","tools"],"remote_host":"https://ollama.com:443"`, "nomic-embed": `["embedding"]`, "gemma:7b": `["completion"]`, "qwen:8b": `["completion","tools"]`, "gpt-oss:20b": `["completion","tools","thinking"]`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"nomic-embed"},{"id":"gemma:7b"},{"id":"big:cloud"},{"id":"mine"},{"id":"qwen:8b"},{"id":"gpt-oss:20b"}]}`)
		case "/api/show":
			if r.Header.Get("Authorization") != "" {
				t.Error("the key went to a request that needs none")
			}
			var in struct{ Model string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			_, _ = io.WriteString(w, `{"capabilities":`+can[in.Model]+`}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for _, address := range []string{srv.URL, srv.URL + "/", srv.URL + "/v1"} {
		got, base, err := OfferedOpenAI(t.Context(), address, "key")
		want := []OfferedModel{{ID: "gemma:7b"}, {ID: "big:cloud"}, {ID: "mine"}, {ID: "qwen:8b", Suggested: true}, {ID: "gpt-oss:20b"}}
		if err != nil || base != srv.URL+"/v1" || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v at %s, %v", address, got, base, err)
		}
	}
}

func TestOfferedByAnotherServer(t *testing.T) {
	tests := []struct {
		name, answer string
		want         []OfferedModel
		fails        bool
	}{
		{"only one is the one", `{"data":[{"id":"only","max_model_len":40960}]}`, []OfferedModel{{ID: "only", ContextTokens: 40960, Suggested: true}}, false},
		{"llama.cpp's server, which lists the most a model supports", `{"data":[{"id":"a","owned_by":"llamacpp","context_length":262144}]}`, []OfferedModel{{ID: "a", Suggested: true}}, false},
		{"llama.cpp's server, which names a model by the path of its file", `{"data":[{"id":"/home/ada/models/a.gguf","owned_by":"llamacpp","context_length":262144}]}`, []OfferedModel{{ID: "a.gguf", Suggested: true}}, false},
		{"and keeps in a folder that sounds like no chat model", `{"data":[{"id":"C:\\Users\\Ada\\embeddings\\a.gguf","owned_by":"llamacpp"}]}`, []OfferedModel{{ID: "a.gguf", Suggested: true}}, false},
		{"several of llama.cpp's, which are asked for by their names", `{"data":[{"id":"/a/q.gguf","owned_by":"llamacpp"},{"id":"org/q.gguf","owned_by":"llamacpp"}]}`, []OfferedModel{{ID: "/a/q.gguf"}, {ID: "org/q.gguf"}}, false},
		{"several that nothing tells apart", `{"data":[{"id":"a","context_length":1000000},{"id":"b"},{"id":""}]}`, []OfferedModel{{ID: "a", ContextTokens: 1000000}, {ID: "b"}}, false},
		{"Mistral's, which says what each can do", `{"data":[{"id":"a","max_context_length":262144,"capabilities":{"completion_chat":true,"ocr":false}},{"id":"b","max_context_length":16384,"capabilities":{"completion_chat":false,"classification":true}},{"id":"c"}]}`, []OfferedModel{{ID: "a", ContextTokens: 262144}, {ID: "c"}}, false},
		{"capabilities of another shape", `{"data":[{"id":"a","capabilities":["chat"]},{"id":"b","capabilities":{"reasoning_effort":["low"]}},{"id":"c","capabilities":null}]}`, []OfferedModel{{ID: "a"}, {ID: "b"}, {ID: "c"}}, false},
		{"none", `{"data":[]}`, []OfferedModel{}, false},
		{"something else", `{"status":"ok"}`, nil, true},
		{"a page", `<html>`, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer key" {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer srv.Close()
			got, _, err := OfferedOpenAI(t.Context(), srv.URL+"/v1", "key")
			if (err != nil) != tc.fails || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%+v, %v", got, err)
			}
		})
	}
}

func TestOfferedAnthropic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer key" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"claude-large","line":"opus","lifecycle":"active","max_input_tokens":1000000},
			{"id":"claude-going","line":"sonnet","lifecycle":"deprecated","max_input_tokens":200000},
			{"id":"claude-middle","line":"sonnet","lifecycle":"active","max_input_tokens":200000}],"has_more":false}`)
	}))
	defer srv.Close()
	got, err := OfferedAnthropic(t.Context(), srv.URL, "key")
	want := []OfferedModel{{ID: "claude-large", ContextTokens: 1000000}, {ID: "claude-going", ContextTokens: 200000}, {ID: "claude-middle", ContextTokens: 200000, Suggested: true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := OfferedAnthropic(t.Context(), srv.URL, "wrong"); err == nil {
		t.Error("a refused key gave a list")
	}
}

// The only model of a server is suggested, unless Ollama says that it runs elsewhere.
func TestOfferedAloneByOllama(t *testing.T) {
	for show, want := range map[string]bool{
		`{"capabilities":["completion"]}`:                                                true,
		`{"capabilities":["completion","tools"],"remote_host":"https://ollama.com:443"}`: false,
		`{"capabilities":["completion","tools"],"remote_model":"gpt-oss:120b"}`:          false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			answer := show
			if r.URL.Path == "/v1/models" {
				answer = `{"data":[{"id":"mine"}]}`
			}
			_, _ = io.WriteString(w, answer)
		}))
		got, _, err := OfferedOpenAI(t.Context(), srv.URL+"/v1", "")
		srv.Close()
		if err != nil || !reflect.DeepEqual(got, []OfferedModel{{ID: "mine", Suggested: want}}) {
			t.Errorf("%s: %+v, %v", show, got, err)
		}
	}
}

func TestAKeyThatMayNotListIsNotRefused(t *testing.T) {
	for body, refused := range map[string]bool{
		`{"error":{"message":"You have insufficient permissions for this operation. Missing scopes: api.model.read."}}`: false,
		`{"error":{"message":"Incorrect API key provided."}}`:                                                           true,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, body)
		}))
		_, _, err := OfferedOpenAI(t.Context(), srv.URL+"/v1", "key")
		srv.Close()
		if err == nil || errors.Is(err, ErrKeyRefused) != refused {
			t.Errorf("%s: %v", body, err)
		}
	}
}
