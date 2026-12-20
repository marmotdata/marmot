package dataform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/oauth2"
)

const (
	// defaultDataformURL and defaultLineageURL are Google's endpoints. There is no setting to change them, so a token is only ever sent to Google; tests reach a fake through the proxy or a Source field.
	defaultDataformURL = "https://dataform.googleapis.com"
	defaultLineageURL  = "https://datalineage.googleapis.com"

	// cloudPlatformReadOnly is enough for discovery and the read tools; the write tools need cloud-platform.
	cloudPlatformReadOnly = "https://www.googleapis.com/auth/cloud-platform.read-only"
	cloudPlatform         = "https://www.googleapis.com/auth/cloud-platform"

	pageSize         = 100
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	userAgent        = "marmot-plugin-dataform"
)

// apiError is a failed Google call. Its message is Google's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Google API: %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("Google API: %d %s", e.Status, e.Message)
}

// client calls one Google REST API with a bearer token.
type client struct {
	baseURL string
	http    *http.Client
}

// newHTTPClient returns an HTTP client that adds a token for scope to each request, built from the configured credentials. A test token source replaces them.
func (s *Source) newHTTPClient(ctx context.Context, config *Config, scope string) (*http.Client, error) {
	base := pluginsdk.HTTPClient(ctx)
	// The token requests leave the same way as every other request, through the host's route or the proxy.
	tokenCtx := context.WithValue(ctx, oauth2.HTTPClient, pluginsdk.HTTPClient(ctx))
	var ts oauth2.TokenSource
	if s.tokenSource != nil {
		ts = s.tokenSource
	} else {
		var err error
		ts, err = config.GCPConfig.TokenSource(tokenCtx, scope)
		if err != nil {
			return nil, fmt.Errorf("loading Google credentials: %w", err)
		}
	}
	httpClient := &http.Client{
		Transport: &oauth2.Transport{Source: oauth2.ReuseTokenSource(nil, ts), Base: base.Transport},
		Timeout:   requestTimeout,
		// A redirect would carry the bearer token to wherever it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return httpClient, nil
}

func newClient(httpClient *http.Client, baseURL string) *client {
	return &client{baseURL: strings.TrimRight(baseURL, "/"), http: httpClient}
}

// do sends one request and decodes a JSON answer into out, when out is not nil.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	u := c.baseURL + "/v1/" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("reading the answer to %s %s: %w", method, path, err)
	}
	if len(data) > maxResponseBytes {
		return fmt.Errorf("the answer to %s %s is larger than %d bytes", method, path, maxResponseBytes)
	}
	if resp.StatusCode/100 != 2 {
		return decodeError(resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding the answer to %s %s: %w", method, path, err)
	}
	return nil
}

func decodeError(status int, data []byte) error {
	var envelope struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	ae := &apiError{Status: status}
	if json.Unmarshal(data, &envelope) == nil && envelope.Error.Message != "" {
		ae.Code = envelope.Error.Status
		ae.Message = envelope.Error.Message
	} else {
		ae.Message = http.StatusText(status)
	}
	if len(ae.Message) > maxErrorMessage {
		ae.Message = ae.Message[:maxErrorMessage] + "..."
	}
	return ae
}

// list follows nextPageToken through every page of a GET list call, handing each page to add, and stops after maxPages when it is above zero.
func list[T any](ctx context.Context, c *client, path string, query url.Values, maxPages int, add func(*T) string) error {
	token := ""
	for page := 0; maxPages <= 0 || page < maxPages; page++ {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("pageSize", strconv.Itoa(pageSize))
		if token != "" {
			q.Set("pageToken", token)
		}
		var out T
		if err := c.do(ctx, http.MethodGet, path, q, nil, &out); err != nil {
			return err
		}
		token = add(&out)
		if token == "" {
			return nil
		}
	}
	return nil
}

// Dataform v1 resources, as the API's discovery document describes them. Only the fields the plugin reads are declared.

type target struct {
	Database string `json:"database,omitempty"`
	Schema   string `json:"schema,omitempty"`
	Name     string `json:"name,omitempty"`
}

func (t target) String() string { return t.Database + "." + t.Schema + "." + t.Name }

type columnDescriptor struct {
	Path        []string `json:"path"`
	Description string   `json:"description"`
}

type relationDescriptor struct {
	Description string             `json:"description"`
	Columns     []columnDescriptor `json:"columns"`
}

type relation struct {
	DependencyTargets      []target            `json:"dependencyTargets"`
	Disabled               bool                `json:"disabled"`
	Tags                   []string            `json:"tags"`
	RelationDescriptor     *relationDescriptor `json:"relationDescriptor"`
	RelationType           string              `json:"relationType"`
	PartitionExpression    string              `json:"partitionExpression"`
	ClusterExpressions     []string            `json:"clusterExpressions"`
	TableFormat            string              `json:"tableFormat"`
	IncrementalTableConfig *struct {
		UniqueKeyParts  []string `json:"uniqueKeyParts"`
		RefreshDisabled bool     `json:"refreshDisabled"`
	} `json:"incrementalTableConfig"`
}

type assertion struct {
	DependencyTargets  []target            `json:"dependencyTargets"`
	Disabled           bool                `json:"disabled"`
	Tags               []string            `json:"tags"`
	ParentAction       *target             `json:"parentAction"`
	RelationDescriptor *relationDescriptor `json:"relationDescriptor"`
}

type operations struct {
	DependencyTargets  []target            `json:"dependencyTargets"`
	Disabled           bool                `json:"disabled"`
	Tags               []string            `json:"tags"`
	HasOutput          bool                `json:"hasOutput"`
	RelationDescriptor *relationDescriptor `json:"relationDescriptor"`
}

type declaration struct {
	RelationDescriptor *relationDescriptor `json:"relationDescriptor"`
}

type action struct {
	Target      target       `json:"target"`
	FilePath    string       `json:"filePath"`
	Relation    *relation    `json:"relation"`
	Assertion   *assertion   `json:"assertion"`
	Operations  *operations  `json:"operations"`
	Declaration *declaration `json:"declaration"`
}

type repository struct {
	Name              string            `json:"name"`
	DisplayName       string            `json:"displayName"`
	CreateTime        string            `json:"createTime"`
	ServiceAccount    string            `json:"serviceAccount"`
	Labels            map[string]string `json:"labels"`
	GitRemoteSettings *struct {
		URL           string `json:"url"`
		DefaultBranch string `json:"defaultBranch"`
	} `json:"gitRemoteSettings"`
}

type releaseConfig struct {
	Name                     string `json:"name"`
	GitCommitish             string `json:"gitCommitish"`
	CronSchedule             string `json:"cronSchedule"`
	TimeZone                 string `json:"timeZone"`
	Disabled                 bool   `json:"disabled"`
	ReleaseCompilationResult string `json:"releaseCompilationResult"`
}

type invocationConfig struct {
	IncludedTargets                      []target `json:"includedTargets,omitempty"`
	IncludedTags                         []string `json:"includedTags,omitempty"`
	TransitiveDependenciesIncluded       bool     `json:"transitiveDependenciesIncluded,omitempty"`
	TransitiveDependentsIncluded         bool     `json:"transitiveDependentsIncluded,omitempty"`
	FullyRefreshIncrementalTablesEnabled bool     `json:"fullyRefreshIncrementalTablesEnabled,omitempty"`
	ServiceAccount                       string   `json:"serviceAccount,omitempty"`
}

type workflowConfig struct {
	Name             string            `json:"name"`
	ReleaseConfig    string            `json:"releaseConfig"`
	InvocationConfig *invocationConfig `json:"invocationConfig"`
	CronSchedule     string            `json:"cronSchedule"`
	TimeZone         string            `json:"timeZone"`
	Disabled         bool              `json:"disabled"`
	CreateTime       string            `json:"createTime"`
}

type compilationResult struct {
	Name                 string `json:"name"`
	Workspace            string `json:"workspace"`
	ReleaseConfig        string `json:"releaseConfig"`
	GitCommitish         string `json:"gitCommitish"`
	ResolvedGitCommitSha string `json:"resolvedGitCommitSha"`
	CreateTime           string `json:"createTime"`
	CompilationErrors    []struct {
		Message string `json:"message"`
	} `json:"compilationErrors"`
}

type interval struct {
	StartTime string `json:"startTime,omitempty"`
	EndTime   string `json:"endTime,omitempty"`
}

type workflowInvocation struct {
	Name                      string            `json:"name,omitempty"`
	CompilationResult         string            `json:"compilationResult,omitempty"`
	WorkflowConfig            string            `json:"workflowConfig,omitempty"`
	InvocationConfig          *invocationConfig `json:"invocationConfig,omitempty"`
	State                     string            `json:"state,omitempty"`
	InvocationTiming          *interval         `json:"invocationTiming,omitempty"`
	ResolvedCompilationResult string            `json:"resolvedCompilationResult,omitempty"`
}

func (w workflowInvocation) startTime() string {
	if w.InvocationTiming == nil {
		return ""
	}
	return w.InvocationTiming.StartTime
}

func (w workflowInvocation) endTime() string {
	if w.InvocationTiming == nil {
		return ""
	}
	return w.InvocationTiming.EndTime
}

type invocationAction struct {
	Target           target    `json:"target"`
	State            string    `json:"state"`
	FailureReason    string    `json:"failureReason"`
	InvocationTiming *interval `json:"invocationTiming"`
	BigqueryAction   *struct {
		JobID string `json:"jobId"`
	} `json:"bigqueryAction"`
}

// dataformClient is the Dataform API for one project and location.
type dataformClient struct {
	*client
	project  string
	location string
}

func (d *dataformClient) parent() string {
	return "projects/" + d.project + "/locations/" + d.location
}

func (d *dataformClient) repoName(id string) string {
	return d.parent() + "/repositories/" + id
}

func (d *dataformClient) listRepositories(ctx context.Context) ([]repository, error) {
	var out []repository
	err := list(ctx, d.client, d.parent()+"/repositories", nil, 0, func(p *struct {
		Repositories  []repository `json:"repositories"`
		NextPageToken string       `json:"nextPageToken"`
	}) string {
		out = append(out, p.Repositories...)
		return p.NextPageToken
	})
	return out, err
}

func (d *dataformClient) listReleaseConfigs(ctx context.Context, repo string) ([]releaseConfig, error) {
	var out []releaseConfig
	err := list(ctx, d.client, repo+"/releaseConfigs", nil, 0, func(p *struct {
		ReleaseConfigs []releaseConfig `json:"releaseConfigs"`
		NextPageToken  string          `json:"nextPageToken"`
	}) string {
		out = append(out, p.ReleaseConfigs...)
		return p.NextPageToken
	})
	return out, err
}

func (d *dataformClient) listWorkflowConfigs(ctx context.Context, repo string) ([]workflowConfig, error) {
	var out []workflowConfig
	err := list(ctx, d.client, repo+"/workflowConfigs", nil, 0, func(p *struct {
		WorkflowConfigs []workflowConfig `json:"workflowConfigs"`
		NextPageToken   string           `json:"nextPageToken"`
	}) string {
		out = append(out, p.WorkflowConfigs...)
		return p.NextPageToken
	})
	return out, err
}

// latestCompilationResults returns the newest compilation results of a repository, newest first: one page, which is all the fallback for a repository without a release looks at.
func (d *dataformClient) latestCompilationResults(ctx context.Context, repo string) ([]compilationResult, error) {
	var out []compilationResult
	err := list(ctx, d.client, repo+"/compilationResults", url.Values{"orderBy": {"create_time desc"}}, 1, func(p *struct {
		CompilationResults []compilationResult `json:"compilationResults"`
		NextPageToken      string              `json:"nextPageToken"`
	}) string {
		out = append(out, p.CompilationResults...)
		return p.NextPageToken
	})
	return out, err
}

func (d *dataformClient) compilationActions(ctx context.Context, name string) ([]action, error) {
	var out []action
	err := list(ctx, d.client, name+":query", nil, 0, func(p *struct {
		CompilationResultActions []action `json:"compilationResultActions"`
		NextPageToken            string   `json:"nextPageToken"`
	}) string {
		out = append(out, p.CompilationResultActions...)
		return p.NextPageToken
	})
	return out, err
}

func (d *dataformClient) getWorkflowConfig(ctx context.Context, name string) (*workflowConfig, error) {
	var out workflowConfig
	if err := d.do(ctx, http.MethodGet, name, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (d *dataformClient) getReleaseConfig(ctx context.Context, name string) (*releaseConfig, error) {
	var out releaseConfig
	if err := d.do(ctx, http.MethodGet, name, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (d *dataformClient) getInvocation(ctx context.Context, name string) (*workflowInvocation, error) {
	var out workflowInvocation
	if err := d.do(ctx, http.MethodGet, name, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// maxInvocationPages bounds how many invocations a tool or a poll reads from one repository.
const maxInvocationPages = 10

// listInvocations returns a repository's workflow invocations, up to maxInvocationPages pages. Dataform documents no filter fields, so callers filter what comes back.
func (d *dataformClient) listInvocations(ctx context.Context, repo string) ([]workflowInvocation, error) {
	var out []workflowInvocation
	err := list(ctx, d.client, repo+"/workflowInvocations", nil, maxInvocationPages, func(p *struct {
		WorkflowInvocations []workflowInvocation `json:"workflowInvocations"`
		NextPageToken       string               `json:"nextPageToken"`
	}) string {
		out = append(out, p.WorkflowInvocations...)
		return p.NextPageToken
	})
	return out, err
}

// maxActionPages bounds how many actions of one invocation a tool reads.
const maxActionPages = 10

func (d *dataformClient) invocationActions(ctx context.Context, name string) ([]invocationAction, bool, error) {
	var out []invocationAction
	more := false
	err := list(ctx, d.client, name+":query", nil, maxActionPages, func(p *struct {
		WorkflowInvocationActions []invocationAction `json:"workflowInvocationActions"`
		NextPageToken             string             `json:"nextPageToken"`
	}) string {
		out = append(out, p.WorkflowInvocationActions...)
		more = p.NextPageToken != ""
		return p.NextPageToken
	})
	return out, more, err
}

func (d *dataformClient) createInvocation(ctx context.Context, repo string, inv workflowInvocation) (*workflowInvocation, error) {
	var out workflowInvocation
	if err := d.do(ctx, http.MethodPost, repo+"/workflowInvocations", nil, inv, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (d *dataformClient) cancelInvocation(ctx context.Context, name string) error {
	return d.do(ctx, http.MethodPost, name+":cancel", nil, map[string]any{}, nil)
}

// lastSegment is the ID at the end of a resource name.
func lastSegment(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}
