package sentry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// commentFooterPrefix starts the line the plugin appends to every comment it writes, naming what asked for it. delete_issue_comment refuses comments without it.
	commentFooterPrefix = "\n\n[Posted by Marmot, "
	defaultIssueLimit   = 25
	defaultReleaseLimit = 10
	// maxFrames, maxExceptions and the text caps bound get_issue's answer well inside pluginsdk.MaxReadOutputBytes.
	maxFrames     = 15
	maxExceptions = 5
	maxTitle      = 512
	maxMessage    = 2048
)

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
	now    func() time.Time
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-sentry/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config, origin: origin, now: s.clock}, nil
}

func (e *engine) footer() string {
	return commentFooterPrefix + e.origin + "]"
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only Execute calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target:       p.target,
		TargetKind:   p.kind,
		Summary:      p.summary,
		Before:       before,
		After:        after,
		Precondition: p.precondition,
		Warnings:     p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw. Sentry has no conditional writes, so the check is a fresh read just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	if spec.ReadOnly() {
		return e.read(ctx, req)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w (planned at %s, now %s)", p.target, ErrStale, req.Precondition, p.precondition)
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target:     p.target,
		TargetKind: p.kind,
		Summary:    p.summary,
		Before:     before,
		After:      after,
		Undo:       undo,
		Warnings:   p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	b, err := json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	return b, a, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolResolve:
		return e.setStatus(ctx, req, "unresolved", "resolved")
	case toolUnresolve:
		return e.setStatus(ctx, req, "resolved", "unresolved")
	case toolAssign:
		return e.assign(ctx, req)
	case toolIgnore:
		return e.ignore(ctx, req)
	case toolUnignore:
		return e.unignore(ctx, req)
	case toolComment:
		return e.comment(ctx, req)
	case toolDeleteComment:
		return e.deleteComment(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

type assignee struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type releaseRef struct {
	Version string `json:"version"`
}

type issue struct {
	ID            string         `json:"id"`
	ShortID       string         `json:"shortId"`
	Title         string         `json:"title"`
	Culprit       string         `json:"culprit"`
	Level         string         `json:"level"`
	Status        string         `json:"status"`
	Substatus     string         `json:"substatus"`
	Priority      string         `json:"priority"`
	Platform      string         `json:"platform"`
	Count         string         `json:"count"`
	UserCount     int64          `json:"userCount"`
	FirstSeen     string         `json:"firstSeen"`
	LastSeen      string         `json:"lastSeen"`
	NumComments   int64          `json:"numComments"`
	Permalink     string         `json:"permalink"`
	StatusDetails map[string]any `json:"statusDetails"`
	AssignedTo    *assignee      `json:"assignedTo"`
	Project       struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
		Name string `json:"name"`
	} `json:"project"`
	FirstRelease *releaseRef `json:"firstRelease"`
	LastRelease  *releaseRef `json:"lastRelease"`
	Activity     []activity  `json:"activity"`
}

type activity struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	DateCreated string         `json:"dateCreated"`
	Data        map[string]any `json:"data"`
}

func (i *issue) assigneeKey() string {
	if i.AssignedTo == nil || i.AssignedTo.ID == "" {
		return "none"
	}
	return i.AssignedTo.Type + ":" + i.AssignedTo.ID
}

func (i *issue) ignoreUntil() string {
	s, _ := i.StatusDetails["ignoreUntil"].(string)
	return s
}

// issueState is the precondition for a change to an issue: its status, substatus, assignee and how long it is ignored.
func issueState(i *issue) string {
	return fmt.Sprintf("%s/%s/%s/%s", i.Status, i.Substatus, i.assigneeKey(), i.ignoreUntil())
}

func issuePath(org, id string) string {
	return "/organizations/" + url.PathEscape(org) + "/issues/" + url.PathEscape(id) + "/"
}

// readIssue reads an issue the discovery config lets the plugin read.
func (e *engine) readIssue(ctx context.Context, org, id string) (*issue, error) {
	if !e.config.orgAllowed(org) {
		return nil, fmt.Errorf("organization %s is %w: it is not in organizations", org, ErrOutOfScope)
	}
	var out issue
	if err := e.c.get(ctx, issuePath(org, id), nil, &out); err != nil {
		return nil, err
	}
	if out.ID == "" {
		return nil, fmt.Errorf("Sentry returned no issue %s", id)
	}
	if !e.config.projectAllowed(out.Project.Slug) {
		return nil, fmt.Errorf("issue %s is in project %s, which is %w: it is not in projects", id, out.Project.Slug, ErrOutOfScope)
	}
	return &out, nil
}

// scopedIssue reads an issue and refuses it unless its project is one tools may change.
func (e *engine) scopedIssue(ctx context.Context, req pluginsdk.ToolRequest) (string, *issue, error) {
	org := req.StringParam("organization")
	id := req.StringParam("issue_id")
	iss, err := e.readIssue(ctx, org, id)
	if err != nil {
		return "", nil, err
	}
	if !e.config.Tools.writable(org, iss.Project.Slug) {
		return "", nil, fmt.Errorf("issue %s is in project %s/%s, which is %w: allow it in tools.projects", id, org, iss.Project.Slug, ErrOutOfScope)
	}
	return org, iss, nil
}

func (e *engine) update(ctx context.Context, org, id string, body map[string]any) (*issue, error) {
	var out issue
	if err := e.c.write(ctx, http.MethodPut, issuePath(org, id), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (e *engine) setStatus(ctx context.Context, req pluginsdk.ToolRequest, from, to string) (*prepared, error) {
	org, iss, err := e.scopedIssue(ctx, req)
	if err != nil {
		return nil, err
	}
	if iss.Status != from {
		return nil, fmt.Errorf("issue %s is %s, not %s: %w", iss.ShortID, iss.Status, from, ErrState)
	}
	verb, undoTool := "Resolve", toolUnresolve
	if to == "unresolved" {
		verb, undoTool = "Unresolve", toolResolve
	}
	p := &prepared{
		target:       "issue/" + org + "/" + iss.ID,
		kind:         kindIssue,
		summary:      fmt.Sprintf("%s issue %s in project %s", verb, iss.ShortID, iss.Project.Slug),
		before:       map[string]string{"status": iss.Status},
		after:        map[string]string{"status": to},
		precondition: issueState(iss),
	}
	if to == "unresolved" && len(iss.StatusDetails) > 0 {
		p.warnings = append(p.warnings, "The issue was resolved in a release or commit; undoing this resolves it without one.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		out, err := e.update(ctx, org, iss.ID, map[string]any{"status": to})
		if err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: undoTool, Params: map[string]any{"organization": org, "issue_id": iss.ID}}
		return map[string]string{"status": out.Status}, undo, nil
	}
	return p, nil
}

type member struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	User  *struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	} `json:"user"`
}

// resolveAssignee turns an assignee parameter into what Sentry's assignedTo takes, checking the team or user belongs to the organization.
func (e *engine) resolveAssignee(ctx context.Context, org string, a assigneeTarget) (key, label string, err error) {
	switch a.kind {
	case "":
		return "", "none", nil
	case "team":
		var t team
		if err := e.c.get(ctx, "/teams/"+url.PathEscape(org)+"/"+url.PathEscape(a.value)+"/", nil, &t); err != nil {
			if statusOf(err) == http.StatusNotFound {
				return "", "", fmt.Errorf("team %s is %w %s", a.value, ErrNotMember, org)
			}
			return "", "", err
		}
		if t.ID == "" {
			return "", "", fmt.Errorf("team %s is %w %s", a.value, ErrNotMember, org)
		}
		return "team:" + t.ID, "team:" + t.Slug, nil
	case "user":
		members, err := list[member](ctx, e.c, "/organizations/"+url.PathEscape(org)+"/members/", nil)
		if err != nil {
			return "", "", fmt.Errorf("listing the members of %s: %w", org, err)
		}
		for _, m := range members {
			// An invitation not yet accepted has no user, and cannot be assigned.
			if m.User == nil || m.User.ID == "" {
				continue
			}
			if m.User.ID == a.value || strings.EqualFold(m.User.Email, a.value) || strings.EqualFold(m.Email, a.value) {
				return "user:" + m.User.ID, "user:" + m.User.ID, nil
			}
		}
		return "", "", fmt.Errorf("user %s is %w %s", a.value, ErrNotMember, org)
	}
	return "", "", fmt.Errorf("assignee kind %q is not team, user or none", a.kind)
}

// undoAssignee is the assignee parameter that puts back an issue's current assignee.
func undoAssignee(iss *issue) string {
	a := iss.AssignedTo
	switch {
	case a == nil || a.ID == "":
		return "none"
	case a.Type == "team" && slugPattern.MatchString(a.Name):
		return "team:" + a.Name
	case a.Type == "user":
		return "user:" + a.ID
	}
	return ""
}

func (e *engine) assign(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	org, iss, err := e.scopedIssue(ctx, req)
	if err != nil {
		return nil, err
	}
	key, label, err := e.resolveAssignee(ctx, org, parseAssignee(req.StringParam("assignee")))
	if err != nil {
		return nil, err
	}
	current := iss.assigneeKey()
	if (key == "" && current == "none") || key == current {
		return nil, fmt.Errorf("issue %s is already assigned to %s: %w", iss.ShortID, label, ErrState)
	}
	previous := undoAssignee(iss)
	if previous == "" {
		return nil, fmt.Errorf("issue %s is assigned to %s, which could not be put back afterwards: %w", iss.ShortID, current, ErrState)
	}
	p := &prepared{
		target:       "issue/" + org + "/" + iss.ID,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Assign issue %s in project %s to %s", iss.ShortID, iss.Project.Slug, label),
		before:       map[string]string{"assignee": previous},
		after:        map[string]string{"assignee": label},
		precondition: issueState(iss),
	}
	if key != "" {
		p.warnings = []string{"Sentry notifies the new assignee."}
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		out, err := e.update(ctx, org, iss.ID, map[string]any{"assignedTo": key})
		if err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolAssign, Params: map[string]any{"organization": org, "issue_id": iss.ID, "assignee": previous}}
		return map[string]string{"assignee": out.assigneeKey()}, undo, nil
	}
	return p, nil
}

func (e *engine) ignore(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	org, iss, err := e.scopedIssue(ctx, req)
	if err != nil {
		return nil, err
	}
	if iss.Status != "unresolved" {
		return nil, fmt.Errorf("issue %s is %s, not unresolved: %w", iss.ShortID, iss.Status, ErrState)
	}
	minutes, _ := req.IntParam("minutes")
	p := &prepared{
		target:       "issue/" + org + "/" + iss.ID,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Ignore issue %s in project %s for %d minutes from when this runs", iss.ShortID, iss.Project.Slug, minutes),
		before:       map[string]string{"status": iss.Status},
		after:        map[string]any{"status": "ignored", "ignore_minutes": minutes},
		precondition: issueState(iss),
		warnings:     []string{"While it is ignored, the issue raises no alerts."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{
			"status":        "ignored",
			"substatus":     "archived_until_condition_met",
			"statusDetails": map[string]any{"ignoreDuration": minutes},
		}
		out, err := e.update(ctx, org, iss.ID, body)
		if err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolUnignore, Params: map[string]any{"organization": org, "issue_id": iss.ID}}
		after := map[string]string{"status": out.Status}
		if u, ok := out.StatusDetails["ignoreUntil"].(string); ok {
			after["ignore_until"] = u
		}
		return after, undo, nil
	}
	return p, nil
}

func (e *engine) unignore(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	org, iss, err := e.scopedIssue(ctx, req)
	if err != nil {
		return nil, err
	}
	if iss.Status != "ignored" {
		return nil, fmt.Errorf("issue %s is %s, not ignored: %w", iss.ShortID, iss.Status, ErrState)
	}
	until, err := time.Parse(time.RFC3339, iss.ignoreUntil())
	if err != nil {
		return nil, fmt.Errorf("issue %s is ignored without an end time, which the undo could not restore: %w", iss.ShortID, ErrState)
	}
	if !e.now().Before(until) {
		return nil, fmt.Errorf("issue %s stopped being ignored at %s: %w", iss.ShortID, iss.ignoreUntil(), ErrState)
	}
	p := &prepared{
		target:       "issue/" + org + "/" + iss.ID,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Stop ignoring issue %s in project %s now instead of at %s", iss.ShortID, iss.Project.Slug, iss.ignoreUntil()),
		before:       map[string]string{"status": iss.Status, "ignore_until": iss.ignoreUntil()},
		after:        map[string]string{"status": "unresolved"},
		precondition: issueState(iss),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		out, err := e.update(ctx, org, iss.ID, map[string]any{"status": "unresolved", "substatus": "ongoing"})
		if err != nil {
			return nil, nil, err
		}
		left := int64(math.Ceil(until.Sub(e.now()).Minutes()))
		left = min(max(left, minIgnoreMinutes), maxIgnoreMinutes)
		undo := &pluginsdk.ToolRequest{Tool: toolIgnore, Params: map[string]any{"organization": org, "issue_id": iss.ID, "minutes": left}}
		return map[string]string{"status": out.Status}, undo, nil
	}
	return p, nil
}

type note struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	DateCreated string `json:"dateCreated"`
	Data        struct {
		Text string `json:"text"`
	} `json:"data"`
}

func commentsPath(org, id string) string {
	return issuePath(org, id) + "comments/"
}

func (e *engine) comment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	org, iss, err := e.scopedIssue(ctx, req)
	if err != nil {
		return nil, err
	}
	text := req.StringParam("text") + e.footer()
	p := &prepared{
		target:       "issue/" + org + "/" + iss.ID,
		kind:         kindIssue,
		summary:      fmt.Sprintf("Comment on issue %s in project %s", iss.ShortID, iss.Project.Slug),
		after:        map[string]string{"comment": text},
		precondition: issueState(iss),
		warnings:     []string{"Sentry notifies the issue's subscribers."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out note
		if err := e.c.write(ctx, http.MethodPost, commentsPath(org, iss.ID), map[string]string{"text": text}, &out); err != nil {
			return nil, nil, err
		}
		if out.ID == "" {
			return map[string]string{"comment": text}, nil, nil
		}
		undo := &pluginsdk.ToolRequest{Tool: toolDeleteComment, Params: map[string]any{"organization": org, "issue_id": iss.ID, "comment_id": out.ID}}
		return map[string]string{"comment_id": out.ID, "comment": out.Data.Text}, undo, nil
	}
	return p, nil
}

// ownText returns a comment's text without the plugin's footer, and whether the comment carries the footer at all.
func ownText(content string) (string, bool) {
	i := strings.LastIndex(content, commentFooterPrefix)
	if i < 0 || !strings.HasSuffix(content, "]") {
		return "", false
	}
	if _, err := pluginsdk.ParseOrigin(strings.TrimSuffix(content[i+len(commentFooterPrefix):], "]")); err != nil {
		return "", false
	}
	return content[:i], true
}

func (e *engine) deleteComment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	org, iss, err := e.scopedIssue(ctx, req)
	if err != nil {
		return nil, err
	}
	commentID := req.StringParam("comment_id")
	notes, err := list[note](ctx, e.c, commentsPath(org, iss.ID), nil)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(notes, func(n note) bool { return n.ID == commentID })
	if i < 0 {
		return nil, fmt.Errorf("issue %s has no comment %s: %w", iss.ShortID, commentID, ErrState)
	}
	n := notes[i]
	text, ours := ownText(n.Data.Text)
	if !ours {
		return nil, fmt.Errorf("comment %s is %w", commentID, ErrNotOurs)
	}
	sum := sha256.Sum256([]byte(n.Data.Text))
	p := &prepared{
		target:       "issue/" + org + "/" + iss.ID + "/comment/" + n.ID,
		kind:         kindComment,
		summary:      fmt.Sprintf("Delete comment %s from issue %s", n.ID, iss.ShortID),
		before:       map[string]string{"comment": n.Data.Text},
		precondition: "comment:" + n.ID + ":" + hex.EncodeToString(sum[:8]),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, commentsPath(org, iss.ID)+url.PathEscape(n.ID)+"/", nil, nil); err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(text) == "" {
			return nil, nil, nil
		}
		undo := &pluginsdk.ToolRequest{Tool: toolComment, Params: map[string]any{"organization": org, "issue_id": iss.ID, "text": text}}
		return nil, undo, nil
	}
	return p, nil
}

// issueSummary is what the reads return for one issue. An assigned user is named, never given by email.
type issueSummary struct {
	ID           string `json:"id"`
	ShortID      string `json:"short_id"`
	Title        string `json:"title"`
	Culprit      string `json:"culprit,omitempty"`
	Level        string `json:"level,omitempty"`
	Status       string `json:"status"`
	Substatus    string `json:"substatus,omitempty"`
	Priority     string `json:"priority,omitempty"`
	Platform     string `json:"platform,omitempty"`
	Project      string `json:"project"`
	Events       int64  `json:"events"`
	Users        int64  `json:"users"`
	FirstSeen    string `json:"first_seen,omitempty"`
	LastSeen     string `json:"last_seen,omitempty"`
	AssignedTo   string `json:"assigned_to,omitempty"`
	Comments     int64  `json:"comments,omitempty"`
	FirstRelease string `json:"first_release,omitempty"`
	LastRelease  string `json:"last_release,omitempty"`
	IgnoreUntil  string `json:"ignore_until,omitempty"`
	URL          string `json:"url,omitempty"`
}

func summarise(i *issue) issueSummary {
	events, _ := strconv.ParseInt(i.Count, 10, 64)
	s := issueSummary{
		ID: i.ID, ShortID: i.ShortID, Title: capText(oneLine(i.Title), maxTitle), Culprit: capText(oneLine(i.Culprit), maxTitle),
		Level: i.Level, Status: i.Status, Substatus: i.Substatus, Priority: i.Priority, Platform: i.Platform,
		Project: i.Project.Slug, Events: events, Users: i.UserCount, FirstSeen: i.FirstSeen, LastSeen: i.LastSeen,
		Comments: i.NumComments, IgnoreUntil: i.ignoreUntil(), URL: i.Permalink,
	}
	if a := i.AssignedTo; a != nil && a.ID != "" {
		name := oneLine(a.Name)
		if name == "" || strings.Contains(name, "@") {
			name = a.ID
		}
		s.AssignedTo = a.Type + ":" + name
	}
	if i.FirstRelease != nil {
		s.FirstRelease = oneLine(i.FirstRelease.Version)
	}
	if i.LastRelease != nil {
		s.LastRelease = oneLine(i.LastRelease.Version)
	}
	return s
}

// event holds only what get_issue returns from an event: user, request, contexts, breadcrumbs and every other entry are never decoded.
type event struct {
	EventID     string `json:"eventID"`
	Title       string `json:"title"`
	Message     string `json:"message"`
	Platform    string `json:"platform"`
	DateCreated string `json:"dateCreated"`
	Tags        []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"tags"`
	Entries []struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	} `json:"entries"`
}

type exceptionData struct {
	Values []struct {
		Type       string `json:"type"`
		Value      string `json:"value"`
		Module     string `json:"module"`
		Stacktrace *struct {
			Frames []struct {
				Filename string `json:"filename"`
				Function string `json:"function"`
				Module   string `json:"module"`
				LineNo   *int   `json:"lineNo"`
				InApp    bool   `json:"inApp"`
			} `json:"frames"`
		} `json:"stacktrace"`
	} `json:"values"`
}

// safeTags are the tags get_issue passes on: they describe the release and runtime, never a person or a request.
var safeTags = []string{"environment", "release", "level", "handled", "mechanism", "runtime", "runtime.name", "os.name", "browser.name", "device.family", "transaction"}

type frameSummary struct {
	Filename string `json:"filename,omitempty"`
	Function string `json:"function,omitempty"`
	Module   string `json:"module,omitempty"`
	Line     int    `json:"line,omitempty"`
}

type exceptionSummary struct {
	Type   string         `json:"type,omitempty"`
	Value  string         `json:"value,omitempty"`
	Frames []frameSummary `json:"in_app_frames,omitempty"`
}

func summariseEvent(ev *event) map[string]any {
	tags := map[string]string{}
	for _, t := range ev.Tags {
		if slices.Contains(safeTags, t.Key) {
			tags[t.Key] = capText(oneLine(t.Value), 256)
		}
	}
	var exceptions []exceptionSummary
	for _, entry := range ev.Entries {
		if entry.Type != "exception" {
			continue
		}
		var data exceptionData
		if json.Unmarshal(entry.Data, &data) != nil {
			continue
		}
		for _, v := range data.Values {
			ex := exceptionSummary{Type: capText(oneLine(v.Type), 256), Value: capText(stripControl(v.Value), maxMessage)}
			if v.Stacktrace != nil {
				// Sentry sends frames oldest call first; the last ones are where the error was raised.
				for _, f := range v.Stacktrace.Frames {
					if !f.InApp {
						continue
					}
					fs := frameSummary{Filename: capText(oneLine(f.Filename), 256), Function: capText(oneLine(f.Function), 256), Module: capText(oneLine(f.Module), 256)}
					if f.LineNo != nil {
						fs.Line = *f.LineNo
					}
					ex.Frames = append(ex.Frames, fs)
				}
				if len(ex.Frames) > maxFrames {
					ex.Frames = ex.Frames[len(ex.Frames)-maxFrames:]
				}
			}
			exceptions = append(exceptions, ex)
		}
	}
	if len(exceptions) > maxExceptions {
		exceptions = exceptions[len(exceptions)-maxExceptions:]
	}
	out := map[string]any{
		"event_id":     ev.EventID,
		"date_created": ev.DateCreated,
		"platform":     ev.Platform,
		"title":        capText(oneLine(ev.Title), maxTitle),
		"tags":         tags,
		"exceptions":   exceptions,
	}
	if m := capText(stripControl(ev.Message), maxMessage); strings.TrimSpace(m) != "" {
		out["message"] = m
	}
	return out
}

type release struct {
	Version      string `json:"version"`
	ShortVersion string `json:"shortVersion"`
	Ref          string `json:"ref"`
	URL          string `json:"url"`
	DateCreated  string `json:"dateCreated"`
	DateReleased string `json:"dateReleased"`
	CommitCount  int64  `json:"commitCount"`
	DeployCount  int64  `json:"deployCount"`
	NewGroups    int64  `json:"newGroups"`
	LastDeploy   *struct {
		Environment  string `json:"environment"`
		DateFinished string `json:"dateFinished"`
	} `json:"lastDeploy"`
}

// readProject checks a read names an organization and project the discovery config lets the plugin read.
func (e *engine) readProject(req pluginsdk.ToolRequest) (string, string, error) {
	org, proj := req.StringParam("organization"), req.StringParam("project")
	if !e.config.orgAllowed(org) || !e.config.projectAllowed(proj) {
		return "", "", fmt.Errorf("project %s/%s is %w: it is not in organizations or projects", org, proj, ErrOutOfScope)
	}
	return org, proj, nil
}

// read answers a read tool. Titles, culprits, messages and release versions are written by applications and people, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		target string
		kind   pluginsdk.TargetKind
		output any
	)
	switch req.Tool {
	case toolListIssues:
		org, proj, err := e.readProject(req)
		if err != nil {
			return nil, err
		}
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultIssueLimit
		}
		q := url.Values{"query": {"is:unresolved"}, "sort": {"date"}, "limit": {strconv.FormatInt(limit, 10)}}
		var issues []issue
		if err := e.c.get(ctx, "/projects/"+url.PathEscape(org)+"/"+url.PathEscape(proj)+"/issues/", q, &issues); err != nil {
			return nil, err
		}
		if int64(len(issues)) > limit {
			issues = issues[:limit]
		}
		list := make([]issueSummary, 0, len(issues))
		for i := range issues {
			list = append(list, summarise(&issues[i]))
		}
		target, kind = "project/"+org+"/"+proj, kindProject
		output = map[string]any{"organization": org, "project": proj, "issues": list}
	case toolGetIssue:
		org := req.StringParam("organization")
		iss, err := e.readIssue(ctx, org, req.StringParam("issue_id"))
		if err != nil {
			return nil, err
		}
		var ev event
		out := map[string]any{"issue": summarise(iss)}
		if err := e.c.get(ctx, issuePath(org, iss.ID)+"events/latest/", nil, &ev); err != nil {
			if statusOf(err) != http.StatusNotFound {
				return nil, err
			}
		} else {
			out["latest_event"] = summariseEvent(&ev)
		}
		target, kind = "issue/"+org+"/"+iss.ID, kindIssue
		output = out
	case toolListReleases:
		org, proj, err := e.readProject(req)
		if err != nil {
			return nil, err
		}
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultReleaseLimit
		}
		var releases []release
		q := url.Values{"per_page": {strconv.FormatInt(limit, 10)}}
		if err := e.c.get(ctx, "/projects/"+url.PathEscape(org)+"/"+url.PathEscape(proj)+"/releases/", q, &releases); err != nil {
			return nil, err
		}
		if int64(len(releases)) > limit {
			releases = releases[:limit]
		}
		list := make([]map[string]any, 0, len(releases))
		for _, r := range releases {
			m := map[string]any{
				"version": capText(oneLine(r.Version), 256), "date_created": r.DateCreated,
				"commits": r.CommitCount, "deploys": r.DeployCount, "new_issues": r.NewGroups,
			}
			if r.ShortVersion != "" && r.ShortVersion != r.Version {
				m["short_version"] = capText(oneLine(r.ShortVersion), 256)
			}
			putIf(m, "date_released", r.DateReleased)
			putIf(m, "ref", capText(oneLine(r.Ref), 256))
			putIf(m, "url", capText(oneLine(r.URL), 512))
			if r.LastDeploy != nil {
				m["last_deploy"] = map[string]string{"environment": oneLine(r.LastDeploy.Environment), "date_finished": r.LastDeploy.DateFinished}
			}
			list = append(list, m)
		}
		target, kind = "project/"+org+"/"+proj, kindProject
		output = map[string]any{"organization": org, "project": proj, "releases": list}
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Untrusted: true}, nil
}
