package datahub

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// client talks to DataHub's GraphQL API with a personal access token sent as a bearer token. It only ever sends queries: the plugin has no mutation anywhere.
type client struct {
	endpoint string
	token    string
	http     *http.Client
}

func newClient(rawURL, token string, timeout time.Duration, insecure bool) *client {
	transport := http.DefaultTransport
	if insecure {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // G402: the user turned verification off in the config
		transport = t
	}
	return &client{
		endpoint: graphQLEndpoint(rawURL),
		token:    token,
		http:     &http.Client{Timeout: timeout, Transport: transport},
	}
}

// graphQLEndpoint accepts the GraphQL address itself, or a bare host, which gets GMS's /api/graphql.
func graphQLEndpoint(rawURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	u, err := url.Parse(trimmed)
	if err != nil || u.Path != "" {
		return trimmed
	}
	return trimmed + "/api/graphql"
}

// uiBase is the DataHub web address links point at: ui_url when set, otherwise the GraphQL address without its /api path.
func uiBase(rawURL, uiURL string) string {
	if strings.TrimSpace(uiURL) != "" {
		return strings.TrimRight(strings.TrimSpace(uiURL), "/")
	}
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if i := strings.Index(trimmed, "/api/"); i >= 0 {
		return trimmed[:i]
	}
	return trimmed
}

type graphQLRequest struct {
	OperationName string         `json:"operationName"`
	Query         string         `json:"query"`
	Variables     map[string]any `json:"variables,omitempty"`
}

type graphQLError struct {
	Message string `json:"message"`
}

// query runs one named GraphQL operation and decodes its data into out. A response carrying errors fails, even with partial data, because a partly answered page would import entities with fields missing.
func (c *client) query(ctx context.Context, operation, document string, variables map[string]any, out any) error {
	body, err := json.Marshal(graphQLRequest{OperationName: operation, Query: document, Variables: variables})
	if err != nil {
		return fmt.Errorf("encoding %s: %w", operation, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("building %s: %w", operation, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return fmt.Errorf("%s: reading response: %w", operation, err)
	}
	if resp.StatusCode != http.StatusOK {
		return &apiError{Operation: operation, Status: resp.StatusCode, Body: snippet(raw)}
	}

	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []graphQLError  `json:"errors"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("%s: decoding response: %w", operation, err)
	}
	if len(envelope.Errors) > 0 {
		messages := make([]string, 0, len(envelope.Errors))
		for _, e := range envelope.Errors {
			messages = append(messages, e.Message)
		}
		return fmt.Errorf("%s: DataHub answered with errors: %s", operation, strings.Join(messages, "; "))
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return fmt.Errorf("%s: DataHub answered with no data", operation)
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("%s: decoding data: %w", operation, err)
	}
	return nil
}

// apiError is a non-200 answer.
type apiError struct {
	Operation string
	Status    int
	Body      string
}

func (e *apiError) Error() string {
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("%s: DataHub refused the token (HTTP %d): %s", e.Operation, e.Status, e.Body)
	}
	return fmt.Sprintf("%s: DataHub answered HTTP %d: %s", e.Operation, e.Status, e.Body)
}

func snippet(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// scrollPage is one page of scrollAcrossEntities.
type scrollPage[T any] struct {
	ScrollAcrossEntities *struct {
		NextScrollID  *string `json:"nextScrollId"`
		Total         int     `json:"total"`
		SearchResults []struct {
			Entity T `json:"entity"`
		} `json:"searchResults"`
	} `json:"scrollAcrossEntities"`
}

// scrollAll reads every page of one entity type. filters are the facet filters the run's scope sets.
func scrollAll[T any](ctx context.Context, c *client, operation, document, entityType string, filters []facetFilter, pageSize int, extra map[string]any) ([]T, error) {
	var (
		all      []T
		scrollID *string
		seen     = map[string]bool{}
	)
	for {
		input := map[string]any{
			"types": []string{entityType},
			"query": "*",
			"count": pageSize,
		}
		if scrollID != nil {
			input["scrollId"] = *scrollID
		}
		if len(filters) > 0 {
			input["orFilters"] = []map[string]any{{"and": filters}}
		}
		variables := map[string]any{"input": input}
		for k, v := range extra {
			variables[k] = v
		}

		var page scrollPage[T]
		if err := c.query(ctx, operation, document, variables, &page); err != nil {
			return nil, err
		}
		if page.ScrollAcrossEntities == nil {
			return nil, fmt.Errorf("%s: DataHub returned no results object", operation)
		}
		for _, r := range page.ScrollAcrossEntities.SearchResults {
			all = append(all, r.Entity)
		}

		next := page.ScrollAcrossEntities.NextScrollID
		if next == nil || *next == "" || len(page.ScrollAcrossEntities.SearchResults) == 0 {
			return all, nil
		}
		// A server that hands back a scroll id it already gave would loop for ever.
		if seen[*next] {
			return nil, fmt.Errorf("%s: DataHub repeated scroll id %q", operation, *next)
		}
		seen[*next] = true
		scrollID = next
	}
}

// facetFilter is one FacetFilterInput.
type facetFilter struct {
	Field  string   `json:"field"`
	Values []string `json:"values"`
}
