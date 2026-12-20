package gitea

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The read tools let a task look at a repository before it proposes a change. They are risk 0, so the runner gates them like writes (named in its policy, scoped to the repositories the config catalogues, audited), but they never need a plan, a precondition or an approval, nor an entry in tools.repos.

const (
	// maxReadFileBytes is the most of a file read_file returns.
	maxReadFileBytes = 64 << 10
	// maxTitle caps a title, which anyone who can open an issue writes.
	maxTitle = 256
	// maxReadBodyBytes caps a body and maxCommentBytes each comment, so one long text cannot crowd out the rest.
	maxReadBodyBytes = 16 << 10
	maxCommentBytes  = 4 << 10
	// maxReadComments is how many of the most recent comments a read returns.
	maxReadComments = 30
	// maxPullRequestFiles bounds the files read_pull_request lists.
	maxPullRequestFiles = 200
	defaultListLimit    = 25
	// readOutputBudget leaves room under the SDK's cap for the fields around the text.
	readOutputBudget = pluginsdk.MaxReadOutputBytes - 4<<10
)

// read runs a read tool, after the same manifest check as a write.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	r, err := repositoryInScope(ctx, e.c, e.config, req.StringParam("repo"))
	if err != nil {
		return nil, err
	}
	fullName := e.config.Owner + "/" + r.Name
	var (
		target, summary string
		kind            pluginsdk.TargetKind
		out             any
	)
	switch req.Tool {
	case toolReadFile:
		var f *fileRead
		if f, err = e.readFileTool(ctx, r, req); err == nil {
			target, kind, out = fullName+"/"+f.Path+"@"+f.Ref, kindFile, f
			summary = fmt.Sprintf("%d of %d bytes of %s", len(f.Content), f.Size, target)
			if f.Binary {
				summary = fmt.Sprintf("%s is binary; its %d bytes are not returned", target, f.Size)
			}
		}
	case toolReadPullRequest:
		var d *pullRequestDetail
		if d, err = e.readPullRequest(ctx, r, req); err == nil {
			target, kind, out = fmt.Sprintf("%s#%d", fullName, d.Number), kindPullRequest, d
			summary = fmt.Sprintf("%s, %s, %d files", target, d.State, len(d.Files))
		}
	case toolListPullRequests:
		var l *pullRequestList
		if l, err = e.listPullRequests(ctx, r, req); err == nil {
			target, kind, out = fullName, kindRepository, l
			summary = fmt.Sprintf("%d %s pull requests in %s", len(l.PullRequests), l.State, fullName)
		}
	case toolReadIssue:
		var d *issueDetail
		if d, err = e.readIssue(ctx, r, req); err == nil {
			target, kind, out = fmt.Sprintf("%s#%d", fullName, d.Number), kindIssue, d
			summary = fmt.Sprintf("%s, %s, %d comments", target, d.State, len(d.Comments))
		}
	default:
		err = fmt.Errorf("unknown read %q", req.Tool)
	}
	if err != nil {
		return nil, err
	}
	data, err := encode(out)
	if err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	if len(data) > readOutputBudget {
		return nil, fmt.Errorf("%s is too large to return in one read", target)
	}
	// Every read carries text anyone who can push, or open an issue, can write.
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: data, Untrusted: true}, nil
}

// encode writes JSON without escaping <, > and &, which would make code six times its size.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

type fileRead struct {
	Path      string `json:"path"`
	Ref       string `json:"ref"`
	SHA       string `json:"sha"`
	Size      int64  `json:"size"`
	Binary    bool   `json:"binary,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Content   string `json:"content"`
}

func (e *engine) readFileTool(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*fileRead, error) {
	path, ref := req.StringParam("path"), req.StringParam("ref")
	if err := checkPath(path); err != nil {
		return nil, err
	}
	if ref == "" {
		ref = r.DefaultBranch
	}
	if err := checkRef(ref); err != nil {
		return nil, err
	}
	f, err := readFile(ctx, e.c, repoPath(e.config.Owner, r.Name), path, ref)
	if err != nil {
		return nil, fmt.Errorf("reading %s at %s: %w", path, ref, err)
	}
	if f.Type != "file" {
		return nil, fmt.Errorf("%s at %s is a %s, not a file: %w", path, ref, f.Type, ErrBadPath)
	}
	out := &fileRead{Path: f.Path, Ref: ref, SHA: f.SHA, Size: f.Size}
	data, err := f.decode()
	if err != nil {
		return nil, fmt.Errorf("decoding %s: %w", path, err)
	}
	if isBinary(data) {
		out.Binary = true
		return out, nil
	}
	text := stripControl(string(data))
	if len(text) > maxReadFileBytes {
		text, out.Truncated = capText(text, maxReadFileBytes), true
	}
	out.Content = text
	return out, nil
}

type pullRequestSummary struct {
	Number         int64      `json:"number"`
	Title          string     `json:"title"`
	State          string     `json:"state"`
	Draft          bool       `json:"draft"`
	Author         string     `json:"author"`
	Head           string     `json:"head"`
	HeadSHA        string     `json:"head_sha,omitempty"`
	HeadRepo       string     `json:"head_repository,omitempty"`
	Base           string     `json:"base"`
	Labels         []string   `json:"labels,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	ClosedAt       *time.Time `json:"closed_at,omitempty"`
	URL            string     `json:"url"`
	OpenedByMarmot bool       `json:"opened_by_marmot"`
}

func (e *engine) summarise(r *repository, pr *pullRequest) pullRequestSummary {
	s := pullRequestSummary{
		Number: pr.Number, Title: capText(oneLine(pr.Title), maxTitle), State: pullRequestState(pr), Draft: pr.Draft,
		Author: pr.User.Login, Head: pr.Head.Ref, HeadSHA: pr.Head.SHA, Base: pr.Base.Ref, Labels: labelNames(pr.Labels),
		CreatedAt: pr.CreatedAt, UpdatedAt: pr.UpdatedAt, ClosedAt: pr.ClosedAt, URL: pr.HTMLURL,
		OpenedByMarmot: opensFromOurBranch(e.config, r, pr),
	}
	if pr.Head.Repo != nil {
		s.HeadRepo = pr.Head.Repo.FullName
	}
	return s
}

type pullRequestList struct {
	State        string               `json:"state"`
	PullRequests []pullRequestSummary `json:"pull_requests"`
}

func (e *engine) listPullRequests(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*pullRequestList, error) {
	state := req.StringParam("state")
	if state == "" {
		state = "open"
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultListLimit
	}
	var prs []pullRequest
	q := url.Values{"state": {state}, "sort": {"recentupdate"}, "limit": {strconv.FormatInt(limit, 10)}, "page": {"1"}}
	if err := e.c.get(ctx, repoPath(e.config.Owner, r.Name)+"/pulls", q, &prs); err != nil {
		return nil, fmt.Errorf("listing pull requests: %w", err)
	}
	out := &pullRequestList{State: state, PullRequests: []pullRequestSummary{}}
	for i := range prs {
		if int64(len(out.PullRequests)) == limit {
			break
		}
		out.PullRequests = append(out.PullRequests, e.summarise(r, &prs[i]))
	}
	return out, nil
}

type changedFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename,omitempty"`
	Status           string `json:"status"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
}

type commentRead struct {
	ID        int64     `json:"id"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"created_at"`
	Body      string    `json:"body"`
	Truncated bool      `json:"truncated,omitempty"`
}

type pullRequestDetail struct {
	pullRequestSummary
	BaseSHA        string        `json:"base_sha,omitempty"`
	Mergeable      bool          `json:"mergeable"`
	Reviewers      []string      `json:"reviewers,omitempty"`
	Assignees      []string      `json:"assignees,omitempty"`
	Body           string        `json:"body"`
	BodyTruncated  bool          `json:"body_truncated,omitempty"`
	Files          []changedFile `json:"files"`
	FilesTruncated bool          `json:"files_truncated,omitempty"`
	Comments       []commentRead `json:"comments"`
}

func (e *engine) readPullRequest(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*pullRequestDetail, error) {
	number, _ := req.IntParam("number")
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	d := &pullRequestDetail{pullRequestSummary: e.summarise(r, pr), BaseSHA: pr.Base.SHA, Mergeable: pr.Mergeable, Files: []changedFile{}}
	d.Body, d.BodyTruncated = capBody(pr.Body, maxReadBodyBytes)
	for _, a := range pr.RequestedReviewers {
		d.Reviewers = append(d.Reviewers, a.Login)
	}
	for _, a := range pr.Assignees {
		d.Assignees = append(d.Assignees, a.Login)
	}
	files, err := firstPages[changedFile](ctx, e.c, repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.FormatInt(number, 10)+"/files", nil, maxPullRequestFiles+1)
	if err != nil {
		return nil, fmt.Errorf("listing the files of #%d: %w", number, err)
	}
	if len(files) > maxPullRequestFiles {
		files, d.FilesTruncated = files[:maxPullRequestFiles], true
	}
	for _, f := range files {
		d.Files = append(d.Files, changedFile{Filename: stripControl(f.Filename), PreviousFilename: stripControl(f.PreviousFilename), Status: f.Status, Additions: f.Additions, Deletions: f.Deletions})
	}
	if d.Comments, err = e.recentComments(ctx, r, number); err != nil {
		return nil, err
	}
	return d, nil
}

type issueDetail struct {
	Number        int64         `json:"number"`
	Title         string        `json:"title"`
	State         string        `json:"state"`
	Locked        bool          `json:"locked,omitempty"`
	Author        string        `json:"author"`
	Labels        []string      `json:"labels,omitempty"`
	Assignees     []string      `json:"assignees,omitempty"`
	CreatedAt     time.Time     `json:"created_at"`
	UpdatedAt     time.Time     `json:"updated_at"`
	ClosedAt      *time.Time    `json:"closed_at,omitempty"`
	URL           string        `json:"url"`
	Body          string        `json:"body"`
	BodyTruncated bool          `json:"body_truncated,omitempty"`
	Comments      []commentRead `json:"comments"`
}

func (e *engine) readIssue(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*issueDetail, error) {
	number, _ := req.IntParam("number")
	is, err := e.getIssue(ctx, r, number)
	if err != nil {
		return nil, err
	}
	if is.PullRequest != nil {
		return nil, fmt.Errorf("%s#%d is a pull request; use %s: %w", r.FullName, number, toolReadPullRequest, ErrState)
	}
	d := &issueDetail{
		Number: is.Number, Title: capText(oneLine(is.Title), maxTitle), State: is.State, Locked: is.Locked, Author: is.User.Login,
		Labels: labelNames(is.Labels), CreatedAt: is.CreatedAt, UpdatedAt: is.UpdatedAt, ClosedAt: is.ClosedAt, URL: is.HTMLURL,
	}
	d.Body, d.BodyTruncated = capBody(is.Body, maxReadBodyBytes)
	for _, a := range is.Assignees {
		d.Assignees = append(d.Assignees, a.Login)
	}
	if d.Comments, err = e.recentComments(ctx, r, number); err != nil {
		return nil, err
	}
	return d, nil
}

// recentComments returns the most recent comments of an issue or pull request, oldest first.
func (e *engine) recentComments(ctx context.Context, r *repository, number int64) ([]commentRead, error) {
	comments, err := getPaged[issueComment](ctx, e.c, repoPath(e.config.Owner, r.Name)+"/issues/"+strconv.FormatInt(number, 10)+"/comments", nil, maxChildren)
	if err != nil {
		return nil, fmt.Errorf("listing the comments of #%d: %w", number, err)
	}
	if len(comments) > maxReadComments {
		comments = comments[len(comments)-maxReadComments:]
	}
	out := []commentRead{}
	for _, c := range comments {
		cr := commentRead{ID: c.ID, Author: c.User.Login, CreatedAt: c.CreatedAt}
		cr.Body, cr.Truncated = capBody(c.Body, maxCommentBytes)
		out = append(out, cr)
	}
	return out, nil
}

func capBody(s string, n int) (string, bool) {
	s = stripControl(s)
	if len(s) > n {
		return capText(s, n), true
	}
	return s, false
}
