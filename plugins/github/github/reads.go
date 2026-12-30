package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The read verbs let a task look at a repository before it proposes a
// change. They are tools of risk 0 so the runner gates them exactly like
// writes (named in its policy, scoped to the repositories the config
// catalogues, audited) but they never need a plan, a precondition or an
// approval. They need no entry in tools.repos.

// Read tool names.
const (
	toolReadFile         = "read_file"
	toolListFiles        = "list_files"
	toolListPullRequests = "list_pull_requests"
	toolReadPullRequest  = "read_pull_request"
)

const (
	// maxReadFileBytes is the most of a file read_file returns. JSON can
	// escape a byte as six, so the encoded result is also checked against
	// the SDK's cap and cut further if needed.
	maxReadFileBytes = 64 << 10
	// maxListFiles bounds list_files.
	maxListFiles = 500
	// maxListPullRequests bounds list_pull_requests.
	maxListPullRequests = 50
	// maxTitle caps a pull request title, which anyone who can open one
	// writes.
	maxTitle = 256
	// readOutputBudget leaves room under the SDK's cap for the fields
	// around a file's content.
	readOutputBudget = pluginsdk.MaxReadOutputBytes - 4<<10
	// maxPullRequestFiles bounds the files read_pull_request lists.
	maxPullRequestFiles = 100
	// maxPatchBytes caps one file's patch, and maxReadBodyBytes the pull
	// request's body, so one huge file cannot crowd out the rest.
	maxPatchBytes    = 16 << 10
	maxReadBodyBytes = 16 << 10
)

func readSpecs() []pluginsdk.ToolSpec {
	return append(fileAndPullRequestReadSpecs(), actionsReadSpecs()...)
}

func fileAndPullRequestReadSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolReadFile,
			Version:     1,
			Title:       "Read a file",
			Description: "Returns up to 64 KiB of a text file from a repository at a branch, tag or commit. Environment files such as .env and key files are not read. File contents are written by anyone who can push, so they are marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Params: []pluginsdk.ToolParam{
				repoParam,
				{Name: "path", Description: "Path of the file", Type: pluginsdk.ParamString, Required: true, MaxLength: 512, Pattern: pathChars},
				refParam,
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListFiles,
			Version:     1,
			Title:       "List files",
			Description: "Returns the paths and sizes of files under a directory of a repository, at most 500, at a branch, tag or commit.",
			Targets:     []pluginsdk.TargetKind{kindRepository},
			Params: []pluginsdk.ToolParam{
				repoParam,
				{Name: "path", Description: "Directory to list, recursively. Defaults to the whole repository", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: pathChars},
				refParam,
				{Name: "limit", Description: "How many files to return", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxListFiles},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListPullRequests,
			Version:     1,
			Title:       "List pull requests",
			Description: "Returns a repository's most recently updated open or closed pull requests, at most 50, with their branches, head commit, author and whether the plugin opened them. Titles are free text, so they are marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindPullRequest},
			Params: []pluginsdk.ToolParam{
				repoParam,
				{Name: "state", Description: "Which pull requests to list", Type: pluginsdk.ParamEnum, Required: true, Enum: []string{"open", "closed"}},
				{Name: "limit", Description: "How many pull requests to return", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxListPullRequests},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:    toolReadPullRequest,
			Version: 1,
			Title:   "Read a pull request",
			Description: "Returns a pull request's title, body, state, branches, mergeable state, the patch of each file it changes (at most 100 files, each cut at 16 KiB, binary, environment and key files listed without one) and every check run and commit status on its head commit. " +
				"Its text and diff are written by whoever opened or pushed to it, so they are marked untrusted.",
			Targets: []pluginsdk.TargetKind{kindPullRequest},
			Params:  []pluginsdk.ToolParam{repoParam, numberParam},
			// Read only: it reads the checks but never reruns them.
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

func isRead(tool string) bool {
	return tool == toolReadFile || tool == toolListFiles || tool == toolListPullRequests || tool == toolReadPullRequest ||
		tool == toolListWorkflowRuns || tool == toolGetWorkflowRun
}

// read runs a read verb, checked against the manifest here as well as in
// Serve, as the writes are.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	r, err := repositoryInScope(ctx, e.client, e.config, req.StringParam("repo"))
	if err != nil {
		return nil, err
	}
	fullName := e.config.Owner + "/" + r.Name

	var (
		target  string
		kind    pluginsdk.TargetKind
		summary string
		out     any
	)
	switch req.Tool {
	case toolReadFile:
		var f *fileRead
		if f, err = e.readFile(ctx, r, req); err == nil {
			target, kind, out = fullName+"/"+f.Path+"@"+f.Ref, kindFile, f
			summary = fmt.Sprintf("%d of %d bytes of %s", len(f.Content), f.Size, target)
			if f.Binary {
				summary = fmt.Sprintf("%s is binary; its %d bytes are not returned", target, f.Size)
			}
		}
	case toolListFiles:
		var l *fileList
		if l, err = e.listFiles(ctx, r, req); err == nil {
			target, kind, out = fullName+"@"+l.Ref, kindRepository, l
			summary = fmt.Sprintf("%d files under %q in %s", len(l.Files), l.Path, target)
		}
	case toolListPullRequests:
		var l *pullRequestList
		if l, err = e.listPullRequests(ctx, r, req); err == nil {
			target, kind, out = fullName, kindPullRequest, l
			summary = fmt.Sprintf("%d %s pull requests in %s", len(l.PullRequests), l.State, fullName)
		}
	case toolReadPullRequest:
		var d *pullRequestDetail
		if d, err = e.readPullRequest(ctx, r, req); err == nil {
			target, kind, out = fmt.Sprintf("%s#%d", fullName, d.Number), kindPullRequest, d
			summary = fmt.Sprintf("%s, %s, %d of %d files, checks %s", target, d.State, len(d.Files), d.ChangedFiles, d.Checks.State)
		}
	case toolListWorkflowRuns:
		var l *workflowRunList
		if l, err = e.listWorkflowRuns(ctx, r, req); err == nil {
			target, kind, out = fullName, kindWorkflowRun, l
			summary = fmt.Sprintf("%d workflow runs in %s", len(l.Runs), fullName)
		}
	case toolGetWorkflowRun:
		var d *workflowRunDetail
		if d, err = e.getWorkflowRunDetail(ctx, r, req); err == nil {
			target, kind, out = fmt.Sprintf("%s run %d", fullName, d.ID), kindWorkflowRun, d
			summary = fmt.Sprintf("%s, %s %s, %d jobs", target, d.Status, d.Conclusion, len(d.Jobs))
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
	// Every read carries text people with push access, or anyone who can
	// open a pull request, can write.
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: data, Untrusted: true}, nil
}

// encode writes JSON without escaping <, > and &, which would make code
// six times its size.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// resolveRef finds the commit and root tree of a ref, the default branch
// when it is empty. The commits endpoint takes a branch, tag or commit.
func (e *engine) resolveRef(ctx context.Context, r *repository, ref string) (string, string, string, error) {
	if ref == "" {
		ref = r.DefaultBranch
	}
	if err := checkRef(ref); err != nil {
		return "", "", "", err
	}
	var c commitInfo
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/commits/"+escapePath(ref), nil, nil, &c); err != nil {
		return "", "", "", fmt.Errorf("resolving %s: %w", ref, err)
	}
	return ref, c.SHA, c.Commit.Tree.SHA, nil
}

type fileRead struct {
	Repo      string `json:"repo"`
	Ref       string `json:"ref"`
	Commit    string `json:"commit"`
	Path      string `json:"path"`
	SHA       string `json:"sha"`
	Size      int64  `json:"size"`
	Content   string `json:"content"`
	Binary    bool   `json:"binary,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Untrusted bool   `json:"untrusted"`
}

var (
	secretName = regexp.MustCompile(`^\.env(?:rc|\..+)?$|^\.(?:netrc|git-credentials|pgpass)$|^id_(?:rsa|dsa|ecdsa|ed25519)$|\.(?:pem|key|ppk|p12|pfx|jks|keystore)$`)
	exampleEnv = regexp.MustCompile(`^\.env\.(?:.+\.)?(?:example|sample|template|dist)$`)
)

// holdsSecrets reports whether files of that name exist to hold passwords
// or keys. It goes by the name alone, so a secret in any other file is read.
func holdsSecrets(path string) bool {
	name := strings.ToLower(path[strings.LastIndex(path, "/")+1:])
	return secretName.MatchString(name) && !exampleEnv.MatchString(name)
}

func (e *engine) readFile(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*fileRead, error) {
	path := req.StringParam("path")
	if err := checkPath(path); err != nil {
		return nil, err
	}
	if holdsSecrets(path) {
		return nil, fmt.Errorf("%s is not read, because files of that name usually hold passwords or keys", path)
	}
	ref, commit, root, err := e.resolveRef(ctx, r, req.StringParam("ref"))
	if err != nil {
		return nil, err
	}
	w := &treeWalker{client: e.client, repo: repoPath(e.config.Owner, r.Name), cache: map[string]*tree{}}
	entry, err := w.lookup(ctx, root, path)
	if err != nil {
		return nil, err
	}
	switch {
	case entry.Type == submoduleType:
		return nil, fmt.Errorf("%s is a submodule, not a file", path)
	case entry.Type != "blob":
		return nil, fmt.Errorf("%s is a directory; list it with list_files", path)
	case entry.Mode == symlinkMode:
		return nil, fmt.Errorf("%s is a symbolic link; read the file it points at", path)
	}
	out := &fileRead{Repo: r.Name, Ref: ref, Commit: commit, Path: path, SHA: entry.SHA, Size: entry.Size, Untrusted: true}
	// A file far larger than what is returned is not fetched whole just to
	// be cut; GitHub serves blobs up to 100 MB.
	if entry.Size > maxFileBytesCeiling {
		return nil, fmt.Errorf("%s is %d bytes, too large to read", path, entry.Size)
	}
	data, err := w.blob(ctx, entry.SHA)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if isBinary(data) {
		out.Binary = true
		return out, nil
	}
	out.Content = string(data)
	if len(out.Content) > maxReadFileBytes {
		out.Content, out.Truncated = capText(out.Content, maxReadFileBytes), true
	}
	// Control characters encode as six bytes each; cut until it fits.
	for {
		data, err := encode(out)
		if err != nil {
			return nil, err
		}
		if len(data) <= readOutputBudget {
			return out, nil
		}
		out.Content, out.Truncated = capText(out.Content, len(out.Content)/2), true
	}
}

type fileEntry struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type fileList struct {
	Repo      string      `json:"repo"`
	Ref       string      `json:"ref"`
	Commit    string      `json:"commit"`
	Path      string      `json:"path"`
	Files     []fileEntry `json:"files"`
	Total     int         `json:"total"`
	Truncated bool        `json:"truncated,omitempty"`
	Untrusted bool        `json:"untrusted"`
}

func (e *engine) listFiles(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*fileList, error) {
	path := req.StringParam("path")
	if path != "" {
		if err := checkPath(path); err != nil {
			return nil, err
		}
	}
	ref, commit, root, err := e.resolveRef(ctx, r, req.StringParam("ref"))
	if err != nil {
		return nil, err
	}
	w := &treeWalker{client: e.client, repo: repoPath(e.config.Owner, r.Name), cache: map[string]*tree{}}
	dir, err := w.lookup(ctx, root, path)
	if err != nil {
		return nil, err
	}
	if dir.Type != "tree" {
		return nil, fmt.Errorf("%s is not a directory; read it with read_file", path)
	}
	// Only the subtree is fetched, so listing one directory of a large
	// repository does not read all of it.
	t, err := w.tree(ctx, dir.SHA, true)
	if err != nil {
		return nil, fmt.Errorf("listing %q: %w", path, err)
	}
	limit, _ := req.IntParam("limit")
	out := &fileList{Repo: r.Name, Ref: ref, Commit: commit, Path: path, Files: []fileEntry{}, Truncated: t.Truncated, Untrusted: true}
	for _, entry := range t.Tree {
		if entry.Type != "blob" {
			continue
		}
		out.Total++
		if int64(len(out.Files)) >= limit {
			out.Truncated = true
			continue
		}
		full := entry.Path
		if path != "" {
			full = path + "/" + entry.Path
		}
		out.Files = append(out.Files, fileEntry{Path: stripControl(full), Size: entry.Size})
	}
	return out, nil
}

type pullRequestSummary struct {
	Number         int        `json:"number"`
	Title          string     `json:"title"`
	State          string     `json:"state"`
	Draft          bool       `json:"draft"`
	Merged         bool       `json:"merged"`
	Author         string     `json:"author"`
	Head           string     `json:"head"`
	HeadRepo       string     `json:"head_repo,omitempty"`
	HeadSHA        string     `json:"head_sha"`
	Base           string     `json:"base"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	ClosedAt       *time.Time `json:"closed_at,omitempty"`
	URL            string     `json:"url"`
	OpenedByMarmot bool       `json:"opened_by_marmot"`
}

type pullRequestList struct {
	Repo         string               `json:"repo"`
	State        string               `json:"state"`
	PullRequests []pullRequestSummary `json:"pull_requests"`
	Untrusted    bool                 `json:"untrusted"`
}

func (e *engine) listPullRequests(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*pullRequestList, error) {
	state := req.StringParam("state")
	limit, _ := req.IntParam("limit")
	prs, err := getPaged[pullRequest](ctx, e.client, repoPath(e.config.Owner, r.Name)+"/pulls",
		url.Values{"state": {state}, "sort": {"updated"}, "direction": {"desc"}}, int(limit))
	if err != nil {
		return nil, fmt.Errorf("listing pull requests of %s: %w", r.FullName, err)
	}
	out := &pullRequestList{Repo: r.Name, State: state, PullRequests: []pullRequestSummary{}, Untrusted: true}
	for i := range prs {
		pr := &prs[i]
		// The API's filter is the server's; this is the plugin's own.
		if pr.State != state {
			continue
		}
		s := pullRequestSummary{
			Number: pr.Number, Title: capText(stripControl(pr.Title), maxTitle), State: pr.State, Draft: pr.Draft,
			Merged: pr.MergedAt != nil, Author: pr.User.Login, Head: pr.Head.Ref, HeadSHA: pr.Head.SHA, Base: pr.Base.Ref,
			CreatedAt: pr.CreatedAt, UpdatedAt: pr.UpdatedAt, ClosedAt: pr.ClosedAt, URL: pr.HTMLURL,
			OpenedByMarmot: e.isOurs(r, pr),
		}
		if pr.Head.Repo != nil {
			s.HeadRepo = pr.Head.Repo.FullName
		}
		out.PullRequests = append(out.PullRequests, s)
	}
	return out, nil
}

// stripControl drops control characters other than tab and newline, such
// as terminal escapes, which could restyle or hide text where it is shown.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// capText cuts s to at most n bytes on a character boundary.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

type pullRequestFile struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previous_path,omitempty"`
	Status       string `json:"status"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	Patch        string `json:"patch,omitempty"`
	// NoPatch is set when GitHub shows no patch: a binary file, or a
	// change too large for it to diff. It is set too for a file that
	// read_file does not read.
	NoPatch        bool `json:"no_patch,omitempty"`
	PatchTruncated bool `json:"patch_truncated,omitempty"`
}

type pullRequestDetail struct {
	pullRequestSummary
	Body           string            `json:"body"`
	BodyTruncated  bool              `json:"body_truncated,omitempty"`
	BaseSHA        string            `json:"base_sha"`
	Mergeable      *bool             `json:"mergeable"`
	MergeableState string            `json:"mergeable_state"`
	Commits        int               `json:"commits"`
	Additions      int               `json:"additions"`
	Deletions      int               `json:"deletions"`
	ChangedFiles   int               `json:"changed_files"`
	Files          []pullRequestFile `json:"files"`
	FilesTruncated bool              `json:"files_truncated,omitempty"`
	Checks         *checkSummary     `json:"checks"`
	// ChecksError says why the checks could not be read, such as a token
	// without Checks: read, rather than failing the whole read.
	ChecksError string `json:"checks_error,omitempty"`
	Untrusted   bool   `json:"untrusted"`
}

func (e *engine) readPullRequest(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*pullRequestDetail, error) {
	number, _ := req.IntParam("number")
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	d := &pullRequestDetail{
		pullRequestSummary: pullRequestSummary{
			Number: pr.Number, Title: capText(stripControl(pr.Title), maxTitle), State: pr.State, Draft: pr.Draft,
			Merged: pr.MergedAt != nil, Author: pr.User.Login, Head: pr.Head.Ref, HeadSHA: pr.Head.SHA, Base: pr.Base.Ref,
			CreatedAt: pr.CreatedAt, UpdatedAt: pr.UpdatedAt, ClosedAt: pr.ClosedAt, URL: pr.HTMLURL,
			OpenedByMarmot: e.isOurs(r, pr),
		},
		Body: stripControl(pr.Body), BaseSHA: pr.Base.SHA, Mergeable: pr.Mergeable, MergeableState: pr.MergeableState,
		Commits: pr.Commits, Additions: pr.Additions, Deletions: pr.Deletions, ChangedFiles: pr.ChangedFiles,
		Files: []pullRequestFile{}, Untrusted: true,
	}
	if pr.Head.Repo != nil {
		d.HeadRepo = pr.Head.Repo.FullName
	}
	if len(d.Body) > maxReadBodyBytes {
		d.Body, d.BodyTruncated = capText(d.Body, maxReadBodyBytes), true
	}
	files, err := e.pullRequestFiles(ctx, r, number, maxPullRequestFiles)
	if err != nil {
		return nil, err
	}
	d.FilesTruncated = len(files) >= maxPullRequestFiles && pr.ChangedFiles > len(files)
	for _, f := range files {
		pf := pullRequestFile{Path: stripControl(f.Filename), PreviousPath: stripControl(f.PreviousFilename), Status: f.Status,
			Additions: f.Additions, Deletions: f.Deletions, Patch: stripControl(f.Patch), NoPatch: f.Patch == ""}
		if holdsSecrets(f.Filename) || holdsSecrets(f.PreviousFilename) {
			pf.Patch, pf.NoPatch = "", true
		}
		if len(pf.Patch) > maxPatchBytes {
			pf.Patch, pf.PatchTruncated = capText(pf.Patch, maxPatchBytes), true
		}
		d.Files = append(d.Files, pf)
	}
	if d.Checks, err = e.checksOf(ctx, r, pr.Head.SHA); err != nil {
		d.Checks, d.ChecksError = &checkSummary{State: "unknown", Checks: []checkResult{}}, err.Error()
	}
	// Patches go first, from the last file back, until the whole read fits
	// the SDK's cap; the files stay listed.
	for i := len(d.Files) - 1; ; {
		data, err := encode(d)
		if err != nil {
			return nil, err
		}
		if len(data) <= readOutputBudget {
			return d, nil
		}
		if i < 0 {
			return nil, fmt.Errorf("pull request #%d is too large to read even without its patches", number)
		}
		if d.Files[i].Patch != "" {
			d.Files[i].Patch, d.Files[i].PatchTruncated = "", true
		}
		i--
	}
}
