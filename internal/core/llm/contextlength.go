package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MinContextTokens is the context window below which an agent's tool list, history and results stop fitting: replies get cut off or the model forgets its tools.
const MinContextTokens = 32 * 1024

// ContextLength is what could be learned about a model's context window.
type ContextLength struct {
	// Tokens is the window the server runs the model with, or zero when it sets none.
	Tokens int
	// Max is the most the model supports, when known.
	Max int
}

var numCtx = regexp.MustCompile(`(?m)^\s*num_ctx\s+(\d+)`)

// DiscoverContextLength asks the server at baseURL for a model's context window. Only Ollama says, through /api/show; any other server, or none at all, is an error, which callers ignore.
func DiscoverContextLength(ctx context.Context, baseURL, model string) (*ContextLength, error) {
	base := strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/v1")
	if base == "" || model == "" {
		return nil, fmt.Errorf("no base URL or model")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"model": model}) //nolint:errcheck // a map of strings always marshals
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/show", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building the request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking for the model's details: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read in full below
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the server answered %d", resp.StatusCode)
	}
	var show struct {
		Parameters string         `json:"parameters"`
		ModelInfo  map[string]any `json:"model_info"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&show); err != nil {
		return nil, fmt.Errorf("reading the model's details: %w", err)
	}
	out := &ContextLength{}
	if m := numCtx.FindStringSubmatch(show.Parameters); m != nil {
		out.Tokens, _ = strconv.Atoi(m[1]) //nolint:errcheck // digits only
	}
	for k, v := range show.ModelInfo {
		if n, ok := v.(float64); ok && strings.HasSuffix(k, ".context_length") && !strings.Contains(k, "original") {
			out.Max = int(n)
		}
	}
	if out.Tokens == 0 && out.Max == 0 {
		return nil, fmt.Errorf("the server did not say")
	}
	return out, nil
}
