package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MinContextTokens is the context window below which an agent's tool list, history and results stop fitting: replies get cut off or the model forgets its tools.
const MinContextTokens = 32 * 1024

// ContextLength is what could be learned about a model's context window.
type ContextLength struct {
	// Tokens is the window the server runs the model with, or zero when it does not say.
	Tokens int
	// Max is the most the model supports, when known.
	Max int
	// Service is the program that said so, Ollama or llama.cpp, for telling how to raise the window. ContextNote leaves it out when nothing would.
	Service string
}

var numCtx = regexp.MustCompile(`(?m)^\s*num_ctx\s+(\d+)`)

// DiscoverContextLength asks the server at baseURL for a model's context window. Ollama says, through /api/ps for a model it has loaded, which is the size it really runs with whatever set it, and through /api/show for the num_ctx the model sets and the most it supports. llama.cpp's server says in its list of models, for which alone key is sent. Any other server, or none at all, is an error.
func DiscoverContextLength(ctx context.Context, baseURL, key, model string) (*ContextLength, error) {
	base := strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/v1")
	if base == "" || model == "" {
		return nil, fmt.Errorf("no base URL or model")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := &ContextLength{}
	loaded, psErr := loadedContextLength(ctx, base, model)
	showErr := out.fromShow(ctx, base, model)
	if loaded > 0 {
		out.Tokens = loaded
	}
	if out.Tokens > 0 || out.Max > 0 {
		out.Service = serviceOllama
		return out, nil
	}
	tokens, trained, listErr := llamaContextLength(ctx, base, key, model)
	if listErr != nil {
		return nil, fmt.Errorf("the server did not say: %w", errors.Join(psErr, showErr, listErr))
	}
	out.Tokens, out.Max, out.Service = tokens, trained, serviceLlama
	return out, nil
}

// ContextNote is what a test of a model says of the context window its server runs it with, next to the size entered for it: warning when the server's is smaller, and unchecked when the server did not say. served is the server's, or empty.
func ContextNote(ctx context.Context, baseURL, key, model string, entered int) (served ContextLength, warning, unchecked string) {
	cl, err := DiscoverContextLength(ctx, baseURL, key, model)
	switch {
	case err != nil || cl.Tokens <= 0:
		return ContextLength{}, "", fmt.Sprintf("Marmot could not check the size of the server's context window, so make sure that it is at least the %d tokens entered here.", entered)
	case cl.Tokens < entered:
		raise, want := "Raise num_ctx in Ollama", entered
		if cl.Max > 0 {
			want = min(want, cl.Max)
		}
		switch {
		case want < MinContextTokens || cl.Tokens >= want:
			raise, cl.Service = "The model supports no more, so use another", ""
		case cl.Service == serviceLlama:
			raise = fmt.Sprintf("Start llama-server with -c %d, times -np if you set it,", want)
		}
		return *cl, fmt.Sprintf("The server runs this model with a %d-token context window, smaller than the %d set here, so long conversations will be cut off. %s or lower the number here.", cl.Tokens, entered, raise), ""
	}
	return *cl, "", ""
}

// llamaModels is the list llama.cpp's server gives of its models. Other servers list theirs at the same path, so each entry counts only when it says whose it is.
type llamaModels struct {
	Data []struct {
		ID      string   `json:"id"`
		Aliases []string `json:"aliases"`
		OwnedBy string   `json:"owned_by"`
		// Meta is there for a model that is loaded
		Meta struct {
			// ContextTokens is the window one conversation gets, however many the server holds at once
			ContextTokens int `json:"n_ctx"`
			// Trained is the most the model supports. The server gives it no more, whatever it is told
			Trained int   `json:"n_ctx_train"`
			Size    int64 `json:"size"`
		} `json:"meta"`
	} `json:"data"`
}

// llamaOwner is what llama.cpp's server says owns each of its models.
const llamaOwner = "llamacpp"

// llamaContextLength is the context window llama.cpp's server runs a model with, or zero when it is not loaded, and the most the model supports. Any other server is an error. One with one model answers with it whatever name is asked for.
func llamaContextLength(ctx context.Context, base, key, model string) (tokens, trained int, err error) {
	var list llamaModels
	if err := askServer(ctx, key, http.MethodGet, base+"/v1/models", http.NoBody, &list); err != nil {
		return 0, 0, err
	}
	for _, m := range list.Data {
		if m.OwnedBy == llamaOwner && (len(list.Data) == 1 || m.ID == model || slices.Contains(m.Aliases, model)) {
			return m.Meta.ContextTokens, m.Meta.Trained, nil
		}
	}
	return 0, 0, errors.New("the list is not one of llama.cpp's server with this model")
}

// loadedContextLength is the context window Ollama has a model loaded with, or zero when it is not loaded. Ollama lists a model by its full name, which adds the tag latest to one given without a tag.
func loadedContextLength(ctx context.Context, base, model string) (int, error) {
	var ps struct {
		Models []struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	if err := askOllama(ctx, http.MethodGet, base+"/api/ps", http.NoBody, &ps); err != nil {
		return 0, err
	}
	full := model
	if !strings.Contains(model[strings.LastIndex(model, "/")+1:], ":") {
		full += ":latest"
	}
	for _, m := range ps.Models {
		if strings.EqualFold(m.Name, full) || strings.EqualFold(m.Model, full) {
			return m.ContextLength, nil
		}
	}
	return 0, nil
}

// fromShow reads what Ollama says of a model whether or not it is loaded.
func (c *ContextLength) fromShow(ctx context.Context, base, model string) error {
	body, _ := json.Marshal(map[string]string{"model": model}) //nolint:errcheck // a map of strings always marshals
	var show struct {
		Parameters string         `json:"parameters"`
		ModelInfo  map[string]any `json:"model_info"`
	}
	if err := askOllama(ctx, http.MethodPost, base+"/api/show", bytes.NewReader(body), &show); err != nil {
		return err
	}
	c.read(show.Parameters, show.ModelInfo)
	return nil
}

// read takes the window from a model's parameters and details as Ollama gives them.
func (c *ContextLength) read(parameters string, info map[string]any) {
	if m := numCtx.FindStringSubmatch(parameters); m != nil {
		c.Tokens, _ = strconv.Atoi(m[1]) //nolint:errcheck // digits only
	}
	for k, v := range info {
		if n, ok := v.(float64); ok && strings.HasSuffix(k, ".context_length") && !strings.Contains(k, "original") {
			c.Max = int(n)
		}
	}
}

// KeyFor is the API key m's requests carry, or empty when they go to any address but baseURL.
func KeyFor(m ChatModel, baseURL string) string {
	o, ok := m.(*openAIModel)
	if !ok || strings.TrimRight(strings.TrimSpace(o.cfg.BaseURL), "/") != strings.TrimRight(baseURL, "/") {
		return ""
	}
	return o.cfg.APIKey
}

// askOllama makes one request of Ollama's own API, which takes no key, and reads its answer into out.
func askOllama(ctx context.Context, method, url string, body io.Reader, out any) error {
	return askServer(ctx, "", method, url, body, out)
}

// askServer makes one request for a model's details and reads its answer into out.
func askServer(ctx context.Context, key, method, url string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return fmt.Errorf("building the request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := modelHTTPClient().Do(req)
	if err != nil {
		return fmt.Errorf("asking for the model's details: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read in full below
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %d", resp.StatusCode)
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(out); err != nil {
		return fmt.Errorf("reading the model's details: %w", err)
	}
	return nil
}
