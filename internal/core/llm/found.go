package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/core/netpolicy"
)

// FoundModel is a model that answers at one of the addresses where people run models themselves.
type FoundModel struct {
	// Service is the program that serves it, by its own name.
	Service string
	BaseURL string
	Model   string
	// ContextTokens is the window the service runs the model with, or zero when it does not say before the model is loaded.
	ContextTokens int
	// Here says that the service showed the model's weights to be its own. Without it the model may answer from another machine.
	Here bool
}

const (
	serviceOllama   = "Ollama"
	serviceLMStudio = "LM Studio"
	serviceLlama    = "llama.cpp"
	// lookupTimeout bounds each address: the first answer has to come within firstAnswer, and the questions after it within the rest.
	lookupTimeout = 3 * time.Second
	firstAnswer   = time.Second
	// maxShown bounds how many of Ollama's models are asked about.
	maxShown = 10
	// leastWeights is less than the weights of any model that can do Marmot's work. The entry of a model that runs elsewhere is a few hundred bytes.
	leastWeights = 100 << 20
)

// lookupAddresses are the only places looked at: the usual ports of Ollama, LM Studio and llama.cpp's server on this machine and, only when Marmot runs in a container, on the machine underneath. It is a list and not a pattern so that looking never becomes scanning. llama.cpp's server was at 8080 before it moved to 9931, and many still start it there. That is the usual port of much else too, Marmot included, so what answers has to name itself.
var lookupAddresses = []struct{ address, service string }{
	{"127.0.0.1:11434", serviceOllama},
	{"127.0.0.1:1234", serviceLMStudio},
	{"127.0.0.1:9931", serviceLlama},
	{"127.0.0.1:8080", serviceLlama},
	{dockerHost + ":11434", serviceOllama},
	{dockerHost + ":1234", serviceLMStudio},
	{dockerHost + ":9931", serviceLlama},
	{dockerHost + ":8080", serviceLlama},
}

var (
	errNotLookedAt = errors.New("not an address Marmot looks for models at")
	// plainName is what the name of a model may hold to be put in front of a person.
	plainName = regexp.MustCompile(`^[\w][\w./:@+-]{0,199}$`)
)

// OllamaAddress is where Ollama on this machine would be reached from here. In a container localhost is the container itself.
func OllamaAddress() (address string, contained bool) {
	if inContainer() {
		return "http://" + dockerHost + ":11434/v1", true
	}
	return "http://localhost:11434/v1", false
}

// inContainer reports whether Marmot runs in a Docker or Podman container.
func inContainer() bool {
	for _, mark := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(mark); err == nil {
			return true
		}
	}
	return false
}

type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// near reports whether ip is this machine or a private network. The name host.docker.internal means something only inside Docker, and elsewhere a DNS server could answer it with any address.
func near(ip netip.Addr) bool {
	ip = ip.Unmap()
	return (ip.IsLoopback() || ip.IsPrivate()) && !netpolicy.LinkLocalOrMetadata(ip)
}

// lookupClient makes requests to lookupAddresses alone, through dial. It uses no proxy, sends no credentials and follows no redirect.
func lookupClient(dial dialFunc) *http.Client {
	t := netpolicy.Transport(func(ip netip.Addr) bool { return !near(ip) }, ErrRefusedAddress)
	if dial == nil {
		dial = t.DialContext
	}
	t.Proxy = nil
	t.DisableKeepAlives = true
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		for _, a := range lookupAddresses {
			if a.address == address {
				return dial(ctx, network, address)
			}
		}
		return nil, errNotLookedAt
	}
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// FindModels looks for a model someone already runs, at most one for each program, the best it has for Marmot. It finds nothing rather than something doubtful.
func FindModels(ctx context.Context) []FoundModel {
	return findModels(ctx, lookupClient(nil), inContainer())
}

func findModels(ctx context.Context, client *http.Client, contained bool) []FoundModel {
	found := make([]*FoundModel, len(lookupAddresses))
	var wg sync.WaitGroup
	for i, a := range lookupAddresses {
		if !contained && strings.HasPrefix(a.address, dockerHost) {
			continue
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
			defer cancel()
			look := lookOllama
			switch a.service {
			case serviceLMStudio:
				look = lookLMStudio
			case serviceLlama:
				look = lookLlama
			}
			if m := look(ctx, client, "http://"+a.address); m != nil {
				m.Service, m.BaseURL = a.service, "http://"+a.address+"/v1"
				found[i] = m
			}
		})
	}
	wg.Wait()
	var out []FoundModel
	for _, m := range found {
		if m == nil {
			continue
		}
		at := slices.IndexFunc(out, func(o FoundModel) bool { return o.Service == m.Service })
		switch {
		case at < 0:
			out = append(out, *m)
		case tooSmall(out[at]) && !tooSmall(*m):
			out[at] = *m
		}
	}
	return out
}

func tooSmall(m FoundModel) bool { return m.ContextTokens > 0 && m.ContextTokens < MinContextTokens }

// lookOllama picks the model to offer of those Ollama has. Ollama also passes requests on to models that run in its cloud or on another server, under the same address. It says so itself, in remote_host; a name with cloud in it and an entry without weights are taken for the same.
func lookOllama(ctx context.Context, client *http.Client, root string) *FoundModel {
	var tags struct {
		Models []struct {
			Name        string `json:"name"`
			Size        int64  `json:"size"`
			RemoteModel string `json:"remote_model"`
			RemoteHost  string `json:"remote_host"`
		} `json:"models"`
	}
	if ask(ctx, client, firstAnswer, root+"/api/tags", nil, &tags) != nil {
		return nil
	}
	var names []string
	for _, m := range tags.Models {
		if m.RemoteModel == "" && m.RemoteHost == "" && m.Size >= leastWeights && plainName.MatchString(m.Name) && !strings.Contains(strings.ToLower(m.Name), "cloud") {
			names = append(names, m.Name)
		}
	}
	// A loaded model answers at once, and its real window is known
	var ps struct {
		Models []struct {
			Name          string `json:"name"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	_ = ask(ctx, client, firstAnswer, root+"/api/ps", nil, &ps) //nolint:errcheck // without it no model counts as loaded
	loaded := map[string]int{}
	for _, m := range ps.Models {
		loaded[m.Name] = m.ContextLength
	}
	slices.SortStableFunc(names, func(a, b string) int {
		_, la := loaded[a]
		_, lb := loaded[b]
		switch {
		case la == lb:
			return 0
		case la:
			return -1
		}
		return 1
	})

	var small *FoundModel
	for _, name := range names[:min(len(names), maxShown)] {
		var show struct {
			Parameters           string         `json:"parameters"`
			Capabilities         []string       `json:"capabilities"`
			RemoteModel          string         `json:"remote_model"`
			RemoteHost           string         `json:"remote_host"`
			ServingContextLength int            `json:"serving_context_length"`
			ModelInfo            map[string]any `json:"model_info"`
		}
		if ask(ctx, client, lookupTimeout, root+"/api/show", map[string]string{"model": name}, &show) != nil {
			continue
		}
		if show.RemoteModel != "" || show.RemoteHost != "" || !slices.Contains(show.Capabilities, "completion") || !slices.Contains(show.Capabilities, "tools") {
			continue
		}
		var window ContextLength
		window.read(show.Parameters, show.ModelInfo)
		if window.Max > 0 && window.Max < MinContextTokens {
			continue
		}
		m := FoundModel{Model: name, ContextTokens: window.Tokens, Here: true}
		if show.ServingContextLength > 0 {
			m.ContextTokens = show.ServingContextLength
		}
		if loaded[name] > 0 {
			m.ContextTokens = loaded[name]
		}
		if !tooSmall(m) {
			return &m
		}
		if small == nil {
			small = &m
		}
	}
	return small
}

// lookLMStudio picks the model LM Studio has loaded. LM Studio can lend out models from linked machines as if they were its own and does not say which, so none is said to run here.
func lookLMStudio(ctx context.Context, client *http.Client, root string) *FoundModel {
	var list struct {
		Models []struct {
			Type         string `json:"type"`
			Key          string `json:"key"`
			MaxContext   int    `json:"max_context_length"`
			Capabilities struct {
				Tools bool `json:"trained_for_tool_use"`
			} `json:"capabilities"`
			Loaded []struct {
				ID     string `json:"id"`
				Config struct {
					ContextLength int `json:"context_length"`
				} `json:"config"`
			} `json:"loaded_instances"`
		} `json:"models"`
	}
	if ask(ctx, client, firstAnswer, root+"/api/v1/models", nil, &list) != nil {
		return nil
	}
	var small *FoundModel
	for _, m := range list.Models {
		if m.Type != "llm" || !m.Capabilities.Tools || (m.MaxContext > 0 && m.MaxContext < MinContextTokens) {
			continue
		}
		for _, l := range m.Loaded {
			if !plainName.MatchString(l.ID) || l.Config.ContextLength <= 0 {
				continue
			}
			f := FoundModel{Model: l.ID, ContextTokens: l.Config.ContextLength}
			if !tooSmall(f) {
				return &f
			}
			if small == nil {
				small = &f
			}
		}
	}
	return small
}

// lookLlama picks a model llama.cpp's server has loaded. Its weights are on its own machine, and it gives their size. One that is not loaded is left alone, since asking about it can load it.
func lookLlama(ctx context.Context, client *http.Client, root string) *FoundModel {
	var list llamaModels
	if ask(ctx, client, firstAnswer, root+"/v1/models", nil, &list) != nil {
		return nil
	}
	var small *FoundModel
	asked := 0
	for _, m := range list.Data {
		name := m.ID
		if len(list.Data) == 1 {
			name = llamaName(name)
		}
		if m.OwnedBy != llamaOwner || m.Meta.ContextTokens <= 0 || (m.Meta.Trained > 0 && m.Meta.Trained < MinContextTokens) || m.Meta.Size < leastWeights || !plainName.MatchString(name) {
			continue
		}
		if asked++; asked > maxShown {
			break
		}
		var props struct {
			Can struct {
				Tools bool `json:"supports_tool_calls"`
			} `json:"chat_template_caps"`
		}
		if ask(ctx, client, lookupTimeout, root+"/props?autoload=false&model="+url.QueryEscape(m.ID), nil, &props) != nil || !props.Can.Tools {
			continue
		}
		f := FoundModel{Model: name, ContextTokens: m.Meta.ContextTokens, Here: true}
		if !tooSmall(f) {
			return &f
		}
		if small == nil {
			small = &f
		}
	}
	return small
}

// wholePath is how the name of a model starts that is the whole path of its file, on any system.
var wholePath = regexp.MustCompile(`^(/|\\\\|[A-Za-z]:[/\\])`)

// llamaName is what to call a model that llama.cpp's server names id. One started from a file, without a name, is named by the file's whole path, which tells everyone who sees the model where somebody keeps it. The server holds only that model then and answers to any name.
func llamaName(id string) string {
	if !wholePath.MatchString(id) {
		return id
	}
	id = strings.TrimRight(id, `/\ `)
	return id[strings.LastIndexAny(id, `/\`)+1:]
}

// ask makes one request and reads the JSON it is answered with. A body makes it a POST.
func ask(ctx context.Context, client *http.Client, within time.Duration, address string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	method, sent := http.MethodGet, io.Reader(http.NoBody)
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding the question: %w", err)
		}
		method, sent = http.MethodPost, bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, sent)
	if err != nil {
		return fmt.Errorf("building the request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("asking: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read in full below
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %d", resp.StatusCode)
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4<<20)).Decode(out); err != nil {
		return fmt.Errorf("reading the answer: %w", err)
	}
	return nil
}
