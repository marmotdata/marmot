package atlassian

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxSearchPages bounds how often a search asks for more in place of hits only some may see.
	maxSearchPages = 5
	// commentsWithLimited is how many comments are read when some of the newest are for a role or group only.
	commentsWithLimited = 100
	// issuesPerSearch and hitsPerSearch are how many a search asks for at once, whatever limit it was given: a page as long as the limit would show how many hidden hits stand before an open one.
	issuesPerSearch = 100
	hitsPerSearch   = 25
	// searchReaders, maxSearchReads and maxSearchTime bound what a page search spends on telling who may view its hits.
	searchReaders  = 4
	maxSearchReads = 250
	maxSearchTime  = 30 * time.Second
	stoppedEarly   = "The search stopped early, so there may be more. Make the query narrower to see it."
)

// read answers a read tool. Summaries, descriptions, comments, titles and excerpts are written by people, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		target   string
		kind     pluginsdk.TargetKind
		output   any
		warnings []string
		err      error
	)
	switch req.Tool {
	case toolGetIssue:
		target, kind = "issue/"+req.StringParam("issue_key"), kindIssue
		output, err = e.getIssue(ctx, req)
	case toolSearchIssues:
		target, kind = "jira", kindIssue
		output, warnings, err = e.searchIssues(ctx, req)
	case toolSearchPages:
		target, kind = "confluence", kindPage
		output, warnings, err = e.searchPages(ctx, req)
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
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Warnings: warnings, Untrusted: true}, nil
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
	if parent := e.openParent(ctx, is); parent != "" {
		issue["parent"] = parent
	}
	comments := []map[string]any{}
	if n > 0 {
		found, err := e.comments(ctx, is.Key, n)
		if err != nil {
			return nil, err
		}
		comments = found
	}
	return map[string]any{"issue": issue, "comments": comments}, nil
}

// comments reads an issue's newest comments without those only a role or group may see. When there are such comments it asks once more for a longer list, so the answer holds as many as were asked for.
func (e *engine) comments(ctx context.Context, key string, n int64) ([]map[string]any, error) {
	comments := []map[string]any{}
	for _, size := range []int64{n, commentsWithLimited} {
		var out struct {
			Comments []struct {
				ID         string          `json:"id"`
				Author     *jiraUser       `json:"author"`
				Body       json.RawMessage `json:"body"`
				Created    string          `json:"created"`
				Visibility json.RawMessage `json:"visibility"`
			} `json:"comments"`
		}
		q := url.Values{"orderBy": {"-created"}, "maxResults": {strconv.FormatInt(size, 10)}}
		if err := e.c.get(ctx, e.c.jira, issuePath(key)+"/comment", q, &out); err != nil {
			return nil, err
		}
		comments = comments[:0]
		limited := false
		for _, c := range out.Comments {
			if v := string(c.Visibility); v != "" && v != "null" {
				limited = true
				continue
			}
			if int64(len(comments)) == n {
				break
			}
			comments = append(comments, map[string]any{
				"id": c.ID, "author": c.Author.name(), "created": c.Created,
				"text": capText(strings.TrimSpace(adfToMarkdown(c.Body)), maxCommentRead),
			})
		}
		if !limited || int64(len(comments)) == n {
			break
		}
	}
	return comments, nil
}

func (e *engine) searchIssues(ctx context.Context, req pluginsdk.ToolRequest) (any, []string, error) {
	if len(e.tools.JiraProjects) == 0 {
		return nil, nil, fmt.Errorf("every Jira project is %w: allow some in tools.jira_projects", ErrOutOfScope)
	}
	jql, err := boundQuery("project in ("+quoteList(e.tools.JiraProjects)+")", req.StringParam("jql"), "ORDER BY updated DESC")
	if err != nil {
		return nil, nil, err
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultIssueHits
	}
	q := url.Values{"jql": {jql}, "maxResults": {strconv.Itoa(issuesPerSearch)}, "fields": {"summary,status,issuetype,priority,assignee,updated,project," + issueLimitFields}}
	issues := []map[string]any{}
	var warnings []string
	for page := 1; ; page++ {
		var out struct {
			Issues        []toolIssue `json:"issues"`
			NextPageToken string      `json:"nextPageToken"`
		}
		if err := e.c.get(ctx, e.c.jira, "/rest/api/3/search/jql", q, &out); err != nil {
			return nil, nil, err
		}
		for i := range out.Issues {
			is := &out.Issues[i]
			// The bound is Jira's to enforce; this keeps an issue outside it out of the answer whatever Jira returns.
			if is.Fields.limited() || !e.tools.projectAllowed(is.projectKey()) || int64(len(issues)) == limit {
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
		if int64(len(issues)) == limit || out.NextPageToken == "" {
			break
		}
		if page == maxSearchPages {
			warnings = append(warnings, stoppedEarly)
			break
		}
		q.Set("nextPageToken", out.NextPageToken)
	}
	return map[string]any{"jql": jql, "issues": issues}, warnings, nil
}

// unhighlight drops the markers Confluence search wraps around matched words.
var unhighlight = strings.NewReplacer("@@@hl@@@", "", "@@@endhl@@@", "")

func (e *engine) searchPages(ctx context.Context, req pluginsdk.ToolRequest) (any, []string, error) {
	if len(e.tools.ConfluenceSpaces) == 0 {
		return nil, nil, fmt.Errorf("every Confluence space is %w: allow some in tools.confluence_spaces", ErrOutOfScope)
	}
	cql, err := boundQuery("space in ("+quoteList(e.tools.ConfluenceSpaces)+")", req.StringParam("cql"), "")
	if err != nil {
		return nil, nil, err
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultPageHits
	}
	q := url.Values{"cql": {cql}, "limit": {strconv.Itoa(hitsPerSearch)}, "excerpt": {"highlight"}, "expand": {"content.space,content.container"}}
	limits := newRestrictions(e.c)
	limits.readers, limits.maxReads = searchReaders, maxSearchReads
	reading, cancel := context.WithTimeout(ctx, maxSearchTime)
	defer cancel()
	results := []map[string]any{}
	var warnings []string
	unread, atOnce := false, int64(searchReaders)
	for page := 1; ; page++ {
		var out struct {
			Results []pageHit `json:"results"`
			Links   struct {
				Next string `json:"next"`
			} `json:"_links"`
		}
		if err := e.c.get(ctx, e.c.confluence, "/wiki/rest/api/search", q, &out); err != nil {
			return nil, nil, err
		}
		hits := slices.DeleteFunc(out.Results, func(r pageHit) bool {
			return r.Content == nil || r.Content.Space == nil || !e.tools.spaceAllowed(r.Content.Space.Key)
		})
		// Each hit may take several requests, so no more are looked into than there are places left, and more at a time only once some were left out.
		for len(hits) > 0 && int64(len(results)) < limit && !limits.stopped {
			some := hits[:min(int64(len(hits)), max(limit-int64(len(results)), atOnce))]
			atOnce *= 2
			hits = hits[len(some):]
			open, missed := openHits(reading, limits, some)
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			unread = unread || missed
			for _, r := range open[:min(int64(len(open)), limit-int64(len(results)))] {
				results = append(results, map[string]any{
					"id": r.Content.ID, "type": r.Content.Type, "status": r.Content.Status, "space": r.Content.Space.Key,
					"title": oneLine(unhighlight.Replace(r.Title)), "url": e.pageLink(r.URL), "last_modified": r.LastModified,
					"excerpt": capText(oneLine(unhighlight.Replace(r.Excerpt)), maxCommentRead),
				})
			}
		}
		next := nextCursor(out.Links.Next)
		if int64(len(results)) == limit || next == "" && !limits.stopped {
			break
		}
		if page == maxSearchPages || limits.stopped {
			warnings = append(warnings, stoppedEarly)
			break
		}
		q.Set("cursor", next)
	}
	// What could not be read of one hit goes to the log only, since the answer would tell of a match that is left out.
	if unread || len(limits.refused) > 0 {
		log.Warn().Strs("scopes", slices.Sorted(maps.Keys(limits.refused))).Msg("A search left out pages, because Confluence did not say who may view them. Any scopes named here may be missing from the connection")
	}
	if len(results) == 0 && !limits.stopped {
		missing, err := e.mayNotTellReaders(reading)
		if err != nil {
			return nil, nil, err
		}
		if missing != "" {
			warnings = append(warnings, "Something may be missing, because the connection may not read who can view a page. It may lack a permission: it needs "+missing+".")
		}
	}
	return map[string]any{"cql": cql, "results": results}, warnings, nil
}

// mayNotTellReaders names the scopes the connection lacks to read who may view pages. It asks about content that has nothing to do with the search, so that the answer is the same whether something was left out or nothing matched.
func (e *engine) mayNotTellReaders(ctx context.Context) (string, error) {
	limits := newRestrictions(e.c)
	var list struct {
		Results []confluencePage `json:"results"`
	}
	a := limits.ask(ctx, "page", "/wiki/api/v2/pages", url.Values{"limit": {"1"}}, &list)
	if a == accessOpen && len(list.Results) > 0 {
		a = limits.readDirect(ctx, pageNode(list.Results[0]))
	}
	// Without the scope Confluence refuses any ID, and with it there is nothing under this one.
	for _, kind := range []string{"folder", "whiteboard", "database"} {
		limits.ask(ctx, kind, treeNode{kind: kind, id: "0"}.path(), nil, nil)
	}
	if len(limits.refused) > 0 {
		return andList(slices.Sorted(maps.Keys(limits.refused))), nil
	}
	if a == accessUnread {
		return "", errAccessUnread
	}
	return "", nil
}

// andList writes names as a, b and c.
func andList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

type contentRef struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

type pageHit struct {
	Content *struct {
		contentRef
		Status string `json:"status"`
		Space  *struct {
			Key string `json:"key"`
		} `json:"space"`
		// Container is the page or blog post an attachment or comment is on. For a page it is the space, whose ID is a number.
		Container json.RawMessage `json:"container"`
	} `json:"content"`
	Title        string `json:"title"`
	Excerpt      string `json:"excerpt"`
	URL          string `json:"url"`
	LastModified string `json:"lastModified"`
}

// holder is the content whose restrictions hold for a hit: itself, or what an attachment or comment is on.
func (r *pageHit) holder() contentRef {
	if r.Content.Type != "attachment" && r.Content.Type != "comment" {
		return r.Content.contentRef
	}
	var on contentRef
	if err := json.Unmarshal(r.Content.Container, &on); err != nil {
		return contentRef{}
	}
	return on
}

// openHits keeps the hits everyone in their space may view, by the same check as discovery, and reports whether that could not be told of some.
func openHits(ctx context.Context, limits *restrictions, hits []pageHit) ([]pageHit, bool) {
	on := make([]contentRef, len(hits))
	for i := range hits {
		on[i] = hits[i].holder()
	}
	who := limits.ofHits(ctx, on)
	var open []pageHit
	unread := false
	for i, r := range hits {
		switch who[on[i].ID] {
		case accessOpen:
			open = append(open, r)
		case accessUnread:
			unread = true
		}
	}
	return open, unread
}
