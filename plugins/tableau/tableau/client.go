package tableau

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// maxResponseBytes bounds every response body the plugin reads, so a misbehaving server cannot exhaust memory.
const maxResponseBytes = 64 << 20

// connectedAppScopes are the scopes the connected app JWT asks for: reading content and metadata, and the writes the tools make.
var connectedAppScopes = []string{
	"tableau:content:read",
	"tableau:tasks:read",
	"tableau:jobs:read",
	"tableau:jobs:update",
	"tableau:tasks:run",
	"tableau:datasources:refresh",
	"tableau:workbooks:refresh",
	"tableau:tags:update",
}

// client talks to one Tableau site through the REST API and the Metadata API, with the session token a sign-in returned.
type client struct {
	baseURL    string
	apiVersion string
	http       *http.Client
	userAgent  string

	token  string
	siteID string
	userID string
}

func newClient(cfg *Config, timeout time.Duration) *client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if !cfg.VerifySSL {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the user turned verification off for a self-signed Tableau Server
	}
	return &client{
		baseURL:    cfg.ServerURL,
		apiVersion: cfg.APIVersion,
		http:       &http.Client{Timeout: timeout, Transport: transport},
		userAgent:  "marmot-plugin-tableau",
	}
}

// withOrigin stamps a tool's task run on the User-Agent of every request the client makes, the one place Tableau records about a REST call, so a change in Tableau's logs can be traced to the run that made it.
func (c *client) withOrigin(origin string) {
	if origin != "" {
		c.userAgent = "marmot-plugin-tableau (" + origin + ")"
	}
}

// apiError is a Tableau REST error, with the code and summary Tableau reports and never the request body.
type apiError struct {
	Status  int
	Code    string
	Summary string
	Detail  string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("tableau returned %d", e.Status)
	if e.Code != "" {
		msg += " (" + e.Code + ")"
	}
	if e.Summary != "" {
		msg += ": " + e.Summary
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

func asAPIError(err error) (*apiError, bool) {
	var ae *apiError
	ok := errors.As(err, &ae)
	return ae, ok
}

func (c *client) restURL(path string) string {
	return c.baseURL + "/api/" + c.apiVersion + path
}

func (c *client) sitePath(path string) string {
	return "/sites/" + url.PathEscape(c.siteID) + path
}

// do sends a request and decodes a JSON answer into out when out is not nil.
func (c *client) do(ctx context.Context, method, fullURL string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("X-Tableau-Auth", c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, redactPath(fullURL), err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		ae := &apiError{Status: resp.StatusCode}
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Summary string `json:"summary"`
				Detail  string `json:"detail"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &envelope) == nil {
			ae.Code, ae.Summary, ae.Detail = envelope.Error.Code, envelope.Error.Summary, envelope.Error.Detail
		}
		return fmt.Errorf("%s %s: %w", method, redactPath(fullURL), ae)
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding %s response: %w", redactPath(fullURL), err)
	}
	return nil
}

// redactPath keeps a URL's path for an error message and drops its query, which never carries secrets here but may be long.
func redactPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "request"
	}
	return u.Path
}

type signInSite struct {
	ContentURL string `json:"contentUrl"`
}

type signInCredentials struct {
	PersonalAccessTokenName   string     `json:"personalAccessTokenName,omitempty"`
	PersonalAccessTokenSecret string     `json:"personalAccessTokenSecret,omitempty"`
	JWT                       string     `json:"jwt,omitempty"`
	Site                      signInSite `json:"site"`
}

type signInResponse struct {
	Credentials struct {
		Token string `json:"token"`
		Site  struct {
			ID         string `json:"id"`
			ContentURL string `json:"contentUrl"`
		} `json:"site"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	} `json:"credentials"`
}

// signIn opens a session with a personal access token or, when a connected app is configured, a JWT signed with its secret.
func (c *client) signIn(ctx context.Context, cfg *Config) error {
	creds := signInCredentials{Site: signInSite{ContentURL: cfg.Site}}
	if cfg.usesConnectedApp() {
		token, err := connectedAppJWT(cfg, time.Now())
		if err != nil {
			return err
		}
		creds.JWT = token
	} else {
		creds.PersonalAccessTokenName = cfg.TokenName
		creds.PersonalAccessTokenSecret = cfg.TokenSecret
	}

	var out signInResponse
	if err := c.do(ctx, http.MethodPost, c.restURL("/auth/signin"), map[string]any{"credentials": creds}, &out); err != nil {
		return fmt.Errorf("signing in: %w", err)
	}
	if out.Credentials.Token == "" || out.Credentials.Site.ID == "" {
		return fmt.Errorf("signing in: Tableau returned no session token or site")
	}
	c.token = out.Credentials.Token
	c.siteID = out.Credentials.Site.ID
	c.userID = out.Credentials.User.ID
	return nil
}

// signOut ends the session, so a personal access token is free for the next sign-in; Tableau allows one session per token at a time.
func (c *client) signOut(ctx context.Context) {
	if c.token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = c.do(ctx, http.MethodPost, c.restURL("/auth/signout"), nil, nil)
	c.token = ""
}

// connectedAppJWT builds the token a direct-trust connected app signs in with: HS256 over the secret value, the secret id as kid and the client id as issuer, valid for five minutes.
func connectedAppJWT(cfg *Config, now time.Time) (string, error) {
	claims := jwt.MapClaims{
		"iss": cfg.ClientID,
		"sub": cfg.Username,
		"aud": "tableau",
		"jti": uuid.NewString(),
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
		"scp": connectedAppScopes,
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	token.Header["kid"] = cfg.SecretID
	token.Header["iss"] = cfg.ClientID
	signed, err := token.SignedString([]byte(cfg.SecretValue))
	if err != nil {
		return "", fmt.Errorf("signing the connected app token: %w", err)
	}
	return signed, nil
}

// pagination is the paging block of every REST list response.
type pagination struct {
	PageNumber     string `json:"pageNumber"`
	PageSize       string `json:"pageSize"`
	TotalAvailable string `json:"totalAvailable"`
}

func (p pagination) total() (int, error) {
	n, err := strconv.Atoi(p.TotalAvailable)
	if err != nil {
		return 0, fmt.Errorf("tableau returned pagination without a total")
	}
	return n, nil
}

// project is a REST project.
type project struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	ParentProjectID string `json:"parentProjectId"`
}

// restPages reads every page of a REST list. page decodes one page and returns how many items it held and the pagination block.
func restPages(ctx context.Context, c *client, path string, pageSize int, page func(data []byte) (int, pagination, error)) error {
	read := 0
	for number := 1; ; number++ {
		u := c.restURL(c.sitePath(path))
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + "pageSize=" + strconv.Itoa(pageSize) + "&pageNumber=" + strconv.Itoa(number)
		var raw json.RawMessage
		if err := c.do(ctx, http.MethodGet, u, nil, &raw); err != nil {
			return err
		}
		n, pg, err := page(raw)
		if err != nil {
			return err
		}
		total, err := pg.total()
		if err != nil {
			return err
		}
		read += n
		if read >= total || n == 0 {
			if read < total {
				return fmt.Errorf("%s: tableau reported %d items but returned %d", path, total, read)
			}
			return nil
		}
	}
}

func (c *client) projects(ctx context.Context, pageSize int) ([]project, error) {
	var all []project
	err := restPages(ctx, c, "/projects", pageSize, func(data []byte) (int, pagination, error) {
		var out struct {
			Pagination pagination `json:"pagination"`
			Projects   struct {
				Project []project `json:"project"`
			} `json:"projects"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return 0, pagination{}, fmt.Errorf("decoding projects: %w", err)
		}
		all = append(all, out.Projects.Project...)
		return len(out.Projects.Project), out.Pagination, nil
	})
	return all, err
}

// restDatasource is a published data source as the REST API lists it; the plugin needs its project, which the Metadata API names only by display name.
type restDatasource struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	UpdatedAt string    `json:"updatedAt"`
	Project   reference `json:"project"`
}

type reference struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (c *client) datasources(ctx context.Context, pageSize int) ([]restDatasource, error) {
	var all []restDatasource
	err := restPages(ctx, c, "/datasources", pageSize, func(data []byte) (int, pagination, error) {
		var out struct {
			Pagination  pagination `json:"pagination"`
			Datasources struct {
				Datasource []restDatasource `json:"datasource"`
			} `json:"datasources"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return 0, pagination{}, fmt.Errorf("decoding data sources: %w", err)
		}
		all = append(all, out.Datasources.Datasource...)
		return len(out.Datasources.Datasource), out.Pagination, nil
	})
	return all, err
}

// extractRefreshTask is one scheduled extract refresh.
type extractRefreshTask struct {
	ID                     string `json:"id"`
	Priority               int    `json:"priority"`
	ConsecutiveFailedCount int    `json:"consecutiveFailedCount"`
	Type                   string `json:"type"`
	Schedule               struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Frequency string `json:"frequency"`
		NextRunAt string `json:"nextRunAt"`
	} `json:"schedule"`
	Workbook   *reference `json:"workbook"`
	Datasource *reference `json:"datasource"`
}

// extractRefreshTasks lists the site's extract refresh tasks. The endpoint is not paginated.
func (c *client) extractRefreshTasks(ctx context.Context) ([]extractRefreshTask, error) {
	var out struct {
		Tasks struct {
			Task []struct {
				ExtractRefresh extractRefreshTask `json:"extractRefresh"`
			} `json:"task"`
		} `json:"tasks"`
	}
	if err := c.do(ctx, http.MethodGet, c.restURL(c.sitePath("/tasks/extractRefreshes")), nil, &out); err != nil {
		return nil, err
	}
	tasks := make([]extractRefreshTask, 0, len(out.Tasks.Task))
	for _, t := range out.Tasks.Task {
		tasks = append(tasks, t.ExtractRefresh)
	}
	return tasks, nil
}

// content is a workbook or published data source as the REST API returns one.
type content struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	UpdatedAt string    `json:"updatedAt"`
	Project   reference `json:"project"`
	Tags      struct {
		Tag []struct {
			Label string `json:"label"`
		} `json:"tag"`
	} `json:"tags"`
}

func (c content) tagLabels() []string {
	labels := make([]string, 0, len(c.Tags.Tag))
	for _, t := range c.Tags.Tag {
		labels = append(labels, t.Label)
	}
	return labels
}

// getContent reads one workbook ("workbooks") or data source ("datasources").
func (c *client) getContent(ctx context.Context, collection, id string) (*content, error) {
	var out map[string]content
	if err := c.do(ctx, http.MethodGet, c.restURL(c.sitePath("/"+collection+"/"+url.PathEscape(id))), nil, &out); err != nil {
		return nil, err
	}
	item, ok := out[strings.TrimSuffix(collection, "s")]
	if !ok || item.ID == "" {
		return nil, fmt.Errorf("tableau returned no %s for %s", strings.TrimSuffix(collection, "s"), id)
	}
	return &item, nil
}

// job is an asynchronous job as Query Job returns it.
type job struct {
	ID          string `json:"id"`
	Mode        string `json:"mode"`
	Type        string `json:"type"`
	Progress    string `json:"progress"`
	CreatedAt   string `json:"createdAt"`
	StartedAt   string `json:"startedAt"`
	CompletedAt string `json:"completedAt"`
	FinishCode  string `json:"finishCode"`
	// ExtractRefreshJob names what a refresh job refreshes.
	ExtractRefreshJob *struct {
		Notes      string     `json:"notes"`
		Datasource *reference `json:"datasource"`
		Workbook   *reference `json:"workbook"`
	} `json:"extractRefreshJob"`
}

func (c *client) getJob(ctx context.Context, id string) (*job, error) {
	var out struct {
		Job job `json:"job"`
	}
	if err := c.do(ctx, http.MethodGet, c.restURL(c.sitePath("/jobs/"+url.PathEscape(id))), nil, &out); err != nil {
		return nil, err
	}
	if out.Job.ID == "" {
		return nil, fmt.Errorf("tableau returned no job for %s", id)
	}
	return &out.Job, nil
}

// backgroundJob is one entry of the site's job list.
type backgroundJob struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	CreatedAt string `json:"createdAt"`
	StartedAt string `json:"startedAt"`
	EndedAt   string `json:"endedAt"`
	Priority  int    `json:"priority"`
	JobType   string `json:"jobType"`
	Title     string `json:"title"`
	Subtitle  string `json:"subtitle"`
}

// refreshJobs lists extract refresh jobs, newest first, optionally only those in one status. It reads one page of at most limit jobs.
func (c *client) refreshJobs(ctx context.Context, status string, limit int) ([]backgroundJob, error) {
	filter := "jobType:eq:refresh_extracts"
	if status != "" {
		filter += ",status:eq:" + status
	}
	q := url.Values{}
	q.Set("filter", filter)
	q.Set("sort", "createdAt:desc")
	q.Set("pageSize", strconv.Itoa(limit))
	q.Set("pageNumber", "1")
	var out struct {
		BackgroundJobs struct {
			BackgroundJob []backgroundJob `json:"backgroundJob"`
		} `json:"backgroundJobs"`
	}
	if err := c.do(ctx, http.MethodGet, c.restURL(c.sitePath("/jobs"))+"?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.BackgroundJobs.BackgroundJob, nil
}

// refresh starts an extract refresh of a workbook or data source now and returns the job.
func (c *client) refresh(ctx context.Context, collection, id string) (*job, error) {
	var out struct {
		Job job `json:"job"`
	}
	if err := c.do(ctx, http.MethodPost, c.restURL(c.sitePath("/"+collection+"/"+url.PathEscape(id)+"/refresh")), map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out.Job, nil
}

func (c *client) cancelJob(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPut, c.restURL(c.sitePath("/jobs/"+url.PathEscape(id))), nil, nil)
}

func (c *client) addWorkbookTag(ctx context.Context, workbookID, tag string) error {
	body := map[string]any{"tags": map[string]any{"tag": []map[string]string{{"label": tag}}}}
	return c.do(ctx, http.MethodPut, c.restURL(c.sitePath("/workbooks/"+url.PathEscape(workbookID)+"/tags")), body, nil)
}

func (c *client) removeWorkbookTag(ctx context.Context, workbookID, tag string) error {
	return c.do(ctx, http.MethodDelete, c.restURL(c.sitePath("/workbooks/"+url.PathEscape(workbookID)+"/tags/"+url.PathEscape(tag))), nil, nil)
}
