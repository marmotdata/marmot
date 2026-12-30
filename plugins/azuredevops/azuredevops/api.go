package azuredevops

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The types hold only the fields the plugin reads. Shapes follow the Azure DevOps Services REST API 7.1 reference.

type identityRef struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	UniqueName  string `json:"uniqueName"`
}

type link struct {
	Href string `json:"href"`
}

type links struct {
	Web link `json:"web"`
}

type project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	State       string `json:"state"`
	Visibility  string `json:"visibility"`
	DefaultTeam *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"defaultTeam"`
	Capabilities struct {
		ProcessTemplate struct {
			TemplateName string `json:"templateName"`
		} `json:"processTemplate"`
	} `json:"capabilities"`
}

type team struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type repository struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	DefaultBranch string `json:"defaultBranch"`
	RemoteURL     string `json:"remoteUrl"`
	WebURL        string `json:"webUrl"`
	IsDisabled    bool   `json:"isDisabled"`
	IsFork        bool   `json:"isFork"`
	Project       struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"project"`
}

type gitItem struct {
	ObjectID        string `json:"objectId"`
	GitObjectType   string `json:"gitObjectType"`
	Path            string `json:"path"`
	IsFolder        bool   `json:"isFolder"`
	Content         string `json:"content"`
	ContentMetadata *struct {
		IsBinary bool `json:"isBinary"`
	} `json:"contentMetadata"`
}

type gitRef struct {
	Name     string `json:"name"`
	ObjectID string `json:"objectId"`
}

type buildDefinition struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	Revision    int    `json:"revision"`
	QueueStatus string `json:"queueStatus"`
	CreatedDate string `json:"createdDate"`
	Process     struct {
		Type         int    `json:"type"`
		YAMLFilename string `json:"yamlFilename"`
	} `json:"process"`
	Repository struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		Type          string `json:"type"`
		DefaultBranch string `json:"defaultBranch"`
	} `json:"repository"`
	Links links `json:"_links"`
}

// processYAML is the process type of a YAML pipeline; 1 is a classic, designer-built one.
const processYAML = 2

type environment struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatedOn   string `json:"createdOn"`
}

type deploymentRecord struct {
	Definition struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"definition"`
}

type releaseDefinition struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	Description string `json:"description"`
	CreatedOn   string `json:"createdOn"`
	Artifacts   []struct {
		Type                string `json:"type"`
		Alias               string `json:"alias"`
		DefinitionReference map[string]struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"definitionReference"`
	} `json:"artifacts"`
	Environments []struct {
		Name string `json:"name"`
		Rank int    `json:"rank"`
	} `json:"environments"`
	Links links `json:"_links"`
}

type feed struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	UpstreamEnabled bool   `json:"upstreamEnabled"`
	UpstreamSources []struct {
		Name string `json:"name"`
	} `json:"upstreamSources"`
	Project *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"project"`
}

type wiki struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	RemoteURL string `json:"remoteUrl"`
	// RepositoryID is the repository the wiki's pages are files of, which holds who may read them.
	RepositoryID string `json:"repositoryId"`
	Versions     []struct {
		Version string `json:"version"`
	} `json:"versions"`
}

type wikiPage struct {
	ID        int        `json:"id"`
	Path      string     `json:"path"`
	Order     int        `json:"order"`
	RemoteURL string     `json:"remoteUrl"`
	Content   string     `json:"content"`
	SubPages  []wikiPage `json:"subPages"`
}

type pullRequest struct {
	PullRequestID int         `json:"pullRequestId"`
	Status        string      `json:"status"`
	Title         string      `json:"title"`
	Description   string      `json:"description"`
	CreatedBy     identityRef `json:"createdBy"`
	CreationDate  string      `json:"creationDate"`
	ClosedDate    string      `json:"closedDate"`
	SourceRefName string      `json:"sourceRefName"`
	TargetRefName string      `json:"targetRefName"`
	MergeStatus   string      `json:"mergeStatus"`
	IsDraft       bool        `json:"isDraft"`
	Repository    repository  `json:"repository"`
	Reviewers     []struct {
		DisplayName string `json:"displayName"`
		Vote        int    `json:"vote"`
		IsRequired  bool   `json:"isRequired"`
	} `json:"reviewers"`
	Labels []struct {
		Name   string `json:"name"`
		Active bool   `json:"active"`
	} `json:"labels"`
	LastMergeSourceCommit *struct {
		CommitID string `json:"commitId"`
	} `json:"lastMergeSourceCommit"`
	ForkSource *struct {
		Name string `json:"name"`
	} `json:"forkSource"`
}

func (pr *pullRequest) sourceCommit() string {
	if pr.LastMergeSourceCommit == nil {
		return ""
	}
	return pr.LastMergeSourceCommit.CommitID
}

func (pr *pullRequest) activeLabels() []string {
	var out []string
	for _, l := range pr.Labels {
		if l.Active && l.Name != "" {
			out = append(out, l.Name)
		}
	}
	return out
}

type comment struct {
	ID                     int         `json:"id"`
	Content                string      `json:"content"`
	Author                 identityRef `json:"author"`
	IsDeleted              bool        `json:"isDeleted"`
	LastContentUpdatedDate string      `json:"lastContentUpdatedDate"`
	CommentType            string      `json:"commentType"`
}

type thread struct {
	ID       int       `json:"id"`
	Status   string    `json:"status"`
	Comments []comment `json:"comments"`
}

type build struct {
	ID            int         `json:"id"`
	BuildNumber   string      `json:"buildNumber"`
	Status        string      `json:"status"`
	Result        string      `json:"result"`
	Reason        string      `json:"reason"`
	SourceBranch  string      `json:"sourceBranch"`
	SourceVersion string      `json:"sourceVersion"`
	QueueTime     string      `json:"queueTime"`
	StartTime     string      `json:"startTime"`
	FinishTime    string      `json:"finishTime"`
	RequestedFor  identityRef `json:"requestedFor"`
	Definition    struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"definition"`
	Project struct {
		Name string `json:"name"`
	} `json:"project"`
	Links links `json:"_links"`
}

type timelineRecord struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Result string `json:"result"`
	Issues []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"issues"`
}

type workItem struct {
	ID     int            `json:"id"`
	Rev    int            `json:"rev"`
	Fields map[string]any `json:"fields"`
	Links  struct {
		HTML link `json:"html"`
	} `json:"_links"`
}

func (w *workItem) field(name string) string {
	switch v := w.Fields[name].(type) {
	case string:
		return v
	case map[string]any:
		// Identity fields are objects; their display name is what people read.
		if s, ok := v["displayName"].(string); ok {
			return s
		}
	}
	return ""
}

// splitTags reads System.Tags, which Azure DevOps keeps as one string joined with "; ".
func splitTags(s string) []string {
	var out []string
	for _, t := range strings.Split(s, ";") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func branchOf(ref string) string { return strings.TrimPrefix(ref, "refs/heads/") }

// API calls shared by discovery, tools and triggers.

func (c *client) listProjects(ctx context.Context) ([]project, error) {
	return listAll[project](ctx, c, c.coreURL("", "_apis", "projects"), nil, 100)
}

func (c *client) getProject(ctx context.Context, id string) (*project, error) {
	var p project
	err := c.get(ctx, c.coreURL("", "_apis", "projects", id), url.Values{"includeCapabilities": {"true"}}, &p)
	return &p, err
}

func (c *client) listTeams(ctx context.Context, projectID string) ([]team, error) {
	return listSkip[team](ctx, c, c.coreURL("", "_apis", "projects", projectID, "teams"), nil, 100)
}

func (c *client) listRepositories(ctx context.Context, proj string) ([]repository, error) {
	return listAll[repository](ctx, c, c.coreURL(proj, "_apis", "git", "repositories"), nil, 0)
}

func (c *client) getRepository(ctx context.Context, proj, repo string) (*repository, error) {
	var r repository
	err := c.get(ctx, c.coreURL(proj, "_apis", "git", "repositories", repo), nil, &r)
	return &r, err
}

// versionQuery names a branch or commit for the items API.
func versionQuery(q url.Values, version, kind string) url.Values {
	if version != "" {
		q.Set("versionDescriptor.version", version)
		q.Set("versionDescriptor.versionType", kind)
	}
	return q
}

func (c *client) listRootItems(ctx context.Context, proj, repoID, branch string) ([]gitItem, error) {
	q := versionQuery(url.Values{"scopePath": {"/"}, "recursionLevel": {"OneLevel"}}, branch, "branch")
	return listAll[gitItem](ctx, c, c.coreURL(proj, "_apis", "git", "repositories", repoID, "items"), q, 0)
}

// getItem reads one file with its content at a branch or commit; kind is "branch" or "commit".
func (c *client) getItem(ctx context.Context, proj, repoID, path, version, kind string) (*gitItem, error) {
	q := versionQuery(url.Values{"path": {path}, "includeContent": {"true"}}, version, kind)
	var it gitItem
	err := c.get(ctx, c.coreURL(proj, "_apis", "git", "repositories", repoID, "items"), q, &it)
	return &it, err
}

func (c *client) getRef(ctx context.Context, proj, repoID, branch string) (*gitRef, error) {
	refs, err := listAll[gitRef](ctx, c, c.coreURL(proj, "_apis", "git", "repositories", repoID, "refs"), url.Values{"filter": {"heads/" + branch}}, 0)
	if err != nil {
		return nil, err
	}
	// The filter is a prefix match, so only an exact name counts.
	for _, r := range refs {
		if r.Name == "refs/heads/"+branch {
			return &r, nil
		}
	}
	return nil, nil
}

func (c *client) listDefinitions(ctx context.Context, proj string, query url.Values) ([]buildDefinition, error) {
	q := url.Values{"includeAllProperties": {"true"}}
	for k, v := range query {
		q[k] = v
	}
	return listAll[buildDefinition](ctx, c, c.coreURL(proj, "_apis", "build", "definitions"), q, 100)
}

func (c *client) getDefinition(ctx context.Context, proj string, id int) (*buildDefinition, error) {
	var d buildDefinition
	err := c.get(ctx, c.coreURL(proj, "_apis", "build", "definitions", strconv.Itoa(id)), nil, &d)
	return &d, err
}

func (c *client) listEnvironments(ctx context.Context, proj string) ([]environment, error) {
	return listAll[environment](ctx, c, c.coreURL(proj, "_apis", "distributedtask", "environments"), nil, 100)
}

// recentDeployments reads the newest page of an environment's deployment records.
func (c *client) recentDeployments(ctx context.Context, proj string, envID int) ([]deploymentRecord, error) {
	var resp listResponse[deploymentRecord]
	err := c.get(ctx, c.coreURL(proj, "_apis", "distributedtask", "environments", strconv.Itoa(envID), "environmentdeploymentrecords"), url.Values{"top": {"100"}}, &resp)
	return resp.Value, err
}

func (c *client) listReleaseDefinitions(ctx context.Context, proj string) ([]releaseDefinition, error) {
	return listAll[releaseDefinition](ctx, c, c.releaseURL(proj, "_apis", "release", "definitions"), url.Values{"$expand": {"artifacts,environments"}}, 100)
}

func (c *client) listFeeds(ctx context.Context, proj string) ([]feed, error) {
	return listAll[feed](ctx, c, c.feedsURL(proj, "_apis", "packaging", "feeds"), nil, 0)
}

func (c *client) listWikis(ctx context.Context, proj string) ([]wiki, error) {
	return listAll[wiki](ctx, c, c.coreURL(proj, "_apis", "wiki", "wikis"), nil, 0)
}

func wikiQuery(w *wiki, q url.Values) url.Values {
	// A code wiki is published from a branch; its first version is the one the wiki shows.
	if w.Type == "codeWiki" && len(w.Versions) > 0 {
		q.Set("versionDescriptor.version", w.Versions[0].Version)
	}
	return q
}

func (c *client) wikiTree(ctx context.Context, proj string, w *wiki) (*wikiPage, error) {
	var root wikiPage
	err := c.get(ctx, c.coreURL(proj, "_apis", "wiki", "wikis", w.ID, "pages"), wikiQuery(w, url.Values{"path": {"/"}, "recursionLevel": {"full"}}), &root)
	return &root, err
}

func (c *client) wikiPageContent(ctx context.Context, proj string, w *wiki, path string) (*wikiPage, error) {
	var p wikiPage
	err := c.get(ctx, c.coreURL(proj, "_apis", "wiki", "wikis", w.ID, "pages"), wikiQuery(w, url.Values{"path": {path}, "includeContent": {"true"}}), &p)
	return &p, err
}

func (c *client) listPullRequests(ctx context.Context, proj string, query url.Values) ([]pullRequest, error) {
	return listSkip[pullRequest](ctx, c, c.coreURL(proj, "_apis", "git", "pullrequests"), query, 100)
}

func (c *client) getPullRequest(ctx context.Context, proj, repoID string, id int) (*pullRequest, error) {
	var pr pullRequest
	err := c.get(ctx, c.coreURL(proj, "_apis", "git", "repositories", repoID, "pullrequests", strconv.Itoa(id)), nil, &pr)
	return &pr, err
}

func (c *client) listThreads(ctx context.Context, proj, repoID string, prID int) ([]thread, error) {
	return listAll[thread](ctx, c, c.coreURL(proj, "_apis", "git", "repositories", repoID, "pullRequests", strconv.Itoa(prID), "threads"), nil, 0)
}

func (c *client) getThread(ctx context.Context, proj, repoID string, prID, threadID int) (*thread, error) {
	var t thread
	err := c.get(ctx, c.coreURL(proj, "_apis", "git", "repositories", repoID, "pullRequests", strconv.Itoa(prID), "threads", strconv.Itoa(threadID)), nil, &t)
	return &t, err
}

func (c *client) getBuild(ctx context.Context, proj string, id int) (*build, error) {
	var b build
	err := c.get(ctx, c.coreURL(proj, "_apis", "build", "builds", strconv.Itoa(id)), nil, &b)
	return &b, err
}

func (c *client) listBuilds(ctx context.Context, proj string, query url.Values) ([]build, error) {
	var resp listResponse[build]
	err := c.get(ctx, c.coreURL(proj, "_apis", "build", "builds"), query, &resp)
	return resp.Value, err
}

func (c *client) buildTimeline(ctx context.Context, proj string, id int) ([]timelineRecord, error) {
	var resp struct {
		Records []timelineRecord `json:"records"`
	}
	err := c.get(ctx, c.coreURL(proj, "_apis", "build", "builds", strconv.Itoa(id), "timeline"), nil, &resp)
	return resp.Records, err
}

func (c *client) getWorkItem(ctx context.Context, proj string, id int, fields []string) (*workItem, error) {
	var w workItem
	q := url.Values{}
	if len(fields) > 0 {
		q.Set("fields", strings.Join(fields, ","))
	}
	err := c.get(ctx, c.coreURL(proj, "_apis", "wit", "workitems", strconv.Itoa(id)), q, &w)
	return &w, err
}

// me is who the credential signs in as.
func (c *client) me(ctx context.Context) (string, error) {
	var out struct {
		AuthenticatedUser struct {
			ID string `json:"id"`
		} `json:"authenticatedUser"`
	}
	if err := c.get(ctx, c.coreURL("", "_apis", "connectionData"), nil, &out); err != nil {
		return "", err
	}
	return out.AuthenticatedUser.ID, nil
}

// post sends a JSON body and decodes the answer.
func (c *client) post(ctx context.Context, u string, body, out any) error {
	_, err := c.do(ctx, request{method: http.MethodPost, url: u, body: body}, out)
	return err
}

func (c *client) patch(ctx context.Context, u string, body, out any, contentType string) error {
	_, err := c.do(ctx, request{method: http.MethodPatch, url: u, body: body, contentType: contentType}, out)
	return err
}
