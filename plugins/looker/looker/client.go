package looker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	apiPath = "/api/4.0"
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 64 << 20
	maxErrorMessage  = 300
	requestTimeout   = 120 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer Retry-After is reported rather than slept through.
	maxBackoff = 60 * time.Second
	userAgent  = "marmot-plugin-looker"
	// modelPageSize is how many LookML models are asked for per page.
	modelPageSize = 100
	// maxModelPages bounds the model listing, so a server that keeps answering full pages cannot loop forever.
	maxModelPages = 1000
)

// apiError is a failed Looker call. Its message is Looker's own, never the request, so the credentials and token cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Looker: %d %s", e.Status, e.Message)
}

func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

type client struct {
	base         string
	clientID     string
	clientSecret string
	http         *http.Client
	sleep        func(context.Context, time.Duration) error

	mu    sync.Mutex
	token string
}

func newClient(httpClient *http.Client, baseURL, clientID, clientSecret string) *client {
	httpClient.Timeout = requestTimeout
	// A redirect would carry the token to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:         strings.TrimRight(baseURL, "/") + apiPath,
		clientID:     clientID,
		clientSecret: clientSecret,
		http:         httpClient,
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

// login trades the API client ID and secret for an access token. The credentials go in the form body, as Looker asks, so they never appear in a URL or an access log.
func (c *client) login(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		return c.token, nil
	}
	form := url.Values{"client_id": {c.clientID}, "client_secret": {c.clientSecret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("building login request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("signing in to Looker: %w", err)
	}
	raw, err := readBody(resp)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("signing in to Looker: %w", responseError(resp.StatusCode, raw))
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		return "", errors.New("signing in to Looker: the response held no access token")
	}
	c.token = tok.AccessToken
	return c.token, nil
}

func (c *client) dropToken(used string) {
	c.mu.Lock()
	if c.token == used {
		c.token = ""
	}
	c.mu.Unlock()
}

// do sends one API request and decodes the JSON answer into out, or returns the raw body when out is a *[]byte. Reads and 429s are retried; a write that reached Looker and failed with a 5xx is not, since it may have been applied. An expired token is renewed once.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	renewed := false
	for attempt := 0; ; attempt++ {
		token, err := c.login(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(payload))
		if err != nil {
			return fmt.Errorf("building request: %w", err)
		}
		req.Header.Set("Authorization", "token "+token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if method == http.MethodGet && attempt < maxRetries {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("calling Looker: %w", err)
		}
		raw, err := readBody(resp)
		if err != nil {
			return err
		}

		if resp.StatusCode == http.StatusUnauthorized && !renewed {
			// Access tokens last an hour; a long run outlives one.
			renewed = true
			c.dropToken(token)
			continue
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || (method == http.MethodGet && resp.StatusCode >= 500)
		if retryable && attempt < maxRetries {
			wait := backoff(attempt)
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if secs, err := strconv.Atoi(ra); err == nil {
					wait = time.Duration(secs) * time.Second
				}
			}
			if wait > maxBackoff {
				return &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("rate limited; Looker asks to wait %s", wait)}
			}
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return responseError(resp.StatusCode, raw)
		}
		if out == nil {
			return nil
		}
		if b, ok := out.(*[]byte); ok {
			*b = raw
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decoding Looker response from %s: %w", path, err)
		}
		return nil
	}
}

func readBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading Looker response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("Looker response is larger than %d bytes", maxResponseBytes)
	}
	return raw, nil
}

// responseError keeps Looker's message, cut short and printable, and nothing else of the response.
func responseError(status int, raw []byte) error {
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &body)
	msg := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, body.Message)
	if len(msg) > maxErrorMessage {
		msg = msg[:maxErrorMessage]
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &apiError{Status: status, Message: msg}
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// seg escapes one path segment.
func seg(s string) string { return url.PathEscape(s) }

// API types: only the fields the plugin reads. Field names follow Looker's API 4.0 OpenAPI definition.

type folder struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	ParentID             string `json:"parent_id"`
	CreatorID            string `json:"creator_id"`
	CreatedAt            string `json:"created_at"`
	IsPersonal           bool   `json:"is_personal"`
	IsPersonalDescendant bool   `json:"is_personal_descendant"`
	IsEmbed              bool   `json:"is_embed"`
	IsEmbedSharedRoot    bool   `json:"is_embed_shared_root"`
	IsEmbedUsersRoot     bool   `json:"is_embed_users_root"`
	IsSharedRoot         bool   `json:"is_shared_root"`
	IsUsersRoot          bool   `json:"is_users_root"`
}

type project struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	UsesGit             bool   `json:"uses_git"`
	GitRemoteURL        string `json:"git_remote_url"`
	GitProductionBranch string `json:"git_production_branch_name"`
	ValidationRequired  bool   `json:"validation_required"`
	PullRequestMode     string `json:"pull_request_mode"`
}

type navExplore struct {
	Name   string `json:"name"`
	Hidden bool   `json:"hidden"`
}

type lookmlModel struct {
	Name                     string       `json:"name"`
	Label                    string       `json:"label"`
	ProjectName              string       `json:"project_name"`
	AllowedDBConnectionNames []string     `json:"allowed_db_connection_names"`
	UnlimitedDBConnections   bool         `json:"unlimited_db_connections"`
	Explores                 []navExplore `json:"explores"`
}

type exploreField struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	Label        string `json:"label"`
	LabelShort   string `json:"label_short"`
	Description  string `json:"description"`
	View         string `json:"view"`
	OriginalView string `json:"original_view"`
	Hidden       bool   `json:"hidden"`
	PrimaryKey   bool   `json:"primary_key"`
}

// viewName is the view a field is defined in, not the name it was joined under.
func (f exploreField) viewName() string {
	if f.OriginalView != "" {
		return f.OriginalView
	}
	return f.View
}

type exploreJoin struct {
	Name         string `json:"name"`
	From         string `json:"from"`
	SQLTableName string `json:"sql_table_name"`
	Relationship string `json:"relationship"`
	Type         string `json:"type"`
}

// viewName is the view a join reads: from when it renames one, else its own name.
func (j exploreJoin) viewName() string {
	if j.From != "" {
		return j.From
	}
	return j.Name
}

type explore struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Label          string `json:"label"`
	Description    string `json:"description"`
	ModelName      string `json:"model_name"`
	ProjectName    string `json:"project_name"`
	ViewName       string `json:"view_name"`
	SQLTableName   string `json:"sql_table_name"`
	ConnectionName string `json:"connection_name"`
	DialectName    string `json:"dialect_name"`
	Hidden         bool   `json:"hidden"`
	GroupLabel     string `json:"group_label"`
	SourceFile     string `json:"source_file"`
	Fields         struct {
		Dimensions []exploreField `json:"dimensions"`
		Measures   []exploreField `json:"measures"`
	} `json:"fields"`
	Joins []exploreJoin `json:"joins"`
}

type dialect struct {
	Name string `json:"name"`
}

type dbConnection struct {
	Name        string   `json:"name"`
	Dialect     *dialect `json:"dialect"`
	DialectName string   `json:"dialect_name"`
	Host        string   `json:"host"`
	Port        string   `json:"port"`
	Database    string   `json:"database"`
	Schema      string   `json:"schema"`
}

func (c dbConnection) dialectName() string {
	if c.DialectName != "" {
		return c.DialectName
	}
	if c.Dialect != nil {
		return c.Dialect.Name
	}
	return ""
}

type query struct {
	ID     string   `json:"id"`
	Model  string   `json:"model"`
	View   string   `json:"view"`
	Fields []string `json:"fields"`
}

type look struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	UserID      string `json:"user_id"`
	FolderID    string `json:"folder_id"`
	Public      bool   `json:"public"`
	Deleted     bool   `json:"deleted"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	Query       *query `json:"query"`
	// Usage, read only by the usage tool: it changes with every view, so discovery leaves it out.
	ViewCount      int    `json:"view_count"`
	FavoriteCount  int    `json:"favorite_count"`
	LastViewedAt   string `json:"last_viewed_at"`
	LastAccessedAt string `json:"last_accessed_at"`
}

type resultMaker struct {
	Query *query `json:"query"`
}

type dashboardElement struct {
	ID            string       `json:"id"`
	Type          string       `json:"type"`
	Title         string       `json:"title"`
	TitleText     string       `json:"title_text"`
	LookID        string       `json:"look_id"`
	Look          *look        `json:"look"`
	Query         *query       `json:"query"`
	ResultMaker   *resultMaker `json:"result_maker"`
	MergeResultID string       `json:"merge_result_id"`
}

// query is the explore query a tile shows: its own, its Look's or its result maker's.
func (e dashboardElement) query() *query {
	switch {
	case e.Query != nil && e.Query.Model != "":
		return e.Query
	case e.Look != nil && e.Look.Query != nil && e.Look.Query.Model != "":
		return e.Look.Query
	case e.ResultMaker != nil && e.ResultMaker.Query != nil && e.ResultMaker.Query.Model != "":
		return e.ResultMaker.Query
	}
	return nil
}

type dashboard struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	UserID      string `json:"user_id"`
	FolderID    string `json:"folder_id"`
	Folder      *struct {
		ID string `json:"id"`
	} `json:"folder"`
	Hidden            bool               `json:"hidden"`
	Deleted           bool               `json:"deleted"`
	CreatedAt         string             `json:"created_at"`
	UpdatedAt         string             `json:"updated_at"`
	DashboardElements []dashboardElement `json:"dashboard_elements"`
	ViewCount         int                `json:"view_count"`
	FavoriteCount     int                `json:"favorite_count"`
	LastViewedAt      string             `json:"last_viewed_at"`
	LastAccessedAt    string             `json:"last_accessed_at"`
}

func (d dashboard) folderID() string {
	if d.FolderID != "" {
		return d.FolderID
	}
	if d.Folder != nil {
		return d.Folder.ID
	}
	return ""
}

type user struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
}

type planDestination struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Format  string `json:"format"`
	Address string `json:"address"`
}

type scheduledPlan struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	UserID            string            `json:"user_id"`
	Enabled           bool              `json:"enabled"`
	LookID            string            `json:"look_id"`
	DashboardID       string            `json:"dashboard_id"`
	LookMLDashboardID string            `json:"lookml_dashboard_id"`
	Crontab           string            `json:"crontab"`
	Datagroup         string            `json:"datagroup"`
	UpdatedAt         string            `json:"updated_at"`
	LastRunAt         string            `json:"last_run_at"`
	LastRunStatus     string            `json:"last_run_status"`
	Destinations      []planDestination `json:"scheduled_plan_destination"`
}

type projectError struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Kind     string `json:"kind"`
	Message  string `json:"message"`
	FilePath string `json:"file_path"`
	Line     int    `json:"line_number"`
	ModelID  string `json:"model_id"`
	Explore  string `json:"explore"`
}

type projectValidation struct {
	Errors        []projectError `json:"errors"`
	ProjectDigest string         `json:"project_digest"`
}

// Calls.

func (c *client) listConnections(ctx context.Context) ([]dbConnection, error) {
	var out []dbConnection
	err := c.do(ctx, http.MethodGet, "/connections", nil, nil, &out)
	return out, err
}

func (c *client) listProjects(ctx context.Context) ([]project, error) {
	var out []project
	err := c.do(ctx, http.MethodGet, "/projects", nil, nil, &out)
	return out, err
}

// listModels pages through every LookML model with limit and offset.
func (c *client) listModels(ctx context.Context) ([]lookmlModel, error) {
	var all []lookmlModel
	for page := 0; page < maxModelPages; page++ {
		var out []lookmlModel
		q := url.Values{"limit": {strconv.Itoa(modelPageSize)}, "offset": {strconv.Itoa(page * modelPageSize)}}
		if err := c.do(ctx, http.MethodGet, "/lookml_models", q, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out...)
		if len(out) < modelPageSize {
			return all, nil
		}
	}
	return nil, fmt.Errorf("Looker returned more than %d LookML models", maxModelPages*modelPageSize)
}

func (c *client) getExplore(ctx context.Context, model, name string) (*explore, error) {
	var out explore
	if err := c.do(ctx, http.MethodGet, "/lookml_models/"+seg(model)+"/explores/"+seg(name), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) listFolders(ctx context.Context) ([]folder, error) {
	var out []folder
	err := c.do(ctx, http.MethodGet, "/folders", nil, nil, &out)
	return out, err
}

func (c *client) getFolder(ctx context.Context, id string) (*folder, error) {
	var out folder
	if err := c.do(ctx, http.MethodGet, "/folders/"+seg(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) listLooks(ctx context.Context) ([]look, error) {
	var out []look
	err := c.do(ctx, http.MethodGet, "/looks", nil, nil, &out)
	return out, err
}

func (c *client) getLook(ctx context.Context, id string) (*look, error) {
	var out look
	if err := c.do(ctx, http.MethodGet, "/looks/"+seg(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) listDashboards(ctx context.Context) ([]dashboard, error) {
	var out []dashboard
	err := c.do(ctx, http.MethodGet, "/dashboards", nil, nil, &out)
	return out, err
}

func (c *client) getDashboard(ctx context.Context, id string) (*dashboard, error) {
	var out dashboard
	if err := c.do(ctx, http.MethodGet, "/dashboards/"+seg(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// getUser reads only a user's ID, email and display name: the full user carries credentials metadata the plugin has no use for.
func (c *client) getUser(ctx context.Context, id string) (*user, error) {
	var out user
	if err := c.do(ctx, http.MethodGet, "/users/"+seg(id), url.Values{"fields": {"id,email,display_name"}}, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) runLook(ctx context.Context, id string, limit int) ([]byte, error) {
	var out []byte
	err := c.do(ctx, http.MethodGet, "/looks/"+seg(id)+"/run/json", url.Values{"limit": {strconv.Itoa(limit)}}, nil, &out)
	return out, err
}

func (c *client) validateProject(ctx context.Context, id string) (*projectValidation, error) {
	var out projectValidation
	if err := c.do(ctx, http.MethodPost, "/projects/"+seg(id)+"/validate", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) listScheduledPlans(ctx context.Context) ([]scheduledPlan, error) {
	var out []scheduledPlan
	err := c.do(ctx, http.MethodGet, "/scheduled_plans", url.Values{"all_users": {"true"}}, nil, &out)
	return out, err
}

func (c *client) getScheduledPlan(ctx context.Context, id string) (*scheduledPlan, error) {
	var out scheduledPlan
	if err := c.do(ctx, http.MethodGet, "/scheduled_plans/"+seg(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) runScheduledPlanOnce(ctx context.Context, id string) (*scheduledPlan, error) {
	var out scheduledPlan
	if err := c.do(ctx, http.MethodPost, "/scheduled_plans/"+seg(id)+"/run_once", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) moveLook(ctx context.Context, id, folderID string) (*look, error) {
	var out look
	if err := c.do(ctx, http.MethodPatch, "/looks/"+seg(id), nil, map[string]string{"folder_id": folderID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) moveDashboard(ctx context.Context, id, folderID string) (*dashboard, error) {
	var out dashboard
	if err := c.do(ctx, http.MethodPatch, "/dashboards/"+seg(id), nil, map[string]string{"folder_id": folderID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
