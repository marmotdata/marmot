package atlassian

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// read answers a read tool. Summaries, descriptions, comments, titles and excerpts are written by people, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		target string
		kind   pluginsdk.TargetKind
		output any
		err    error
	)
	switch req.Tool {
	case toolGetIssue:
		target, kind = "issue/"+req.StringParam("issue_key"), kindIssue
		output, err = e.getIssue(ctx, req)
	case toolSearchIssues:
		target, kind = "jira", kindIssue
		output, err = e.searchIssues(ctx, req)
	case toolSearchPages:
		target, kind = "confluence", kindPage
		output, err = e.searchPages(ctx, req)
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Untrusted: true}, nil
}

func (e *engine) getIssue(ctx context.Context, req pluginsdk.ToolRequest) (any, error) {
	is, err := e.scopedIssue(ctx, req.StringParam("issue_key"), "summary,description,status,issuetype,priority,assignee,reporter,labels,created,parent", nil)
	if err != nil {
		return nil, err
	}
	n, ok := req.IntParam("comments")
	if !ok {
		n = defaultComments
	}
	f := &is.Fields
	issue := map[string]any{
		"key": is.Key, "project": is.projectKey(), "summary": oneLine(f.Summary), "status": is.statusName(),
		"assignee": "", "assignee_account_id": "", "reporter": f.Reporter.name(), "labels": nonNil(f.Labels),
		"created": f.Created, "updated": f.Updated, "url": e.c.site + "/browse/" + url.PathEscape(is.Key),
		"description": capText(strings.TrimSpace(adfToMarkdown(f.Description)), maxDescriptionRead),
	}
	if f.Status != nil {
		issue["status_category"] = f.Status.StatusCategory.Key
	}
	if f.IssueType != nil {
		issue["issue_type"] = f.IssueType.Name
	}
	if f.Priority != nil {
		issue["priority"] = f.Priority.Name
	}
	if f.Assignee != nil {
		issue["assignee"], issue["assignee_account_id"] = f.Assignee.name(), f.Assignee.AccountID
	}
	if f.Parent != nil {
		issue["parent"] = f.Parent.Key
	}
	comments := []map[string]any{}
	if n > 0 {
		var out struct {
			Comments []struct {
				ID      string          `json:"id"`
				Author  *jiraUser       `json:"author"`
				Body    json.RawMessage `json:"body"`
				Created string          `json:"created"`
			} `json:"comments"`
		}
		q := url.Values{"orderBy": {"-created"}, "maxResults": {strconv.FormatInt(n, 10)}}
		if err := e.c.get(ctx, e.c.jira, issuePath(is.Key)+"/comment", q, &out); err != nil {
			return nil, err
		}
		for i, c := range out.Comments {
			if int64(i) == n {
				break
			}
			comments = append(comments, map[string]any{
				"id": c.ID, "author": c.Author.name(), "created": c.Created,
				"text": capText(strings.TrimSpace(adfToMarkdown(c.Body)), maxCommentRead),
			})
		}
	}
	return map[string]any{"issue": issue, "comments": comments}, nil
}

func (e *engine) searchIssues(ctx context.Context, req pluginsdk.ToolRequest) (any, error) {
	if len(e.tools.JiraProjects) == 0 {
		return nil, fmt.Errorf("every Jira project is %w: allow some in tools.jira_projects", ErrOutOfScope)
	}
	jql, err := boundQuery("project in ("+quoteList(e.tools.JiraProjects)+")", req.StringParam("jql"), "ORDER BY updated DESC")
	if err != nil {
		return nil, err
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultIssueHits
	}
	q := url.Values{"jql": {jql}, "maxResults": {strconv.FormatInt(limit, 10)}, "fields": {"summary,status,issuetype,priority,assignee,updated,project"}}
	var out struct {
		Issues []toolIssue `json:"issues"`
	}
	if err := e.c.get(ctx, e.c.jira, "/rest/api/3/search/jql", q, &out); err != nil {
		return nil, err
	}
	issues := []map[string]any{}
	for i := range out.Issues {
		is := &out.Issues[i]
		// The bound is Jira's to enforce; this keeps an issue outside it out of the answer whatever Jira returns.
		if !e.tools.projectAllowed(is.projectKey()) || int64(len(issues)) == limit {
			continue
		}
		hit := map[string]any{"key": is.Key, "summary": oneLine(is.Fields.Summary), "status": is.statusName(), "assignee": is.Fields.Assignee.name(), "updated": is.Fields.Updated, "url": e.c.site + "/browse/" + url.PathEscape(is.Key)}
		if is.Fields.IssueType != nil {
			hit["issue_type"] = is.Fields.IssueType.Name
		}
		if is.Fields.Priority != nil {
			hit["priority"] = is.Fields.Priority.Name
		}
		issues = append(issues, hit)
	}
	return map[string]any{"jql": jql, "issues": issues}, nil
}

// unhighlight drops the markers Confluence search wraps around matched words.
var unhighlight = strings.NewReplacer("@@@hl@@@", "", "@@@endhl@@@", "")

func (e *engine) searchPages(ctx context.Context, req pluginsdk.ToolRequest) (any, error) {
	if len(e.tools.ConfluenceSpaces) == 0 {
		return nil, fmt.Errorf("every Confluence space is %w: allow some in tools.confluence_spaces", ErrOutOfScope)
	}
	cql, err := boundQuery("space in ("+quoteList(e.tools.ConfluenceSpaces)+")", req.StringParam("cql"), "")
	if err != nil {
		return nil, err
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultPageHits
	}
	q := url.Values{"cql": {cql}, "limit": {strconv.FormatInt(limit, 10)}, "excerpt": {"highlight"}, "expand": {"content.space"}}
	var out struct {
		Results []struct {
			Content *struct {
				ID     string `json:"id"`
				Type   string `json:"type"`
				Status string `json:"status"`
				Space  *struct {
					Key string `json:"key"`
				} `json:"space"`
			} `json:"content"`
			Title        string `json:"title"`
			Excerpt      string `json:"excerpt"`
			URL          string `json:"url"`
			LastModified string `json:"lastModified"`
		} `json:"results"`
	}
	if err := e.c.get(ctx, e.c.confluence, "/wiki/rest/api/search", q, &out); err != nil {
		return nil, err
	}
	results := []map[string]any{}
	for _, r := range out.Results {
		if r.Content == nil || r.Content.Space == nil || !e.tools.spaceAllowed(r.Content.Space.Key) || int64(len(results)) == limit {
			continue
		}
		results = append(results, map[string]any{
			"id": r.Content.ID, "type": r.Content.Type, "status": r.Content.Status, "space": r.Content.Space.Key,
			"title": oneLine(unhighlight.Replace(r.Title)), "url": e.pageLink(r.URL), "last_modified": r.LastModified,
			"excerpt": capText(oneLine(unhighlight.Replace(r.Excerpt)), maxCommentRead),
		})
	}
	return map[string]any{"cql": cql, "results": results}, nil
}
