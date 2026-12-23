package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// issueKeyMarker prefixes the hidden key open_issue writes into each
	// issue, the way a fingerprint names a pull request's branch.
	issueKeyMarker = "<!-- marmot-issue: "
	// maxOwnIssues bounds how many of the token's most recent issues are
	// searched for an issue already opened for the same key.
	maxOwnIssues = 300
)

func issueWriteSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolOpenIssue,
			Version: 2,
			Title:   "Open an issue",
			Description: "Opens an issue. Each request is opened once: with a fingerprint, every request for that finding names one issue, so an open one is returned and nothing changes, and a closed one refuses the request. " +
				"Undone by closing the issue.",
			Targets: []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				repoParam,
				{Name: "title", Description: "Issue title", Type: pluginsdk.ParamString, Required: true, MaxLength: 256},
				{Name: "body", Description: "Markdown. One short paragraph saying what is wrong and why it matters, then links to the evidence (assets, lineage, runs). No raw query rows. @-mentions, words that close an issue and commands to bots in it do nothing, and Marmot adds its own footer", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "fingerprint", Description: "Names the finding this issue reports. With it, every request for one finding uses one issue: if it is open it is returned and nothing changes, and if it was closed the request is refused", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: `^[a-z0-9-]{8,64}$`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCloseIssue,
		},
		{
			Name:          toolCloseIssue,
			Version:       1,
			Title:         "Close an issue",
			Description:   "Closes an open issue the plugin opened, as not planned.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{repoParam, issueNumberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolReopenIssue,
		},
		{
			// Only here because close_issue is reversible.
			Name:          toolReopenIssue,
			Version:       1,
			Title:         "Reopen an issue",
			Description:   "Reopens a closed issue the plugin opened.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{repoParam, issueNumberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCloseIssue,
		},
		{
			Name:        toolCommentIssue,
			Version:     2,
			Title:       "Comment on an issue",
			Description: "Adds a comment to an open issue, not a pull request. Undone by deleting the comment, though notifications already sent stay sent.",
			Targets:     []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				repoParam, issueNumberParam,
				{Name: "body", Description: "Markdown. Short and specific. @-mentions, words that close an issue and commands to bots in it do nothing, and Marmot adds its own footer", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteIssueComment,
		},
		{
			// Only here as comment_on_issue's inverse.
			Name:          toolDeleteIssueComment,
			Version:       1,
			Title:         "Delete an issue comment",
			Description:   "Deletes an issue comment the plugin posted, recognised by the marker it adds to each and by its author. Undone by posting the same text again, as a new comment.",
			Targets:       []pluginsdk.TargetKind{kindComment},
			Params:        []pluginsdk.ToolParam{repoParam, commentIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCommentIssue,
		},
	}
}

func (e *engine) getIssue(ctx context.Context, r *repository, number int64) (*issue, error) {
	var is issue
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/issues/"+strconv.FormatInt(number, 10), nil, nil, &is); err != nil {
		return nil, fmt.Errorf("reading issue %s#%d: %w", r.FullName, number, err)
	}
	return &is, nil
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

func issueState(is *issue) map[string]any {
	return map[string]any{"number": is.Number, "url": is.HTMLURL, "title": is.Title, "state": is.State}
}

// isOwnIssue reports whether the plugin opened an issue: written by the
// token's identity and carrying the plugin's marker, which on its own
// anyone could paste.
func isOwnIssue(is *issue, login string) bool {
	return is.PullRequest == nil && strings.EqualFold(is.User.Login, login) && strings.Contains(is.Body, commentMarker)
}

func (e *engine) openIssue(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	// Without knowing who the plugin writes as, it cannot tell its issues
	// from anyone's, so it cannot avoid opening a duplicate.
	login, err := e.ownLogin(ctx)
	if err != nil {
		return nil, fmt.Errorf("cannot check for an issue already open: %w", err)
	}
	key := issueKey(req)
	marker := issueKeyMarker + key + " -->"
	fullName := e.config.Owner + "/" + r.Name
	own, err := getPaged[issue](ctx, e.client, repoPath(e.config.Owner, r.Name)+"/issues",
		url.Values{"creator": {login}, "state": {"all"}, "sort": {"created"}, "direction": {"desc"}}, maxOwnIssues)
	if err != nil {
		return nil, fmt.Errorf("looking for issues already opened: %w", err)
	}
	for i := range own {
		is := &own[i]
		if !isOwnIssue(is, login) || !strings.Contains(is.Body, marker) {
			continue
		}
		target := fmt.Sprintf("%s#%d", fullName, is.Number)
		if is.State != "open" {
			return nil, fmt.Errorf("this was already reported and closed as %s; reopen that issue rather than reporting it again", target)
		}
		state := issueState(is)
		return &prepared{
			target:       target,
			kind:         kindIssue,
			summary:      fmt.Sprintf("Nothing to change: already reported as #%d on %s", is.Number, fullName),
			before:       state,
			after:        state,
			precondition: fmt.Sprintf("open#%d", is.Number),
			run: func(context.Context) (any, *pluginsdk.ToolRequest, error) {
				return state, nil, nil
			},
		}, nil
	}

	title, text := req.StringParam("title"), req.StringParam("body")
	title = capText(inert(title), maxTitle)
	body := strings.TrimSpace(inert(text)) + footer("Reported", e.config.marmotRoot(), req.Origin) + "\n" + marker
	return &prepared{
		target:  fullName,
		kind:    kindIssue,
		summary: fmt.Sprintf("Open an issue on %s: %s", fullName, title),
		before:  map[string]any{},
		after:   map[string]any{"title": title, "body": body},
		diff:    "+ title: " + strconv.Quote(title) + "\n+ body: " + strconv.Quote(text) + "\n",
		// An issue opened for the key in the meantime changes the plan to
		// returning it, which no longer matches this.
		precondition: "new:" + key,
		warnings:     []string{"people watching the repository are notified when the issue is opened, and closing it later does not recall that"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var is issue
			if err := e.client.do(ctx, "POST", repoPath(e.config.Owner, r.Name)+"/issues", nil, map[string]string{"title": title, "body": body}, &is); err != nil {
				return nil, nil, fmt.Errorf("opening an issue on %s: %w", fullName, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: toolCloseIssue, Params: map[string]any{"repo": r.Name, "number": int64(is.Number)}}
			return issueState(&is), undo, nil
		},
	}, nil
}

func (e *engine) setIssueState(ctx context.Context, r *repository, req pluginsdk.ToolRequest, want string) (*prepared, error) {
	number, _ := req.IntParam("number")
	is, err := e.getIssue(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	if is.PullRequest != nil {
		return nil, fmt.Errorf("%s is a pull request; use %s or %s", target, toolClosePullRequest, toolReopenPullRequest)
	}
	login, err := e.ownLogin(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s is %w", target, err)
	}
	if !isOwnIssue(is, login) {
		return nil, fmt.Errorf("%s is %w: it was opened by %s, or has no Marmot marker", target, ErrNotOurs, is.User.Login)
	}
	if is.State == want {
		return nil, fmt.Errorf("%s is already %s", target, want)
	}
	verb, inverse, reason := "Close", toolReopenIssue, "not_planned"
	if want == "open" {
		verb, inverse, reason = "Reopen", toolCloseIssue, "reopened"
	}
	return &prepared{
		target:       target,
		kind:         kindIssue,
		summary:      fmt.Sprintf("%s %s", verb, target),
		before:       map[string]string{"state": is.State},
		after:        map[string]string{"state": want},
		diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", is.State, want),
		precondition: is.State + "@" + is.UpdatedAt.UTC().Format(time.RFC3339),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var updated issue
			if err := e.client.do(ctx, "PATCH", repoPath(e.config.Owner, r.Name)+"/issues/"+strconv.FormatInt(number, 10), nil, map[string]string{"state": want, "state_reason": reason}, &updated); err != nil {
				return nil, nil, fmt.Errorf("setting %s %s: %w", target, want, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "number": number}}
			return map[string]string{"state": updated.State}, undo, nil
		},
	}, nil
}

func (e *engine) commentOnIssue(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	number, _ := req.IntParam("number")
	is, err := e.getIssue(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	switch {
	case is.PullRequest != nil:
		return nil, fmt.Errorf("%s is a pull request; use %s", target, toolComment)
	case is.State != "open":
		return nil, fmt.Errorf("%s is %s; only open issues take comments", target, is.State)
	case is.Locked:
		return nil, fmt.Errorf("%s is locked", target)
	}
	text := req.StringParam("body")
	body := inert(text) + footer("Posted", e.config.marmotRoot(), req.Origin)
	return &prepared{
		target:  target,
		kind:    kindIssue,
		summary: fmt.Sprintf("Comment on %s", target),
		before:  map[string]any{"state": is.State},
		after:   map[string]any{"state": is.State, "comment": body},
		diff:    "+ comment: " + strconv.Quote(text) + "\n",
		// Anything said on the issue since the plan may make the comment
		// wrong or redundant.
		precondition: is.State + "@" + is.UpdatedAt.UTC().Format(time.RFC3339),
		warnings:     []string{"people watching the issue are notified when the comment is posted, and deleting it later does not recall that"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var c issueComment
			if err := e.client.do(ctx, "POST", repoPath(e.config.Owner, r.Name)+"/issues/"+strconv.FormatInt(number, 10)+"/comments", nil, map[string]string{"body": body}, &c); err != nil {
				return nil, nil, fmt.Errorf("commenting on %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: toolDeleteIssueComment, Params: map[string]any{"repo": r.Name, "comment_id": c.ID}}
			return map[string]any{"comment_id": c.ID, "url": c.HTMLURL}, undo, nil
		},
	}, nil
}

func (e *engine) deleteIssueComment(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	id, _ := req.IntParam("comment_id")
	repo := repoPath(e.config.Owner, r.Name)
	var c issueComment
	if err := e.client.do(ctx, "GET", repo+"/issues/comments/"+strconv.FormatInt(id, 10), nil, nil, &c); err != nil {
		return nil, fmt.Errorf("reading comment %d: %w", id, err)
	}
	target := fmt.Sprintf("%s/%s comment %d", e.config.Owner, r.Name, id)
	issueURL, err := url.Parse(c.IssueURL)
	m := issueNumber.FindStringSubmatch(c.IssueURL)
	if err != nil || m == nil || !strings.HasSuffix(issueURL.Path, repo+"/issues/"+m[1]) {
		return nil, fmt.Errorf("%s is not on an issue of this repository", target)
	}
	number, _ := strconv.ParseInt(m[1], 10, 64)
	is, err := e.getIssue(ctx, r, number)
	if err != nil {
		return nil, err
	}
	if is.PullRequest != nil {
		return nil, fmt.Errorf("%s is on a pull request; use %s", target, toolDeleteComment)
	}
	if !strings.HasSuffix(strings.TrimSpace(c.Body), commentMarker) {
		return nil, fmt.Errorf("%s is %w: it has no Marmot marker", target, ErrNotOurs)
	}
	if err := e.checkCommentAuthor(ctx, &c); err != nil {
		return nil, fmt.Errorf("%s is %w", target, err)
	}
	text := withoutFooter(c.Body)
	return &prepared{
		target:       target,
		kind:         kindComment,
		summary:      fmt.Sprintf("Delete %s on issue #%d", target, number),
		before:       map[string]any{"comment": c.Body},
		after:        map[string]any{},
		diff:         "- comment: " + strconv.Quote(text) + "\n",
		precondition: c.UpdatedAt.UTC().Format(time.RFC3339Nano),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			if err := e.client.do(ctx, "DELETE", repo+"/issues/comments/"+strconv.FormatInt(id, 10), nil, nil, nil); err != nil {
				return nil, nil, fmt.Errorf("deleting %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: toolCommentIssue, Params: map[string]any{"repo": r.Name, "number": number, "body": asWritten(text)}}
			return map[string]any{}, undo, nil
		},
	}, nil
}
