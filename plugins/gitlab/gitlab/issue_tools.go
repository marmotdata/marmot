package gitlab

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// issueKeyMarker prefixes the hidden key open_issue writes into each
	// issue, so a request for the same finding finds its issue again.
	issueKeyMarker = "<!-- marmot-issue: "
	// maxOwnIssues bounds how many of the token user's most recent issues
	// in the project are searched for one already opened for the same key.
	maxOwnIssues = 300
)

// toolIssue is an issue as the tools read it.
type toolIssue struct {
	IID          int64  `json:"iid"`
	ProjectID    int64  `json:"project_id"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	State        string `json:"state"`
	WebURL       string `json:"web_url"`
	UpdatedAt    string `json:"updated_at"`
	Locked       bool   `json:"discussion_locked"`
	Confidential *bool  `json:"confidential"`
	Author       struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"author"`
}

// toolMergeRequest is a merge request as the tools read it.
type toolMergeRequest struct {
	IID       int64  `json:"iid"`
	Title     string `json:"title"`
	State     string `json:"state"`
	WebURL    string `json:"web_url"`
	UpdatedAt string `json:"updated_at"`
	Locked    bool   `json:"discussion_locked"`
}

type note struct {
	ID int64 `json:"id"`
}

func projectPath(p *project) string { return "/projects/" + strconv.Itoa(p.ID) }

// getIssue reads an issue. A confidential one is refused in the words for one that is not there, unless the same run opened it, such as in a project whose issues start out confidential.
func (e *engine) getIssue(ctx context.Context, p *project, iid int64, origin string) (*toolIssue, error) {
	var is toolIssue
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/issues/"+strconv.FormatInt(iid, 10), nil, nil, &is); err != nil && statusOf(err) != http.StatusNotFound {
		return nil, fmt.Errorf("reading issue %s#%d: %w", p.PathWithNamespace, iid, err)
	} else if err != nil || confidential(is.Confidential) && !e.openedBy(ctx, &is, origin) {
		return nil, fmt.Errorf("issue %s#%d: %w", p.PathWithNamespace, iid, ErrNotFound)
	}
	return &is, nil
}

// openedBy reports whether the plugin opened an issue for a run: the token's user wrote it, and it carries the run's footer.
func (e *engine) openedBy(ctx context.Context, is *toolIssue, origin string) bool {
	if !runIDPattern.MatchString(strings.TrimPrefix(origin, pluginsdk.TaskRunOrigin)) || !strings.Contains(is.Description, footer(e.config.marmotRoot(), origin)) {
		return false
	}
	var me struct {
		ID int64 `json:"id"`
	}
	return e.client.do(ctx, http.MethodGet, "/user", nil, nil, &me) == nil && me.ID != 0 && me.ID == is.Author.ID
}

// issueKey names what open_issue was asked for: the fingerprint, or else a
// hash of the request, so executing one request twice finds its issue
// rather than opening a second.
func issueKey(req pluginsdk.ToolRequest) string {
	if fp := req.StringParam("fingerprint"); fp != "" {
		return fp
	}
	params, _ := json.Marshal(req.Params)
	sum := sha256.Sum256([]byte(req.Origin + "\x00" + string(params)))
	return "request-" + hex.EncodeToString(sum[:])[:16]
}

func issueState(is *toolIssue) map[string]any {
	return map[string]any{"iid": is.IID, "url": is.WebURL, "title": oneLine(is.Title), "state": is.State}
}

func (e *engine) openIssue(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*prepared, error) {
	// Without knowing who the plugin writes as, it cannot tell its issues
	// from anyone's, so it cannot avoid opening a duplicate.
	var me struct {
		ID int64 `json:"id"`
	}
	if err := e.client.do(ctx, http.MethodGet, "/user", nil, nil, &me); err != nil || me.ID == 0 {
		return nil, fmt.Errorf("cannot check for an issue already open: reading the token's user: %w", err)
	}
	key := issueKey(req)
	marker := issueKeyMarker + key + " -->"
	own, err := getPaged[toolIssue](ctx, e.client, projectPath(p)+"/issues",
		url.Values{"author_id": {strconv.FormatInt(me.ID, 10)}, "state": {"all"}, "order_by": {"created_at"}, "sort": {"desc"}}, maxOwnIssues)
	if err != nil {
		return nil, fmt.Errorf("looking for issues already opened: %w", err)
	}
	for i := range own {
		is := &own[i]
		if is.Author.ID != me.ID || !strings.Contains(is.Description, commentMarker) || !strings.Contains(is.Description, marker) {
			continue
		}
		if confidential(is.Confidential) {
			// Reporting it again would open to everyone what somebody made confidential.
			return nil, fmt.Errorf("an issue for this cannot be opened through Marmot; open it in GitLab")
		}
		target := fmt.Sprintf("%s#%d", p.PathWithNamespace, is.IID)
		if is.State != "opened" {
			return nil, fmt.Errorf("this was already reported and closed as %s; reopen that issue rather than reporting it again", target)
		}
		state := issueState(is)
		return &prepared{
			target:       target,
			kind:         kindIssue,
			summary:      fmt.Sprintf("Nothing to change: already reported as #%d on %s", is.IID, p.PathWithNamespace),
			before:       state,
			after:        state,
			precondition: fmt.Sprintf("open#%d", is.IID),
			run: func(context.Context) (any, *pluginsdk.ToolRequest, error) {
				return state, nil, nil
			},
		}, nil
	}

	title, text := req.StringParam("title"), req.StringParam("description")
	safeTitle := inert(oneLine(title))
	if safeTitle == "" {
		return nil, fmt.Errorf("title is empty")
	}
	description := inert(strings.TrimSpace(text)) + footer(e.config.marmotRoot(), req.Origin) + "\n" + marker
	return &prepared{
		target:  p.PathWithNamespace,
		kind:    kindIssue,
		summary: fmt.Sprintf("Open an issue on %s: %s", p.PathWithNamespace, safeTitle),
		before:  map[string]any{},
		after:   map[string]any{"title": safeTitle, "description": description},
		diff:    "+ title: " + strconv.Quote(safeTitle) + "\n+ description: " + strconv.Quote(text) + "\n",
		// An issue opened for the key in the meantime changes the plan to
		// returning it, which no longer matches this.
		precondition: "new:" + key,
		warnings:     []string{"people watching the project are notified when the issue is opened, and closing it later does not recall that"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var is toolIssue
			if err := e.client.do(ctx, http.MethodPost, projectPath(p)+"/issues", nil, map[string]string{"title": safeTitle, "description": description}, &is); err != nil {
				return nil, nil, fmt.Errorf("opening an issue on %s: %w", p.PathWithNamespace, err)
			}
			if is.IID == 0 {
				return nil, nil, fmt.Errorf("GitLab did not return the issue it opened on %s", p.PathWithNamespace)
			}
			undo := &pluginsdk.ToolRequest{Tool: toolCloseIssue, Params: map[string]any{
				"project": p.PathWithNamespace, "iid": is.IID, "receipt": receipt(e.receiptKey, e.host, int64(p.ID), is.IID),
			}}
			return issueState(&is), undo, nil
		},
	}, nil
}

func (e *engine) setIssueState(ctx context.Context, p *project, req pluginsdk.ToolRequest, want string) (*prepared, error) {
	iid, _ := req.IntParam("iid")
	target := fmt.Sprintf("%s#%d", p.PathWithNamespace, iid)
	// The receipt is checked before the issue is read, so an issue the
	// tools did not open is never looked at.
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(receipt(e.receiptKey, e.host, int64(p.ID), iid))) {
		return nil, fmt.Errorf("%s is %w: the receipt does not match", target, ErrNotOurs)
	}
	is, err := e.getIssue(ctx, p, iid, req.Origin)
	if err != nil {
		return nil, err
	}
	if is.State == want {
		return nil, fmt.Errorf("%s is already %s", target, want)
	}
	verb, inverse, event := "Close", toolReopenIssue, "close"
	if want == "opened" {
		verb, inverse, event = "Reopen", toolCloseIssue, "reopen"
	}
	return &prepared{
		target:       target,
		kind:         kindIssue,
		summary:      fmt.Sprintf("%s %s", verb, target),
		before:       map[string]string{"state": is.State},
		after:        map[string]string{"state": want},
		diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", is.State, want),
		precondition: is.State + "@" + is.UpdatedAt,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var updated toolIssue
			if err := e.client.do(ctx, http.MethodPut, projectPath(p)+"/issues/"+strconv.FormatInt(iid, 10), nil, map[string]string{"state_event": event}, &updated); err != nil {
				return nil, nil, fmt.Errorf("setting %s %s: %w", target, want, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"project": p.PathWithNamespace, "iid": iid, "receipt": req.StringParam("receipt")}}
			return map[string]string{"state": updated.State}, undo, nil
		},
	}, nil
}

func (e *engine) commentOnIssue(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*prepared, error) {
	iid, _ := req.IntParam("iid")
	is, err := e.getIssue(ctx, p, iid, req.Origin)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s#%d", p.PathWithNamespace, iid)
	switch {
	case is.State != "opened":
		return nil, fmt.Errorf("%s is %s; only open issues take comments", target, is.State)
	case is.Locked:
		return nil, fmt.Errorf("%s has its discussion locked", target)
	}
	return e.comment(target, kindIssue, is.State, is.UpdatedAt, is.WebURL, projectPath(p)+"/issues/"+strconv.FormatInt(iid, 10)+"/notes", req), nil
}

func (e *engine) commentOnMergeRequest(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*prepared, error) {
	iid, _ := req.IntParam("iid")
	path := projectPath(p) + "/merge_requests/" + strconv.FormatInt(iid, 10)
	var mr toolMergeRequest
	if err := e.client.do(ctx, http.MethodGet, path, nil, nil, &mr); err != nil {
		return nil, fmt.Errorf("reading merge request %s!%d: %w", p.PathWithNamespace, iid, err)
	}
	target := fmt.Sprintf("%s!%d", p.PathWithNamespace, iid)
	switch {
	case mr.State != "opened":
		return nil, fmt.Errorf("%s is %s; only open merge requests take comments", target, mr.State)
	case mr.Locked:
		return nil, fmt.Errorf("%s has its discussion locked", target)
	}
	return e.comment(target, kindMergeRequest, mr.State, mr.UpdatedAt, mr.WebURL, path+"/notes", req), nil
}

// comment posts a note, once the issue or merge request it goes on has
// been checked. Anything said there since the plan may make the comment
// wrong or redundant, so the precondition is its state and last update.
func (e *engine) comment(target string, kind pluginsdk.TargetKind, state, updatedAt, webURL, notesPath string, req pluginsdk.ToolRequest) *prepared {
	text := req.StringParam("body")
	body := inert(strings.TrimRight(text, "\n ")) + footer(e.config.marmotRoot(), req.Origin)
	return &prepared{
		target:       target,
		kind:         kind,
		summary:      fmt.Sprintf("Comment on %s", target),
		before:       map[string]any{"state": state},
		after:        map[string]any{"state": state, "comment": body},
		diff:         "+ comment: " + strconv.Quote(text) + "\n",
		precondition: state + "@" + updatedAt,
		warnings:     []string{"people following " + target + " may be notified when the comment is posted, and it cannot be taken back by the plugin"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var n note
			if err := e.client.do(ctx, http.MethodPost, notesPath, nil, map[string]string{"body": body}, &n); err != nil {
				return nil, nil, fmt.Errorf("commenting on %s: %w", target, err)
			}
			out := map[string]any{"note_id": n.ID}
			if webURL != "" && n.ID != 0 {
				out["url"] = webURL + "#note_" + strconv.FormatInt(n.ID, 10)
			}
			return out, nil, nil
		},
	}
}
