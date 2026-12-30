package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// OfferedModel is a model a service says it has.
type OfferedModel struct {
	ID string
	// ContextTokens is the window the service gives the model, or zero when it does not say.
	ContextTokens int
	// Suggested marks the one to start with: it can use tools, and choosing it for someone is no surprise.
	Suggested bool
}

var (
	// ErrKeyRefused is returned when a service does not list its models without a key it accepts.
	ErrKeyRefused = errors.New("the service refused the API key")
	// ErrNoAnswer is returned when nothing answers at an address.
	ErrNoAnswer = errors.New("nothing answered at the address")
)

const (
	offeredTimeout = 10 * time.Second
	// maxOffered bounds what is passed on of a service's list. The largest routers offer several hundred.
	maxOffered = 1000
	// maxAsked bounds how many models Ollama is asked about one by one.
	maxAsked = 40
)

// OfferedOpenAI lists the models of an OpenAI-compatible API. It also returns the base URL they were found at, since people leave out the /v1 at its end.
func OfferedOpenAI(ctx context.Context, baseURL, key string) ([]OfferedModel, string, error) {
	ctx, cancel := context.WithTimeout(ctx, offeredTimeout)
	defer cancel()
	base := strings.TrimRight(baseURL, "/")
	found, err := listOpenAI(ctx, base, key)
	if err != nil && !strings.HasSuffix(base, "/v1") && !errors.Is(err, ErrNoAnswer) && !errors.Is(err, ErrKeyRefused) {
		if again, errAgain := listOpenAI(ctx, base+"/v1", key); errAgain == nil || errors.Is(errAgain, ErrKeyRefused) {
			found, base, err = again, base+"/v1", errAgain
		}
	}
	if err != nil {
		return nil, "", err
	}
	if ownOpenAI(base) {
		return suggestOpenAI(found), base, nil
	}
	return askEach(ctx, base, found), base, nil
}

func listOpenAI(ctx context.Context, base, key string) ([]OfferedModel, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("building the request: %w", err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := modelHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read in full below
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		// OpenAI says this of a key that is good for other requests
		if raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody)); bytes.Contains(raw, []byte("Missing scopes")) { //nolint:errcheck // a short read still says something
			return nil, errors.New("the API key may not list the models")
		}
		return nil, ErrKeyRefused
	default:
		return nil, fmt.Errorf("the server answered %d", resp.StatusCode)
	}
	var list struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
			// vLLM, OpenRouter and Mistral each say the window in their own way
			MaxModelLen      int `json:"max_model_len"`
			ContextLength    int `json:"context_length"`
			MaxContextLength int `json:"max_context_length"`
			// Capabilities is Mistral's, and has another shape elsewhere
			Capabilities json.RawMessage `json:"capabilities"`
		} `json:"data"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 8<<20)).Decode(&list); err != nil {
		return nil, fmt.Errorf("reading the models: %w", err)
	}
	if list.Data == nil {
		return nil, fmt.Errorf("the answer is not a list of models")
	}
	out := []OfferedModel{}
	for _, m := range list.Data {
		if m.OwnedBy == llamaOwner {
			// The most the model supports, not what llama.cpp's server runs it with
			m.ContextLength = 0
			if len(list.Data) == 1 {
				m.ID = llamaName(m.ID)
			}
		}
		var can struct {
			Chat *bool `json:"completion_chat"`
		}
		if json.Unmarshal(m.Capabilities, &can) == nil && can.Chat != nil && !*can.Chat {
			continue
		}
		if m.ID != "" && len(out) < maxOffered && !noChat.MatchString(m.ID) {
			out = append(out, OfferedModel{ID: m.ID, ContextTokens: max(m.MaxModelLen, m.ContextLength, m.MaxContextLength, 0)})
		}
	}
	return out, nil
}

// askEach asks Ollama what each model can do, leaves out those that hold no conversation, and suggests the first that can use tools, or the only one, that does not run in a cloud, so nobody gets a model that sends data out without having picked it. Any other server does not know the question and keeps its list.
func askEach(ctx context.Context, base string, found []OfferedModel) []OfferedModel {
	root := strings.TrimSuffix(base, "/v1")
	out := make([]OfferedModel, 0, len(found))
	suggested, away := false, false
	for i, m := range found {
		var show struct {
			Capabilities []string `json:"capabilities"`
			RemoteModel  string   `json:"remote_model"`
			RemoteHost   string   `json:"remote_host"`
		}
		body, _ := json.Marshal(map[string]string{"model": m.ID}) //nolint:errcheck // a map of strings always marshals
		if i >= maxAsked || askOllama(ctx, http.MethodPost, root+"/api/show", strings.NewReader(string(body)), &show) != nil {
			if i == 0 {
				found[0].Suggested = len(found) == 1
				return found
			}
			out = append(out, m)
			continue
		}
		if len(show.Capabilities) > 0 && !slices.Contains(show.Capabilities, "completion") {
			continue
		}
		away = show.RemoteModel != "" || show.RemoteHost != "" || strings.Contains(strings.ToLower(m.ID), "cloud")
		if !suggested && !away && slices.Contains(show.Capabilities, "tools") {
			m.Suggested, suggested = true, true
		}
		out = append(out, m)
	}
	// One that is left alone is suggested whatever it can do, but for one that runs elsewhere
	if len(out) == 1 && !away {
		out[0].Suggested = true
	}
	return out
}

// OfferedAnthropic lists the models of the Anthropic API, newest first. All of them can use tools, and the suggestion is the newest of the middle line, so nobody gets the dearest without having picked it.
func OfferedAnthropic(ctx context.Context, baseURL, key string) ([]OfferedModel, error) {
	ctx, cancel := context.WithTimeout(ctx, offeredTimeout)
	defer cancel()
	opts := []option.RequestOption{option.WithoutEnvironmentDefaults(), option.WithHTTPClient(modelHTTPClient()), option.WithMaxRetries(0), option.WithAPIKey(key)}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	client := anthropic.NewClient(opts...)
	page, err := client.Models.List(ctx, anthropic.ModelListParams{Limit: anthropic.Int(maxOffered)})
	var refused *anthropic.Error
	switch {
	case errors.As(err, &refused) && (refused.StatusCode == http.StatusUnauthorized || refused.StatusCode == http.StatusForbidden):
		return nil, ErrKeyRefused
	case err != nil && refused == nil && ctx.Err() == nil:
		return nil, fmt.Errorf("%w: %w", ErrNoAnswer, err)
	case err != nil:
		return nil, fmt.Errorf("listing the models: %w", err)
	}
	out := []OfferedModel{}
	suggested := false
	for i := range page.Data {
		m := &page.Data[i]
		o := OfferedModel{ID: m.ID, ContextTokens: int(m.MaxInputTokens)}
		if !suggested && m.Line == anthropic.ModelLineSonnet && m.Lifecycle != anthropic.ModelInfoLifecycleDeprecated {
			o.Suggested, suggested = true, true
		}
		out = append(out, o)
	}
	return out, nil
}
