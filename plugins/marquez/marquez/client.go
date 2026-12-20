package marquez

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 3
	userAgent        = "marmot-plugin-marquez"
)

// apiError is a failed Marquez call. Its message is Marquez's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Marquez: %d %s", e.Status, e.Message)
}

type client struct {
	baseURL string
	token   string
	http    *http.Client
	sleep   func(context.Context, time.Duration) error
}

// newClient talks to the Marquez API under baseURL, which may be given with or without its /api/v1 suffix.
func newClient(httpClient *http.Client, baseURL, token string) *client {
	httpClient.Timeout = requestTimeout
	// A redirect would carry the bearer token to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	base = strings.TrimSuffix(base, "/api/v1")
	return &client{
		baseURL: base,
		token:   token,
		http:    httpClient,
		sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

// get reads one API path, made of escaped segments, into out. Failed connections, 429s and 5xx answers are retried.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	u := c.baseURL + "/api/v1" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return fmt.Errorf("building request: %w", err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt < maxRetries {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("calling Marquez: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("reading Marquez response: %w", readErr)
		}
		if len(raw) > maxResponseBytes {
			return fmt.Errorf("Marquez response is larger than %d bytes", maxResponseBytes)
		}
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < maxRetries {
			if err := c.sleep(ctx, backoff(attempt)); err != nil {
				return err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &apiError{Status: resp.StatusCode, Message: errorMessage(resp, raw)}
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decoding Marquez response from %s: %w", path, err)
		}
		return nil
	}
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// errorMessage is Marquez's own message for a failed call, cut short, or the status text when the body has none.
func errorMessage(resp *http.Response, raw []byte) string {
	var body struct {
		Message string `json:"message"`
	}
	msg := ""
	if json.Unmarshal(raw, &body) == nil {
		msg = body.Message
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	if len(msg) > maxErrorMessage {
		msg = msg[:maxErrorMessage]
	}
	return msg
}

// seg escapes one path segment: namespaces such as postgres://db:5432 hold slashes.
func seg(s string) string { return url.PathEscape(s) }

// page lists one collection in pages of limit items until a short page.
func page[T any](ctx context.Context, c *client, path string, limit int, pick func(raw json.RawMessage) ([]T, error)) ([]T, error) {
	var all []T
	for offset := 0; ; offset += limit {
		var raw json.RawMessage
		q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
		if err := c.get(ctx, path, q, &raw); err != nil {
			return nil, err
		}
		items, err := pick(raw)
		if err != nil {
			return nil, fmt.Errorf("decoding Marquez response from %s: %w", path, err)
		}
		all = append(all, items...)
		if len(items) < limit {
			return all, nil
		}
	}
}

func field[T any](key string) func(json.RawMessage) ([]T, error) {
	return func(raw json.RawMessage) ([]T, error) {
		var body map[string]json.RawMessage
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, err
		}
		var items []T
		if v, ok := body[key]; ok {
			if err := json.Unmarshal(v, &items); err != nil {
				return nil, err
			}
		}
		return items, nil
	}
}

// namespace is a Marquez namespace.
type namespace struct {
	Name        string  `json:"name"`
	OwnerName   string  `json:"ownerName"`
	Description *string `json:"description"`
	IsHidden    bool    `json:"isHidden"`
}

type nodeID struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type datasetField struct {
	Name        string   `json:"name"`
	Type        *string  `json:"type"`
	Tags        []string `json:"tags"`
	Description *string  `json:"description"`
}

// dataset is a Marquez dataset at its current version.
type dataset struct {
	Type         string                 `json:"type"`
	Name         string                 `json:"name"`
	PhysicalName string                 `json:"physicalName"`
	Namespace    string                 `json:"namespace"`
	SourceName   string                 `json:"sourceName"`
	Fields       []datasetField         `json:"fields"`
	Tags         []string               `json:"tags"`
	Description  *string                `json:"description"`
	Facets       map[string]interface{} `json:"facets"`
	Deleted      bool                   `json:"deleted"`
}

// run is a Marquez run.
type run struct {
	ID                    string                 `json:"id"`
	CreatedAt             string                 `json:"createdAt"`
	State                 string                 `json:"state"`
	StartedAt             *string                `json:"startedAt"`
	EndedAt               *string                `json:"endedAt"`
	DurationMs            *int64                 `json:"durationMs"`
	InputDatasetVersions  []datasetVersionRef    `json:"inputDatasetVersions"`
	OutputDatasetVersions []datasetVersionRef    `json:"outputDatasetVersions"`
	Facets                map[string]interface{} `json:"facets"`
}

type datasetVersionRef struct {
	DatasetVersionID struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Version   string `json:"version"`
	} `json:"datasetVersionId"`
}

// job is a Marquez job at its current version.
type job struct {
	Type          string                 `json:"type"`
	Name          string                 `json:"name"`
	SimpleName    string                 `json:"simpleName"`
	ParentJobName *string                `json:"parentJobName"`
	Namespace     string                 `json:"namespace"`
	Inputs        []nodeID               `json:"inputs"`
	Outputs       []nodeID               `json:"outputs"`
	Location      *string                `json:"location"`
	Description   *string                `json:"description"`
	LatestRun     *run                   `json:"latestRun"`
	Facets        map[string]interface{} `json:"facets"`
	Tags          []string               `json:"tags"`
}

// datasetVersion is one version of a dataset.
type datasetVersion struct {
	Version        string         `json:"version"`
	CreatedAt      string         `json:"createdAt"`
	Fields         []datasetField `json:"fields"`
	LifecycleState string         `json:"lifecycleState"`
	CreatedByRun   *run           `json:"createdByRun"`
}

func (c *client) listNamespaces(ctx context.Context, limit int) ([]namespace, error) {
	return page(ctx, c, "/namespaces", limit, field[namespace]("namespaces"))
}

func (c *client) listDatasets(ctx context.Context, ns string, limit int) ([]dataset, error) {
	return page(ctx, c, "/namespaces/"+seg(ns)+"/datasets", limit, field[dataset]("datasets"))
}

func (c *client) listJobs(ctx context.Context, ns string, limit int) ([]job, error) {
	return page(ctx, c, "/namespaces/"+seg(ns)+"/jobs", limit, field[job]("jobs"))
}

func (c *client) listRuns(ctx context.Context, ns, jobName string, limit int) ([]run, error) {
	var out struct {
		Runs []run `json:"runs"`
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if err := c.get(ctx, "/namespaces/"+seg(ns)+"/jobs/"+seg(jobName)+"/runs", q, &out); err != nil {
		return nil, err
	}
	return out.Runs, nil
}

func (c *client) listVersions(ctx context.Context, ns, datasetName string, limit int) ([]datasetVersion, error) {
	var out struct {
		Versions []datasetVersion `json:"versions"`
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if err := c.get(ctx, "/namespaces/"+seg(ns)+"/datasets/"+seg(datasetName)+"/versions", q, &out); err != nil {
		return nil, err
	}
	return out.Versions, nil
}
