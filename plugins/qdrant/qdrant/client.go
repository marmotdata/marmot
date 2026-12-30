package qdrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	maxRetries       = 3
	userAgent        = "marmot-plugin-qdrant"
)

// readTimeout bounds one read; writes wait as long as the caller's context allows, since building an index or a snapshot can take minutes. Tests shorten it.
var readTimeout = 60 * time.Second

// apiError is a failed Qdrant call. Its message is Qdrant's own, never the request, so the API key cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Qdrant: %d %s", e.Status, http.StatusText(e.Status))
	}
	return fmt.Sprintf("Qdrant: %d %s", e.Status, e.Message)
}

func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

type client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

func newClient(httpClient *http.Client, baseURL, apiKey string) *client {
	// A redirect would carry the api-key header to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, http: httpClient}
}

// envelope is the wrapper of every Qdrant response.
type envelope struct {
	Result json.RawMessage `json:"result"`
	Status json.RawMessage `json:"status"`
}

// do sends one request and decodes the envelope's result into out. A read is retried on a network error, 429 or 5xx; a write is never retried, since it may have been applied.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body any, read bool, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
	}
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	for attempt := 0; ; attempt++ {
		err := c.once(ctx, method, u, payload, read, out)
		if err == nil || !read || attempt >= maxRetries || ctx.Err() != nil || !retryable(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 500 * time.Millisecond):
		}
	}
}

func retryable(err error) bool {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status == http.StatusTooManyRequests || ae.Status >= 500
	}
	// A read that used up its time is not repeated, or a server that never answers would be waited for four times over.
	return !errors.Is(err, context.DeadlineExceeded)
}

func (c *client) once(ctx context.Context, method, u string, payload []byte, read bool, out any) error {
	if read {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, readTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	if c.apiKey != "" {
		req.Header.Set("api-key", c.apiKey)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The URL holds no secret, but the error is reworded so a proxy's message cannot carry one either.
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("calling Qdrant: %w", ue.Err)
		}
		return fmt.Errorf("calling Qdrant: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("reading Qdrant's answer: %w", err)
	}
	if len(data) > maxResponseBytes {
		return fmt.Errorf("Qdrant's answer is larger than %d bytes", maxResponseBytes)
	}
	var env envelope
	decodeErr := json.Unmarshal(data, &env)
	if resp.StatusCode >= 300 {
		return &apiError{Status: resp.StatusCode, Message: errorMessage(env.Status)}
	}
	if decodeErr != nil {
		return fmt.Errorf("decoding Qdrant's answer: %w", decodeErr)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(env.Result, out); err != nil {
		return fmt.Errorf("decoding Qdrant's answer: %w", err)
	}
	return nil
}

// errorMessage takes Qdrant's {"error": "..."} status, cut short and without control characters.
func errorMessage(raw json.RawMessage) string {
	var st struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &st) != nil {
		return ""
	}
	msg := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, st.Error)
	if len(msg) > maxErrorMessage {
		msg = msg[:maxErrorMessage] + "..."
	}
	return msg
}

func collectionPath(name string, rest ...string) string {
	p := "/collections/" + url.PathEscape(name)
	for _, r := range rest {
		p += "/" + url.PathEscape(r)
	}
	return p
}

// collectionInfo is GET /collections/{name}. Counts, segments and statuses drift and are read only by the tools and the trigger.
type collectionInfo struct {
	Status              string                  `json:"status"`
	OptimizerStatus     json.RawMessage         `json:"optimizer_status"`
	PointsCount         *int64                  `json:"points_count"`
	IndexedVectorsCount *int64                  `json:"indexed_vectors_count"`
	SegmentsCount       int64                   `json:"segments_count"`
	Config              collectionConfig        `json:"config"`
	PayloadSchema       map[string]payloadField `json:"payload_schema"`
	CreatedAt           string                  `json:"created_at"`
}

type collectionConfig struct {
	Params       collectionParams `json:"params"`
	HNSW         map[string]any   `json:"hnsw_config"`
	Optimizer    map[string]any   `json:"optimizer_config"`
	Quantization map[string]any   `json:"quantization_config"`
}

type collectionParams struct {
	// Vectors is one unnamed vector's params, or an object of named vectors' params.
	Vectors                json.RawMessage           `json:"vectors"`
	SparseVectors          map[string]map[string]any `json:"sparse_vectors"`
	ShardNumber            *int64                    `json:"shard_number"`
	ShardingMethod         string                    `json:"sharding_method"`
	ReplicationFactor      *int64                    `json:"replication_factor"`
	WriteConsistencyFactor *int64                    `json:"write_consistency_factor"`
	OnDiskPayload          *bool                     `json:"on_disk_payload"`
}

// payloadField is one indexed payload field. Its points count drifts and is left out of discovery.
type payloadField struct {
	DataType string         `json:"data_type"`
	Params   map[string]any `json:"params"`
	Points   *int64         `json:"points"`
}

type namedCollection struct {
	Name string `json:"name"`
}

type alias struct {
	AliasName      string `json:"alias_name"`
	CollectionName string `json:"collection_name"`
}

type snapshot struct {
	Name         string `json:"name"`
	CreationTime string `json:"creation_time"`
	Size         int64  `json:"size"`
}

type point struct {
	ID      any            `json:"id"`
	Payload map[string]any `json:"payload"`
}

func (c *client) listCollections(ctx context.Context) ([]string, error) {
	var out struct {
		Collections []namedCollection `json:"collections"`
	}
	if err := c.do(ctx, http.MethodGet, "/collections", nil, nil, true, &out); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out.Collections))
	for _, col := range out.Collections {
		names = append(names, col.Name)
	}
	return names, nil
}

func (c *client) getCollection(ctx context.Context, name string) (*collectionInfo, error) {
	var out collectionInfo
	if err := c.do(ctx, http.MethodGet, collectionPath(name), nil, nil, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) listAliases(ctx context.Context) ([]alias, error) {
	var out struct {
		Aliases []alias `json:"aliases"`
	}
	if err := c.do(ctx, http.MethodGet, "/aliases", nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out.Aliases, nil
}

func (c *client) listSnapshots(ctx context.Context, collection string) ([]snapshot, error) {
	var out []snapshot
	if err := c.do(ctx, http.MethodGet, collectionPath(collection, "snapshots"), nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *client) scroll(ctx context.Context, collection string, limit int) ([]point, error) {
	var out struct {
		Points []point `json:"points"`
	}
	body := map[string]any{"limit": limit, "with_payload": true, "with_vector": false}
	if err := c.do(ctx, http.MethodPost, collectionPath(collection, "points", "scroll"), nil, body, true, &out); err != nil {
		return nil, err
	}
	return out.Points, nil
}

func (c *client) count(ctx context.Context, collection string, filter map[string]any, exact bool) (int64, error) {
	var out struct {
		Count int64 `json:"count"`
	}
	body := map[string]any{"exact": exact}
	if filter != nil {
		body["filter"] = filter
	}
	if err := c.do(ctx, http.MethodPost, collectionPath(collection, "points", "count"), nil, body, true, &out); err != nil {
		return 0, err
	}
	return out.Count, nil
}

var waitQuery = url.Values{"wait": []string{"true"}}

func (c *client) createSnapshot(ctx context.Context, collection string) (*snapshot, error) {
	var out snapshot
	if err := c.do(ctx, http.MethodPost, collectionPath(collection, "snapshots"), waitQuery, nil, false, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// switchAlias moves an alias in one atomic request, so readers never see it missing.
func (c *client) switchAlias(ctx context.Context, aliasName, collection string) error {
	body := map[string]any{"actions": []any{
		map[string]any{"delete_alias": map[string]any{"alias_name": aliasName}},
		map[string]any{"create_alias": map[string]any{"alias_name": aliasName, "collection_name": collection}},
	}}
	return c.do(ctx, http.MethodPost, "/collections/aliases", nil, body, false, nil)
}

func (c *client) createPayloadIndex(ctx context.Context, collection, field, fieldType string) error {
	body := map[string]any{"field_name": field, "field_schema": fieldType}
	return c.do(ctx, http.MethodPut, collectionPath(collection, "index"), waitQuery, body, false, nil)
}

func (c *client) deletePayloadIndex(ctx context.Context, collection, field string) error {
	return c.do(ctx, http.MethodDelete, collectionPath(collection, "index", field), waitQuery, nil, false, nil)
}
