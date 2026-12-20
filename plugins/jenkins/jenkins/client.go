package jenkins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

const (
	userAgent = "marmot-plugin-jenkins"
	// maxJSONBytes caps one API answer, so a huge folder listing cannot exhaust memory.
	maxJSONBytes = 64 << 20
	// maxConfigBytes caps one config.xml.
	maxConfigBytes = 8 << 20
	// maxConsoleBytes caps how much of a console log the tail tool reads before giving up on the rest.
	maxConsoleBytes = 64 << 20
)

// apiError is a Jenkins answer that was not a success.
type apiError struct {
	Status int
	Path   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Jenkins answered %d %s for %s", e.Status, http.StatusText(e.Status), e.Path)
}

func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// client calls one Jenkins controller's JSON API as one user.
type client struct {
	http     *http.Client
	base     *url.URL
	username string
	token    string

	mu    sync.Mutex
	crumb *crumb
}

type crumb struct {
	Field string `json:"crumbRequestField"`
	Value string `json:"crumb"`
}

func newClient(hc *http.Client, base *url.URL, username, token string) *client {
	// Jenkins ties a crumb to the session that asked for it, so the client keeps the session cookie.
	jar, _ := cookiejar.New(nil)
	c := *hc
	c.Jar = jar
	// A redirect to another host would carry the credentials there.
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if req.URL.Host != base.Host {
			return fmt.Errorf("refusing a redirect to another host, %s", req.URL.Host)
		}
		return nil
	}
	return &client{http: &c, base: base, username: username, token: token}
}

// parseBaseURL checks the configured Jenkins URL and drops a trailing slash.
func parseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("url is not a URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("url must start with http:// or https://")
	}
	if u.Host == "" {
		return nil, errors.New("url must name a host")
	}
	if u.User != nil {
		return nil, errors.New("url must not hold credentials; use username and api_token")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("url must not have a query or fragment")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// jobPath is the URL path of an item from its full name, each segment escaped, so a name can never reach another path.
func jobPath(fullName string) string {
	if fullName == "" {
		return ""
	}
	var b strings.Builder
	for _, seg := range strings.Split(fullName, "/") {
		b.WriteString("/job/")
		b.WriteString(url.PathEscape(seg))
	}
	return b.String()
}

// itemURL is the page of an item in the Jenkins UI.
func (c *client) itemURL(fullName string) string {
	return c.base.String() + jobPath(fullName) + "/"
}

func (c *client) endpoint(path string, query url.Values) string {
	u := *c.base
	u.Path = c.base.Path + path
	u.RawPath = c.base.Path + path
	u.RawQuery = query.Encode()
	return u.String()
}

func (c *client) newRequest(ctx context.Context, method, path string, query url.Values, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint(path, query), body)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.username, c.token)
	req.Header.Set("User-Agent", userAgent)
	return req, nil
}

func (c *client) do(req *http.Request, path string) (*http.Response, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling Jenkins %s: %w", path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		return nil, &apiError{Status: resp.StatusCode, Path: path}
	}
	return resp, nil
}

// getJSON reads path/api/json with a tree filter into out.
func (c *client) getJSON(ctx context.Context, path, tree string, out any) error {
	q := url.Values{}
	if tree != "" {
		q.Set("tree", tree)
	}
	apiPath := path + "/api/json"
	req, err := c.newRequest(ctx, http.MethodGet, apiPath, q, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.do(req, apiPath)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBytes))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("decoding Jenkins %s: %w", apiPath, err)
	}
	return nil
}

// getText reads path as text, at most limit bytes.
func (c *client) getText(ctx context.Context, path string, limit int64) ([]byte, error) {
	req, err := c.newRequest(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req, path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("reading Jenkins %s: %w", path, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("Jenkins %s is larger than %d bytes", path, limit)
	}
	return data, nil
}

// getCrumb asks Jenkins for a CSRF crumb once per client. A controller with CSRF protection off has no crumb issuer, and then none is sent.
func (c *client) getCrumb(ctx context.Context) (*crumb, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.crumb != nil {
		return c.crumb, nil
	}
	var cr crumb
	if err := c.getJSON(ctx, "/crumbIssuer", "crumb,crumbRequestField", &cr); err != nil {
		if !isNotFound(err) {
			return nil, fmt.Errorf("asking Jenkins for a crumb: %w", err)
		}
	}
	c.crumb = &cr
	return c.crumb, nil
}

// post sends a form POST with a crumb and returns the Location header Jenkins answered with.
func (c *client) post(ctx context.Context, path string, form url.Values) (string, error) {
	cr, err := c.getCrumb(ctx)
	if err != nil {
		return "", err
	}
	var body io.Reader
	if form != nil {
		body = bytes.NewBufferString(form.Encode())
	}
	req, err := c.newRequest(ctx, http.MethodPost, path, nil, body)
	if err != nil {
		return "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cr.Field != "" && cr.Value != "" {
		req.Header.Set(cr.Field, cr.Value)
	}
	// Jenkins answers a change with a redirect to the page it changed, which is not worth following.
	hc := *c.http
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("calling Jenkins %s: %w", path, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.Header.Get("Location"), nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", &apiError{Status: resp.StatusCode, Path: path}
	}
	return resp.Header.Get("Location"), nil
}

// paramDefsTree reads a job's parameter definitions. Jenkins never exports a password parameter's default.
const paramDefsTree = "property[_class,parameterDefinitions[_class,name,type,description,choices,defaultParameterValue[value]]]"

// itemTree is what discovery reads for every item of a folder in one call.
const itemTree = "_class,name,fullName,displayName,description,buildable,disabled,concurrentBuild,labelExpression," +
	paramDefsTree + ",upstreamProjects[fullName],downstreamProjects[fullName],lastCompletedBuild[result],jobs[name]"

// item is a folder or job as discovery reads it.
type item struct {
	Class              string        `json:"_class"`
	Name               string        `json:"name"`
	FullName           string        `json:"fullName"`
	DisplayName        string        `json:"displayName"`
	Description        string        `json:"description"`
	Buildable          *bool         `json:"buildable"`
	Disabled           *bool         `json:"disabled"`
	ConcurrentBuild    *bool         `json:"concurrentBuild"`
	LabelExpression    string        `json:"labelExpression"`
	Property           []jobProperty `json:"property"`
	UpstreamProjects   []projectRef  `json:"upstreamProjects"`
	DownstreamProjects []projectRef  `json:"downstreamProjects"`
	LastCompletedBuild *buildRef     `json:"lastCompletedBuild"`
	// Jobs is set only on folders, which hold other items.
	Jobs *[]struct {
		Name string `json:"name"`
	} `json:"jobs"`
}

// isFolder reports whether the item holds other items.
func (i item) isFolder() bool { return i.Jobs != nil }

type jobProperty struct {
	Class                string     `json:"_class"`
	ParameterDefinitions []paramDef `json:"parameterDefinitions"`
}

type paramDef struct {
	Class        string               `json:"_class"`
	Name         string               `json:"name"`
	Type         string               `json:"type"`
	Description  string               `json:"description"`
	Choices      []string             `json:"choices"`
	DefaultValue *struct{ Value any } `json:"defaultParameterValue"`
}

type projectRef struct {
	FullName string `json:"fullName"`
}

type buildRef struct {
	Number int64  `json:"number"`
	Result string `json:"result"`
}

// params returns the job's parameter definitions.
func (i item) params() []paramDef {
	for _, p := range i.Property {
		if len(p.ParameterDefinitions) > 0 {
			return p.ParameterDefinitions
		}
	}
	return nil
}

// listItems reads the items of a folder, or of the controller when folder is "".
func (c *client) listItems(ctx context.Context, folder string) ([]item, error) {
	var out struct {
		Jobs []item `json:"jobs"`
	}
	if err := c.getJSON(ctx, jobPath(folder), "jobs["+itemTree+"]", &out); err != nil {
		return nil, err
	}
	return out.Jobs, nil
}

// getItem reads one item.
func (c *client) getItem(ctx context.Context, fullName string) (*item, error) {
	var out item
	if err := c.getJSON(ctx, jobPath(fullName), itemTree, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// getConfigXML reads an item's config.xml, which needs the Extended Read permission.
func (c *client) getConfigXML(ctx context.Context, fullName string) ([]byte, error) {
	return c.getText(ctx, jobPath(fullName)+"/config.xml", maxConfigBytes)
}

type view struct {
	Class       string       `json:"_class"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Jobs        []projectRef `json:"jobs"`
}

func (c *client) listViews(ctx context.Context) ([]view, error) {
	var out struct {
		Views []view `json:"views"`
	}
	if err := c.getJSON(ctx, "", "views[_class,name,description,jobs[fullName]]", &out); err != nil {
		return nil, err
	}
	return out.Views, nil
}

type computer struct {
	Class          string `json:"_class"`
	DisplayName    string `json:"displayName"`
	Description    string `json:"description"`
	NumExecutors   int    `json:"numExecutors"`
	AssignedLabels []struct {
		Name string `json:"name"`
	} `json:"assignedLabels"`
}

func (c *client) listComputers(ctx context.Context) ([]computer, error) {
	var out struct {
		Computer []computer `json:"computer"`
	}
	if err := c.getJSON(ctx, "/computer", "computer[_class,displayName,description,numExecutors,assignedLabels[name]]", &out); err != nil {
		return nil, err
	}
	return out.Computer, nil
}

// build is one build as the tools read it.
type build struct {
	Number      int64  `json:"number"`
	Result      string `json:"result"`
	Building    bool   `json:"building"`
	InProgress  bool   `json:"inProgress"`
	Duration    int64  `json:"duration"`
	Timestamp   int64  `json:"timestamp"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Actions     []struct {
		Causes []struct {
			ShortDescription string `json:"shortDescription"`
		} `json:"causes"`
		Parameters []struct {
			Class string `json:"_class"`
			Name  string `json:"name"`
			Value any    `json:"value"`
		} `json:"parameters"`
	} `json:"actions"`
}

const buildTree = "number,result,building,inProgress,duration,timestamp,displayName,description,actions[causes[shortDescription],parameters[_class,name,value]]"

// buildPath is the path of a build: its number, or lastBuild when number is 0.
func buildPath(job string, number int64) string {
	if number == 0 {
		return jobPath(job) + "/lastBuild"
	}
	return jobPath(job) + "/" + strconv.FormatInt(number, 10)
}

func (c *client) getBuild(ctx context.Context, job string, number int64) (*build, error) {
	var out build
	if err := c.getJSON(ctx, buildPath(job, number), buildTree, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) listBuilds(ctx context.Context, job string, limit int) ([]build, error) {
	var out struct {
		Builds []build `json:"builds"`
	}
	tree := fmt.Sprintf("builds[number,result,building,duration,timestamp]{0,%d}", limit)
	if err := c.getJSON(ctx, jobPath(job), tree, &out); err != nil {
		return nil, err
	}
	return out.Builds, nil
}

// jobState is what the write tools look at before they act.
type jobState struct {
	Class     string        `json:"_class"`
	FullName  string        `json:"fullName"`
	Buildable *bool         `json:"buildable"`
	Disabled  *bool         `json:"disabled"`
	InQueue   bool          `json:"inQueue"`
	Property  []jobProperty `json:"property"`
	NextBuild int64         `json:"nextBuildNumber"`
	Jobs      *[]struct{}   `json:"jobs"`
}

func (s jobState) params() []paramDef {
	return item{Property: s.Property}.params()
}

func (c *client) getJobState(ctx context.Context, job string) (*jobState, error) {
	var out jobState
	if err := c.getJSON(ctx, jobPath(job), "_class,fullName,buildable,disabled,inQueue,nextBuildNumber,jobs[name],"+paramDefsTree, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// consoleTail streams a build's plain console text and keeps its last max bytes.
func (c *client) consoleTail(ctx context.Context, job string, number int64, max int) (tail []byte, total int64, err error) {
	path := buildPath(job, number) + "/consoleText"
	req, err := c.newRequest(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.do(req, path)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	ring := make([]byte, 0, max)
	buf := make([]byte, 32<<10)
	r := io.LimitReader(resp.Body, maxConsoleBytes)
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			total += int64(n)
			ring = append(ring, buf[:n]...)
			if len(ring) > max {
				ring = append(ring[:0], ring[len(ring)-max:]...)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, 0, fmt.Errorf("reading Jenkins %s: %w", path, rerr)
		}
	}
	return ring, total, nil
}
