package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// machine stands in for the machine Marmot runs on: what listens where, and every address that was dialled.
type machine struct {
	t       *testing.T
	listens map[string]http.HandlerFunc
	// bare is set when Marmot does not run in a container.
	bare    bool
	mu      sync.Mutex
	dialled []string
}

func (m *machine) dial(ctx context.Context, network, address string) (net.Conn, error) {
	m.mu.Lock()
	m.dialled = append(m.dialled, address)
	m.mu.Unlock()
	h := m.listens[address]
	if h == nil {
		return nil, errors.New("connection refused")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			m.t.Error("a request carries credentials")
		}
		h(w, r)
	}))
	m.t.Cleanup(srv.Close)
	return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
}

func (m *machine) find() []FoundModel {
	return findModels(m.t.Context(), lookupClient(m.dial), !m.bare)
}

// fakeOllama answers as Ollama does: tags and ps as given, and for each model what show holds of it.
func fakeOllama(tags, ps string, show map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := ""
		switch r.Method + " " + r.URL.Path {
		case "GET /api/tags":
			answer = tags
		case "GET /api/ps":
			answer = ps
		case "POST /api/show":
			var in struct{ Model string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			answer = show[in.Model]
		}
		if answer == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, answer)
	}
}

const (
	works = `{"capabilities":["completion","tools"],"model_info":{"x.context_length":131072}}`
	none  = `{"models":[]}`
)

func tag(name, more string) string {
	return `{"name":"` + name + `","size":13000000000` + more + `}`
}

func list(tags ...string) string { return `{"models":[` + strings.Join(tags, ",") + `]}` }

func TestLookingForModelsTriesAFewAddressesAndNoOther(t *testing.T) {
	want := []string{"127.0.0.1:11434", "127.0.0.1:1234", "127.0.0.1:8080", "127.0.0.1:9931", "host.docker.internal:11434", "host.docker.internal:1234", "host.docker.internal:8080", "host.docker.internal:9931"}
	redirect := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:5432/", http.StatusTemporaryRedirect)
	}
	for name, listens := range map[string]map[string]http.HandlerFunc{
		"nothing there": nil,
		"something that sends elsewhere": {
			"127.0.0.1:11434": redirect, "127.0.0.1:1234": redirect, "127.0.0.1:9931": redirect, "127.0.0.1:8080": redirect, "host.docker.internal:11434": redirect,
		},
		"models there": {"127.0.0.1:11434": fakeOllama(list(tag("gpt-oss:20b", "")), none, map[string]string{"gpt-oss:20b": works})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HTTP_PROXY", "http://192.0.2.1:3128")
			m := &machine{t: t, listens: listens}
			for _, bare := range []bool{false, true} {
				m.bare, m.dialled = bare, nil
				m.find()
				slices.Sort(m.dialled)
				want := want
				if bare {
					want = want[:4]
				}
				if got := slices.Compact(m.dialled); !slices.Equal(got, want) {
					t.Errorf("outside a container %t: dialled %v, want %v", bare, got, want)
				}
			}
		})
	}

	m := &machine{t: t}
	for _, address := range []string{"127.0.0.1:80", "localhost:11434", "192.168.1.20:11434", "169.254.169.254:80", "host.docker.internal:22"} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address, http.NoBody)
		resp, err := lookupClient(m.dial).Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, errNotLookedAt) || len(m.dialled) > 0 {
			t.Errorf("%s: %v, dialled %v", address, err, m.dialled)
		}
	}
}

// host.docker.internal is a name like any other outside Docker.
func TestANameThatLeadsAwayFromHereIsNotLookedAt(t *testing.T) {
	for s, want := range map[string]bool{
		"127.0.0.1": true, "::1": true, "172.17.0.1": true, "192.168.65.254": true, "fdc4:f303:9324::254": true,
		"8.8.8.8": false, "2606:4700:4700::1111": false, "100.64.0.1": false, "169.254.169.254": false, "fd00:ec2::254": false, "0.0.0.0": false, "::ffff:8.8.8.8": false,
	} {
		if near(netip.MustParseAddr(s)) != want {
			t.Errorf("near(%s) = %t", s, !want)
		}
	}
	conn, err := lookupClient(nil).Transport.(*http.Transport).DialContext(t.Context(), "tcp", "8.8.8.8:11434")
	if conn != nil || !errors.Is(err, errNotLookedAt) {
		t.Errorf("dial = %v", err)
	}
}

func TestWhichOllamaModelIsOffered(t *testing.T) {
	const embeds = `{"capabilities":["embedding"]}`
	tests := []struct {
		name, tags, ps string
		show           map[string]string
		want           []FoundModel
	}{
		{"the newest that can use tools", list(tag("nomic:latest", ""), tag("gemma:4b", ""), tag("gpt-oss:20b", ""), tag("qwen:8b", "")), none,
			map[string]string{"nomic:latest": embeds, "gemma:4b": `{"capabilities":["completion"]}`, "gpt-oss:20b": works, "qwen:8b": works},
			[]FoundModel{{Model: "gpt-oss:20b"}}},
		{"one that is loaded comes first", list(tag("gpt-oss:20b", ""), tag("qwen:8b", "")), `{"models":[{"name":"qwen:8b","context_length":65536}]}`,
			map[string]string{"gpt-oss:20b": works, "qwen:8b": works}, []FoundModel{{Model: "qwen:8b", ContextTokens: 65536}}},
		{"a small window gives way to a large one", list(tag("qwen:8b", ""), tag("gpt-oss:20b", "")), `{"models":[{"name":"qwen:8b","context_length":4096}]}`,
			map[string]string{"gpt-oss:20b": works, "qwen:8b": works}, []FoundModel{{Model: "gpt-oss:20b"}}},
		{"only a small window, which can be raised", list(tag("qwen:8b", "")), `{"models":[{"name":"qwen:8b","context_length":4096}]}`,
			map[string]string{"qwen:8b": works}, []FoundModel{{Model: "qwen:8b", ContextTokens: 4096}}},
		{"a window known before loading", list(tag("qwen:8b", "")), none,
			map[string]string{"qwen:8b": `{"capabilities":["completion","tools"],"serving_context_length":8192}`}, []FoundModel{{Model: "qwen:8b", ContextTokens: 8192}}},
		{"a window no setting can raise enough", list(tag("old:7b", "")), none,
			map[string]string{"old:7b": `{"capabilities":["completion","tools"],"model_info":{"x.context_length":8192}}`}, nil},
		{"passed on to a cloud, by the list", list(tag("gpt-oss:120b", `,"remote_host":"https://ollama.com:443"`), tag("mine", `,"remote_model":"gpt-oss:120b"`)), none,
			map[string]string{"gpt-oss:120b": works, "mine": works}, nil},
		{"passed on to a cloud, by its details", list(tag("mine", "")), none,
			map[string]string{"mine": `{"capabilities":["completion","tools"],"remote_host":"https://ollama.com:443"}`}, nil},
		{"passed on to a cloud, by its name", list(tag("gpt-oss:120b-cloud", ""), tag("kimi:Cloud", "")), none,
			map[string]string{"gpt-oss:120b-cloud": works, "kimi:Cloud": works}, nil},
		{"without weights here", `{"models":[{"name":"gpt-oss:120b","size":384},{"name":"b"}]}`, none, map[string]string{"gpt-oss:120b": works, "b": works}, nil},
		{"a name that is no name", list(tag("free money <b>", ""), tag(strings.Repeat("a", 300), "")), none, map[string]string{"free money <b>": works}, nil},
		{"details that cannot be read", list(tag("gpt-oss:20b", "")), none, nil, nil},
		{"another kind of server", `<html>`, "", nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for i := range tc.want {
				tc.want[i].Service, tc.want[i].BaseURL, tc.want[i].Here = "Ollama", "http://127.0.0.1:11434/v1", true
			}
			got := (&machine{t: t, listens: map[string]http.HandlerFunc{"127.0.0.1:11434": fakeOllama(tc.tags, tc.ps, tc.show)}}).find()
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLMStudioIsNeverSaidToRunHere(t *testing.T) {
	answer := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"models":[
			{"type":"embedding","key":"nomic","loaded_instances":[{"id":"nomic","config":{"context_length":65536}}]},
			{"type":"llm","key":"cold","capabilities":{"trained_for_tool_use":true},"max_context_length":131072,"loaded_instances":[]},
			{"type":"llm","key":"talker","capabilities":{"trained_for_tool_use":false},"loaded_instances":[{"id":"talker","config":{"context_length":65536}}]},
			{"type":"llm","key":"q","capabilities":{"trained_for_tool_use":true},"loaded_instances":[{"id":"q","config":{"context_length":4096}},{"id":"q:2","config":{"context_length":40000}}]}]}`)
	}
	got := (&machine{t: t, listens: map[string]http.HandlerFunc{"host.docker.internal:1234": answer}}).find()
	want := []FoundModel{{Service: "LM Studio", BaseURL: "http://host.docker.internal:1234/v1", Model: "q:2", ContextTokens: 40000}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

// fakeLlamaServer answers as llama.cpp's server does: the list as given, and for each model what props holds of it.
func fakeLlamaServer(models string, props map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "llama.cpp")
		answer := ""
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			answer = models
		case "GET /props":
			if r.URL.Query().Get("autoload") == "false" {
				answer = props[r.URL.Query().Get("model")]
			}
		}
		if answer == "" {
			w.WriteHeader(http.StatusNotFound)
			answer = `{"error":{"message":"File Not Found","type":"not_found_error","code":404}}`
		}
		_, _ = io.WriteString(w, answer)
	}
}

func TestWhichLlamaServerModelIsOffered(t *testing.T) {
	const (
		tools = `{"chat_template_caps":{"supports_tools":true,"supports_tool_calls":true}}`
		plain = `{"chat_template_caps":{"supports_tools":false,"supports_tool_calls":false}}`
	)
	entry := func(id, owner, window string) string {
		return `{"id":"` + id + `","object":"model","owned_by":"` + owner + `","meta":{"n_ctx":` + window + `,"n_ctx_train":262144,"size":16000000000}}`
	}
	models := func(e ...string) string { return `{"object":"list","data":[` + strings.Join(e, ",") + `]}` }
	for _, tc := range []struct {
		name, models string
		props        map[string]string
		want         []FoundModel
	}{
		{"the one it runs", models(entry("ggml-org/Qwen-GGUF:Q4_K_M", "llamacpp", "32768")), map[string]string{"ggml-org/Qwen-GGUF:Q4_K_M": tools}, []FoundModel{{Model: "ggml-org/Qwen-GGUF:Q4_K_M", ContextTokens: 32768}}},
		{"one started from a file, without its folders", models(entry("/home/ada/models/q.gguf", "llamacpp", "32768")), map[string]string{"/home/ada/models/q.gguf": tools}, []FoundModel{{Model: "q.gguf", ContextTokens: 32768}}},
		{"with a small window, which can be raised", models(entry("q.gguf", "llamacpp", "4096")), map[string]string{"q.gguf": tools}, []FoundModel{{Model: "q.gguf", ContextTokens: 4096}}},
		{"of several, one that is loaded with room", models(`{"id":"cold","owned_by":"llamacpp","context_length":262144}`, entry("small", "llamacpp", "4096"), entry("large", "llamacpp", "65536")),
			map[string]string{"cold": tools, "small": tools, "large": tools}, []FoundModel{{Model: "large", ContextTokens: 65536}}},
		{"one whose template has no tools", models(entry("q.gguf", "llamacpp", "32768")), map[string]string{"q.gguf": plain}, nil},
		{"one that does not say", models(entry("q.gguf", "llamacpp", "32768")), nil, nil},
		{"still loading", models(`{"id":"q.gguf","owned_by":"llamacpp","meta":null}`), map[string]string{"q.gguf": tools}, nil},
		{"a name that is no name", models(entry("free money <b>", "llamacpp", "32768")), map[string]string{"free money <b>": tools}, nil},
		{"one that supports too little, whatever it is started with", `{"object":"list","data":[{"id":"q.gguf","owned_by":"llamacpp","meta":{"n_ctx":8192,"n_ctx_train":8192,"size":16000000000}}]}`, map[string]string{"q.gguf": tools}, nil},
		{"another server with the same list", models(entry("q", "someone", "32768")), map[string]string{"q": tools}, nil},
		{"a web page", `<!doctype html><title>Marmot</title>`, nil, nil},
		{"a server that needs a sign-in", "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i := range tc.want {
				tc.want[i].Service, tc.want[i].BaseURL, tc.want[i].Here = "llama.cpp", "http://127.0.0.1:9931/v1", true
			}
			for _, port := range []string{"9931", "8080"} {
				got := (&machine{t: t, listens: map[string]http.HandlerFunc{"127.0.0.1:" + port: fakeLlamaServer(tc.models, tc.props)}}).find()
				for i := range tc.want {
					tc.want[i].BaseURL = "http://127.0.0.1:" + port + "/v1"
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Errorf("on %s got %+v, want %+v", port, got, tc.want)
				}
			}
		})
	}
}

func TestOneServiceUnderTwoAddressesIsOfferedOnce(t *testing.T) {
	small := fakeOllama(list(tag("a", "")), `{"models":[{"name":"a","context_length":4096}]}`, map[string]string{"a": works})
	large := fakeOllama(list(tag("b", "")), none, map[string]string{"b": works})
	for _, tc := range []struct {
		here, host http.HandlerFunc
		want       string
	}{{large, small, "127.0.0.1 b"}, {small, large, "host.docker.internal b"}, {large, large, "127.0.0.1 b"}} {
		got := (&machine{t: t, listens: map[string]http.HandlerFunc{"127.0.0.1:11434": tc.here, "host.docker.internal:11434": tc.host}}).find()
		if len(got) != 1 || !strings.Contains(got[0].BaseURL, strings.Fields(tc.want)[0]) || got[0].Model != strings.Fields(tc.want)[1] {
			t.Errorf("got %+v, want %s", got, tc.want)
		}
	}
}

func TestAServerThatDoesNotAnswerHoldsNobodyUp(t *testing.T) {
	stop := make(chan struct{})
	silent := func(http.ResponseWriter, *http.Request) { <-stop }
	started := time.Now()
	got := (&machine{t: t, listens: map[string]http.HandlerFunc{"127.0.0.1:11434": silent, "127.0.0.1:1234": silent}}).find()
	close(stop)
	if took := time.Since(started); len(got) > 0 || took > 2*firstAnswer {
		t.Errorf("found %+v in %s", got, took)
	}
}
