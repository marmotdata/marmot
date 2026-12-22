package gitea

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// commentMarker is appended, hidden, to every comment, issue and pull request the plugin writes, so the delete and close tools can refuse what it did not write.
	commentMarker = "<!-- created-by: marmot -->"
	// footerRule starts the footer the plugin appends to what it writes.
	footerRule = "\n\n---\n"
	// issueKeyMarker prefixes the hidden key open_issue writes into each issue, the way a fingerprint names a pull request's branch.
	issueKeyMarker = "<!-- marmot-issue: "
	// maxOwnItems bounds how many of the most recent issues or pull requests are searched for one the plugin already opened for the same key.
	maxOwnItems = 300
	diffContext = 3
)

// engine plans and executes the plugin's tools against one owner.
type engine struct {
	c      *client
	config *Config
}

func newEngine(rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := config.newAPIClient(fmt.Sprintf("marmot-plugin-gitea/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config}, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	diff         string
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
		Diff:         p.diff,
		Precondition: p.precondition,
		Warnings:     p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw. Gitea has no conditional writes for most of these calls, so the check is a fresh read just before the write.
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
	repo := req.StringParam("repo")
	// Refused before anything is read from the repository.
	if !e.config.Tools.writable(repo) {
		return nil, fmt.Errorf("repository %s is %w: allow it in tools.repos", repo, ErrOutOfScope)
	}
	r, err := repositoryInScope(ctx, e.c, e.config, repo)
	if err != nil {
		return nil, err
	}
	if r.Archived {
		return nil, fmt.Errorf("repository %s is archived and read-only: %w", r.FullName, ErrState)
	}
	switch req.Tool {
	case toolOpenPullRequest:
		return e.openPullRequest(ctx, r, req)
	case toolClosePullRequest:
		return e.setPullRequestState(ctx, r, req, "closed")
	case toolReopenPullRequest:
		return e.setPullRequestState(ctx, r, req, "open")
	case toolCommentPull:
		return e.comment(ctx, r, req, true)
	case toolDeleteComment:
		return e.deleteComment(ctx, r, req, true)
	case toolOpenIssue:
		return e.openIssue(ctx, r, req)
	case toolCloseIssue:
		return e.setIssueState(ctx, r, req, "closed")
	case toolReopenIssue:
		return e.setIssueState(ctx, r, req, "open")
	case toolCommentIssue:
		return e.comment(ctx, r, req, false)
	case toolDeleteIssueComment:
		return e.deleteComment(ctx, r, req, false)
	case toolAddLabel:
		return e.setLabel(ctx, r, req, true)
	case toolRemoveLabel:
		return e.setLabel(ctx, r, req, false)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// taskRunOrigin is the origin of a request made by a Marmot task run.
var taskRunOrigin = regexp.MustCompile(`^task_run:([0-9a-f-]{36})$`)

// footer is appended to everything the plugin writes for people to read. It names the task run when the origin is exactly one, and never shows the identity or anything else a person or the agent chose.
func footer(verb, origin string) string {
	text := verb + " by Marmot"
	if m := taskRunOrigin.FindStringSubmatch(origin); m != nil {
		text += " (task run " + m[1] + ")"
	}
	return footerRule + "<sub>" + text + "</sub>\n" + commentMarker
}

// withoutFooter is what the plugin was asked to write, less its footer.
func withoutFooter(body string) string {
	if i := strings.LastIndex(body, footerRule); i >= 0 {
		return body[:i]
	}
	return body
}

// ownLogin is the login the token writes as.
func (e *engine) ownLogin(ctx context.Context) (string, error) {
	var me account
	if err := e.c.get(ctx, "/user", nil, &me); err != nil {
		return "", fmt.Errorf("checking who the token is: %w", err)
	}
	if me.Login == "" {
		return "", fmt.Errorf("%w: the token has no login", ErrNotOurs)
	}
	return me.Login, nil
}

// edit is one slot of open_pull_request.
type edit struct {
	path, old, new string
}

func editsOf(req pluginsdk.ToolRequest) ([]edit, error) {
	var edits []edit
	for i := 1; i <= maxEdits; i++ {
		p, okPath := req.Params[fmt.Sprintf("path_%d", i)]
		o, okOld := req.Params[fmt.Sprintf("old_%d", i)]
		n, okNew := req.Params[fmt.Sprintf("new_%d", i)]
		if !okPath && !okOld && !okNew {
			continue
		}
		if !okPath || !okOld || !okNew {
			return nil, fmt.Errorf("edit %d needs path_%d, old_%d and new_%d together", i, i, i, i)
		}
		ed := edit{path: fmt.Sprint(p), old: fmt.Sprint(o), new: fmt.Sprint(n)}
		if ed.old == "" {
			return nil, fmt.Errorf("old_%d is empty: an edit replaces text that is already in the file", i)
		}
		if ed.old == ed.new {
			return nil, fmt.Errorf("edit %d changes nothing", i)
		}
		edits = append(edits, ed)
	}
	if len(edits) == 0 {
		return nil, fmt.Errorf("no edits: give at least path_1, old_1 and new_1")
	}
	return edits, nil
}

// checkPath refuses a path that is not a plain path inside the tree: no absolute paths, traversal, empty segments or .git, whatever the pattern already let through.
func checkPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.ContainsAny(p, "\\\x00") {
		return fmt.Errorf("%q is %w", p, ErrBadPath)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".git") {
			return fmt.Errorf("%q is %w", p, ErrBadPath)
		}
	}
	return nil
}

// ciPrefixes are where Gitea and Forgejo read Actions workflows and local actions. A pull request from a branch in the same repository runs its own version of these, with the repository's secrets, before anyone reviews it.
var ciPrefixes = []string{
	".gitea/workflows/", ".gitea/actions/",
	".forgejo/workflows/", ".forgejo/actions/",
	".github/workflows/", ".github/actions/",
}

// isCIPath reports whether a path defines CI, matched without case so no spelling slips past on a case-insensitive checkout.
func isCIPath(p string) bool {
	lower := strings.ToLower(p)
	return slices.ContainsFunc(ciPrefixes, func(prefix string) bool { return strings.HasPrefix(lower, prefix) })
}

var refSegment = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// checkRef holds a ref to git's own rules, within what the pattern allows.
func checkRef(ref string) error {
	if strings.HasSuffix(ref, ".lock") || strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") {
		return fmt.Errorf("%q is not a valid branch, tag or commit", ref)
	}
	for _, seg := range strings.Split(ref, "/") {
		if !refSegment.MatchString(seg) {
			return fmt.Errorf("%q is not a valid branch, tag or commit", ref)
		}
	}
	return nil
}

// fileChange is one file open_pull_request rewrites.
type fileChange struct {
	path    string
	oldSHA  string
	oldText string
	newText string
}

// checkEdits reads a request's edits and holds them to the runner's limits, returning them with the distinct paths they touch.
func (e *engine) checkEdits(req pluginsdk.ToolRequest) ([]edit, []string, error) {
	edits, err := editsOf(req)
	if err != nil {
		return nil, nil, err
	}
	if limit := e.config.Tools.maxEdits(); len(edits) > limit {
		return nil, nil, fmt.Errorf("%d edits is above the pipeline's tools.max_edits of %d", len(edits), limit)
	}
	var paths []string
	for _, ed := range edits {
		if err := checkPath(ed.path); err != nil {
			return nil, nil, err
		}
		if isCIPath(ed.path) && !e.config.Tools.AllowCIChanges {
			return nil, nil, fmt.Errorf("%s is %w, which a pull request from this repository would run unreviewed with its secrets; set tools.allow_ci_changes to allow it: %w", ed.path, ErrCIPath, ErrOutOfScope)
		}
		if !slices.Contains(paths, ed.path) {
			paths = append(paths, ed.path)
		}
	}
	if limit := e.config.Tools.maxFiles(); len(paths) > limit {
		return nil, nil, fmt.Errorf("%d files is above the pipeline's tools.max_files of %d", len(paths), limit)
	}
	return edits, paths, nil
}

// applyEdits reads each path at commit and applies the edits to it, refusing an edit whose old text does not occur exactly once.
func (e *engine) applyEdits(ctx context.Context, r *repository, commit string, edits []edit, paths []string) ([]*fileChange, error) {
	repo := repoPath(e.config.Owner, r.Name)
	var files []*fileChange
	for _, p := range paths {
		f, err := readFile(ctx, e.c, repo, p, commit)
		if err != nil {
			if isNotFound(err) {
				return nil, fmt.Errorf("%s does not exist at %s: the plugin edits existing files only", p, shortSHA(commit))
			}
			return nil, fmt.Errorf("reading %s: %w", p, err)
		}
		if f.Type != "file" {
			return nil, fmt.Errorf("%s is a %s, not a file: %w", p, f.Type, ErrBadPath)
		}
		if f.Size > int64(e.config.Tools.maxFileBytes()) {
			return nil, fmt.Errorf("%s is %d bytes, above the pipeline's tools.max_file_bytes of %d", p, f.Size, e.config.Tools.maxFileBytes())
		}
		data, err := f.decode()
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", p, err)
		}
		if isBinary(data) {
			return nil, fmt.Errorf("%s is binary; only text files can be edited", p)
		}
		files = append(files, &fileChange{path: p, oldSHA: f.SHA, oldText: string(data), newText: string(data)})
	}
	for i, ed := range edits {
		fc := files[slices.Index(paths, ed.path)]
		if n := strings.Count(fc.newText, ed.old); n != 1 {
			return nil, fmt.Errorf("old_%d occurs %d times in %s at %s; it must occur exactly once", i+1, n, ed.path, shortSHA(commit))
		}
		fc.newText = strings.Replace(fc.newText, ed.old, ed.new, 1)
	}
	for _, fc := range files {
		if len(fc.newText) > e.config.Tools.maxFileBytes() {
			return nil, fmt.Errorf("%s would be %d bytes, above the pipeline's tools.max_file_bytes of %d", fc.path, len(fc.newText), e.config.Tools.maxFileBytes())
		}
		if fc.newText == fc.oldText {
			return nil, fmt.Errorf("the edits leave %s unchanged", fc.path)
		}
	}
	return files, nil
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// branchName is the same for a plan and its execution, which carry the same origin and parameters, and differs for any other request, so executing twice finds the branch already there instead of opening a second pull request. With a fingerprint it depends on the name and the fingerprint only, so every request for one finding names one branch.
func branchName(req pluginsdk.ToolRequest) string {
	name := req.StringParam("branch")
	if name == "" {
		name = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(req.StringParam("title")), "-"), "-")
		if len(name) > 40 {
			name = strings.TrimRight(name[:40], "-")
		}
		if name == "" {
			name = "change"
		}
	}
	if fp := req.StringParam("fingerprint"); fp != "" {
		return name + "-" + fp
	}
	return name + "-" + requestHash(req)[:8]
}

// requestHash names one request: its origin and parameters.
func requestHash(req pluginsdk.ToolRequest) string {
	params, _ := json.Marshal(req.Params)
	sum := sha256.Sum256([]byte(req.Origin + "\x00" + string(params)))
	return hex.EncodeToString(sum[:])
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func (e *engine) branchHead(ctx context.Context, r *repository, name string) (string, error) {
	var b branch
	if err := e.c.get(ctx, repoPath(e.config.Owner, r.Name)+"/branches/"+escapePath(name), nil, &b); err != nil {
		return "", err
	}
	if b.Commit.ID == "" {
		return "", fmt.Errorf("branch %s has no commit", name)
	}
	return b.Commit.ID, nil
}

// firstPages reads up to max items of a list, most recent first as the query asks, without failing on a longer list: the callers only look for something recent.
func firstPages[T any](ctx context.Context, c *client, path string, query url.Values, max int) ([]T, error) {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	q.Set("limit", strconv.Itoa(pageSize))
	var out []T
	for page := 1; len(out) < max; page++ {
		q.Set("page", strconv.Itoa(page))
		var items []T
		if err := c.get(ctx, path, q, &items); err != nil {
			return nil, err
		}
		out = append(out, items...)
		if len(items) == 0 || len(items) < pageSize {
			break
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

func (e *engine) openPullRequest(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	edits, paths, err := e.checkEdits(req)
	if err != nil {
		return nil, err
	}
	base := req.StringParam("base")
	if base == "" {
		base = r.DefaultBranch
	}
	if err := checkRef(base); err != nil {
		return nil, err
	}
	repo := repoPath(e.config.Owner, r.Name)
	fullName := e.config.Owner + "/" + r.Name
	branch := e.config.Tools.branchPrefix() + branchName(req)
	fingerprint := req.StringParam("fingerprint")
	if fingerprint != "" {
		existing, err := e.proposed(ctx, r, branch)
		if err != nil || existing != nil {
			return existing, err
		}
	}
	switch _, err := e.branchHead(ctx, r, branch); {
	case err == nil && fingerprint != "":
		return nil, fmt.Errorf("branch %s already exists with no pull request from it, so it is not this plugin's to change: %w", branch, ErrState)
	case err == nil:
		return nil, fmt.Errorf("branch %s already exists, so this pull request may already be open; change the title or branch to open another: %w", branch, ErrState)
	case !isNotFound(err):
		return nil, fmt.Errorf("checking for branch %s: %w", branch, err)
	}
	baseSHA, err := e.branchHead(ctx, r, base)
	if err != nil {
		return nil, fmt.Errorf("reading branch %s: %w", base, err)
	}
	files, err := e.applyEdits(ctx, r, baseSHA, edits, paths)
	if err != nil {
		return nil, err
	}

	title, body := req.StringParam("title"), req.StringParam("body")
	beforeFiles, afterFiles := map[string]any{}, map[string]any{}
	var diff strings.Builder
	for _, fc := range files {
		beforeFiles[fc.path] = map[string]string{"blob": fc.oldSHA}
		afterFiles[fc.path] = map[string]int{"bytes": len(fc.newText)}
		diff.WriteString(unifiedDiff(fc.path, fc.oldText, fc.newText))
	}
	p := &prepared{
		target:  fullName + ":" + branch,
		kind:    kindPullRequest,
		summary: fmt.Sprintf("Open a pull request on %s from %s into %s changing %d file(s): %s", fullName, branch, base, len(files), title),
		before:  map[string]any{"base": base, "base_sha": baseSHA, "files": beforeFiles},
		after:   map[string]any{"branch": branch, "files": afterFiles, "pull_request": map[string]any{"title": title, "base": base, "head": branch}},
		diff:    diff.String(),
		// The base's head commit: the branch is made from where the base is when this runs, so a base that moved since the plan refuses the change, and each file's blob is checked by Gitea as well.
		precondition: baseSHA,
		warnings:     []string{"Actions workflows that run on pull requests will run against the new branch"},
	}
	if base != r.DefaultBranch {
		p.warnings = append(p.warnings, fmt.Sprintf("the pull request targets %s, not the default branch %s", base, r.DefaultBranch))
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		changes := make([]map[string]string, 0, len(files))
		for _, fc := range files {
			changes = append(changes, map[string]string{
				"operation": "update",
				"path":      fc.path,
				"sha":       fc.oldSHA,
				"content":   base64.StdEncoding.EncodeToString([]byte(fc.newText)),
			})
		}
		message := fmt.Sprintf("%s\n\nMarmot-Origin: %s\nMarmot-Actor: %s\n", title, req.Origin, req.Identity)
		// Creating the branch fails if it exists, so this never moves a branch someone else made in the meantime.
		if _, err := e.c.do(ctx, http.MethodPost, repo+"/contents", nil, map[string]any{
			"branch": base, "new_branch": branch, "message": message, "files": changes,
		}, nil); err != nil {
			return nil, nil, fmt.Errorf("committing the edits to %s: %w", branch, err)
		}
		var pr pullRequest
		prBody := strings.TrimSpace(body) + footer("Proposed", req.Origin)
		if _, err := e.c.do(ctx, http.MethodPost, repo+"/pulls", nil, map[string]any{"title": title, "head": branch, "base": base, "body": prBody}, &pr); err != nil {
			// The branch is the plugin's own and was made a moment ago, so it is removed rather than left behind with nothing pointing at it.
			if _, derr := e.c.do(ctx, http.MethodDelete, repo+"/branches/"+escapePath(branch), nil, nil, nil); derr != nil {
				log.Warn().Err(derr).Str("branch", branch).Msg("Failed to delete the branch of a pull request that could not be opened")
			}
			return nil, nil, fmt.Errorf("opening the pull request: %w", err)
		}
		after := map[string]any{"branch": branch, "commit": pr.Head.SHA, "files": afterFiles,
			"pull_request": map[string]any{"number": pr.Number, "url": pr.HTMLURL, "title": title, "base": base, "head": branch}}
		undo := &pluginsdk.ToolRequest{Tool: toolClosePullRequest, Params: map[string]any{"repo": r.Name, "number": pr.Number}}
		return after, undo, nil
	}
	return p, nil
}

// proposed looks for the plugin's own pull requests from a fingerprint's branch. An open one is the change already proposed, so the plan is to do nothing and return it. A closed or merged one is a decision someone made, which a later run for the same finding must not undo by opening another. It returns nil, nil when there is none.
func (e *engine) proposed(ctx context.Context, r *repository, branch string) (*prepared, error) {
	prs, err := firstPages[pullRequest](ctx, e.c, repoPath(e.config.Owner, r.Name)+"/pulls", url.Values{"state": {"all"}, "sort": {"recentupdate"}}, maxOwnItems)
	if err != nil {
		return nil, fmt.Errorf("looking for a pull request already open from %s: %w", branch, err)
	}
	for i := range prs {
		pr := &prs[i]
		if pr.Head.Ref != branch || !opensFromOurBranch(e.config, r, pr) {
			continue
		}
		target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, pr.Number)
		if pr.State != "open" {
			return nil, fmt.Errorf("this change was already proposed in %s, which is %s; reopen it rather than proposing it again: %w", target, pullRequestState(pr), ErrState)
		}
		state := map[string]any{"number": pr.Number, "url": pr.HTMLURL, "head": pr.Head.Ref, "state": pr.State}
		return &prepared{
			target:       target,
			kind:         kindPullRequest,
			summary:      fmt.Sprintf("Nothing to change: already proposed in #%d", pr.Number),
			before:       state,
			after:        state,
			precondition: "open#" + strconv.FormatInt(pr.Number, 10),
			run: func(context.Context) (any, *pluginsdk.ToolRequest, error) {
				return state, nil, nil
			},
		}, nil
	}
	return nil, nil
}

// opensFromOurBranch reports whether pr's head is a branch under the prefix in r itself, never a fork's.
func opensFromOurBranch(config *Config, r *repository, pr *pullRequest) bool {
	return pr.Head.Repo != nil && strings.EqualFold(pr.Head.Repo.FullName, config.Owner+"/"+r.Name) &&
		strings.HasPrefix(pr.Head.Ref, config.Tools.branchPrefix())
}

func (e *engine) getPullRequest(ctx context.Context, r *repository, number int64) (*pullRequest, error) {
	var pr pullRequest
	if err := e.c.get(ctx, repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.FormatInt(number, 10), nil, &pr); err != nil {
		return nil, fmt.Errorf("reading pull request %s/%s#%d: %w", e.config.Owner, r.Name, number, err)
	}
	return &pr, nil
}

func (e *engine) getIssue(ctx context.Context, r *repository, number int64) (*issue, error) {
	var is issue
	if err := e.c.get(ctx, repoPath(e.config.Owner, r.Name)+"/issues/"+strconv.FormatInt(number, 10), nil, &is); err != nil {
		return nil, fmt.Errorf("reading issue %s/%s#%d: %w", e.config.Owner, r.Name, number, err)
	}
	return &is, nil
}

// pullRequestPrecondition changes with any push to the pull request and any change to it at all, such as a comment, a label or a state change.
func pullRequestPrecondition(pr *pullRequest) string {
	return pr.Head.SHA + "@" + pr.UpdatedAt.UTC().Format(time.RFC3339)
}

func (e *engine) setPullRequestState(ctx context.Context, r *repository, req pluginsdk.ToolRequest, want string) (*prepared, error) {
	number, _ := req.IntParam("number")
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	if !opensFromOurBranch(e.config, r, pr) {
		return nil, fmt.Errorf("%s is %w: its head is not a %s branch in this repository", target, ErrNotOurs, e.config.Tools.branchPrefix())
	}
	if pullRequestState(pr) == "merged" {
		return nil, fmt.Errorf("%s is merged: %w", target, ErrState)
	}
	if pr.State == want {
		return nil, fmt.Errorf("%s is already %s: %w", target, want, ErrState)
	}
	if want == "open" {
		if _, err := e.branchHead(ctx, r, pr.Head.Ref); err != nil {
			if isNotFound(err) {
				return nil, fmt.Errorf("%s cannot be reopened: its branch %s has been deleted: %w", target, pr.Head.Ref, ErrState)
			}
			return nil, fmt.Errorf("checking branch %s: %w", pr.Head.Ref, err)
		}
	}
	verb, inverse := "Close", toolReopenPullRequest
	if want == "open" {
		verb, inverse = "Reopen", toolClosePullRequest
	}
	return &prepared{
		target:       target,
		kind:         kindPullRequest,
		summary:      fmt.Sprintf("%s %s from %s", verb, target, pr.Head.Ref),
		before:       map[string]string{"state": pr.State},
		after:        map[string]string{"state": want},
		diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", pr.State, want),
		precondition: pullRequestPrecondition(pr),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var updated pullRequest
			if _, err := e.c.do(ctx, http.MethodPatch, repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.FormatInt(number, 10), nil, map[string]string{"state": want}, &updated); err != nil {
				return nil, nil, fmt.Errorf("setting %s %s: %w", target, want, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "number": number}}
			return map[string]string{"state": updated.State}, undo, nil
		},
	}, nil
}

type issueComment struct {
	ID             int64     `json:"id"`
	Body           string    `json:"body"`
	HTMLURL        string    `json:"html_url"`
	IssueURL       string    `json:"issue_url"`
	PullRequestURL string    `json:"pull_request_url"`
	User           account   `json:"user"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// comment posts a comment on an open pull request, or on an open issue when onPull is false.
func (e *engine) comment(ctx context.Context, r *repository, req pluginsdk.ToolRequest, onPull bool) (*prepared, error) {
	number, _ := req.IntParam("number")
	is, err := e.getIssue(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	switch {
	case onPull && is.PullRequest == nil:
		return nil, fmt.Errorf("%s is an issue; use %s: %w", target, toolCommentIssue, ErrState)
	case !onPull && is.PullRequest != nil:
		return nil, fmt.Errorf("%s is a pull request; use %s: %w", target, toolCommentPull, ErrState)
	case is.State != "open":
		return nil, fmt.Errorf("%s is %s; only open ones take comments: %w", target, is.State, ErrState)
	case is.Locked:
		return nil, fmt.Errorf("%s is locked: %w", target, ErrState)
	}
	inverse := toolDeleteIssueComment
	kind := kindIssue
	precondition := is.State + "@" + is.UpdatedAt.UTC().Format(time.RFC3339)
	if onPull {
		inverse, kind = toolDeleteComment, kindPullRequest
		// The comment is about the code as it stands; once someone pushes, it may no longer be true.
		pr, err := e.getPullRequest(ctx, r, number)
		if err != nil {
			return nil, err
		}
		precondition = pr.Head.SHA
	}
	text := req.StringParam("body")
	body := text + footer("Posted", req.Origin)
	return &prepared{
		target:       target,
		kind:         kind,
		summary:      fmt.Sprintf("Comment on %s", target),
		before:       map[string]any{"state": is.State},
		after:        map[string]any{"state": is.State, "comment": body},
		diff:         "+ comment: " + strconv.Quote(text) + "\n",
		precondition: precondition,
		warnings:     []string{"people watching it are notified when the comment is posted, and deleting it later does not recall that"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var c issueComment
			if _, err := e.c.do(ctx, http.MethodPost, repoPath(e.config.Owner, r.Name)+"/issues/"+strconv.FormatInt(number, 10)+"/comments", nil, map[string]string{"body": body}, &c); err != nil {
				return nil, nil, fmt.Errorf("commenting on %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "comment_id": c.ID}}
			return map[string]any{"comment_id": c.ID, "url": c.HTMLURL}, undo, nil
		},
	}, nil
}

var itemNumber = regexp.MustCompile(`/(issues|pulls)/([0-9]+)$`)

// deleteComment deletes a comment the plugin posted on a pull request, or on an issue when onPull is false. The marker is plain text anyone can paste, so the comment must also be written by the token's own user.
func (e *engine) deleteComment(ctx context.Context, r *repository, req pluginsdk.ToolRequest, onPull bool) (*prepared, error) {
	id, _ := req.IntParam("comment_id")
	repo := repoPath(e.config.Owner, r.Name)
	var c issueComment
	if err := e.c.get(ctx, repo+"/issues/comments/"+strconv.FormatInt(id, 10), nil, &c); err != nil {
		return nil, fmt.Errorf("reading comment %d: %w", id, err)
	}
	target := fmt.Sprintf("%s/%s comment %d", e.config.Owner, r.Name, id)
	link := c.IssueURL
	if link == "" {
		link = c.PullRequestURL
	}
	u, err := url.Parse(link)
	m := itemNumber.FindStringSubmatch(link)
	if err != nil || m == nil || !strings.HasSuffix(strings.ToLower(u.Path), strings.ToLower("/"+e.config.Owner+"/"+r.Name+"/"+m[1]+"/"+m[2])) {
		return nil, fmt.Errorf("%s is not on an issue or pull request of this repository: %w", target, ErrOutOfScope)
	}
	number, _ := strconv.ParseInt(m[2], 10, 64)
	is, err := e.getIssue(ctx, r, number)
	if err != nil {
		return nil, err
	}
	switch {
	case onPull && is.PullRequest == nil:
		return nil, fmt.Errorf("%s is on an issue; use %s: %w", target, toolDeleteIssueComment, ErrState)
	case !onPull && is.PullRequest != nil:
		return nil, fmt.Errorf("%s is on a pull request; use %s: %w", target, toolDeleteComment, ErrState)
	}
	if !strings.HasSuffix(strings.TrimSpace(c.Body), commentMarker) {
		return nil, fmt.Errorf("%s is %w: it has no Marmot marker", target, ErrNotOurs)
	}
	login, err := e.ownLogin(ctx)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(login, c.User.Login) {
		return nil, fmt.Errorf("%s is %w: it was written by %s", target, ErrNotOurs, c.User.Login)
	}
	inverse := toolCommentIssue
	if onPull {
		inverse = toolCommentPull
	}
	text := withoutFooter(c.Body)
	return &prepared{
		target:       target,
		kind:         kindComment,
		summary:      fmt.Sprintf("Delete %s on #%d", target, number),
		before:       map[string]any{"comment": c.Body},
		after:        map[string]any{},
		diff:         "- comment: " + strconv.Quote(text) + "\n",
		precondition: c.UpdatedAt.UTC().Format(time.RFC3339Nano),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			if _, err := e.c.do(ctx, http.MethodDelete, repo+"/issues/comments/"+strconv.FormatInt(id, 10), nil, nil, nil); err != nil {
				return nil, nil, fmt.Errorf("deleting %s: %w", target, err)
			}
			if strings.TrimSpace(text) == "" {
				return map[string]any{}, nil, nil
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "number": number, "body": capText(text, pluginsdk.MaxStringParamLength)}}
			return map[string]any{}, undo, nil
		},
	}, nil
}

// issueKey names what open_issue was asked for: the fingerprint, or else a hash of the request, so executing one request twice finds its issue rather than opening a second.
func issueKey(req pluginsdk.ToolRequest) string {
	if fp := req.StringParam("fingerprint"); fp != "" {
		return fp
	}
	return "request-" + requestHash(req)[:16]
}

func issueState(is *issue) map[string]any {
	return map[string]any{"number": is.Number, "url": is.HTMLURL, "title": oneLine(is.Title), "state": is.State}
}

// isOwnIssue reports whether the plugin opened an issue: written by the token's user and carrying the plugin's marker, which on its own anyone could paste.
func isOwnIssue(is *issue, login string) bool {
	return is.PullRequest == nil && strings.EqualFold(is.User.Login, login) && strings.Contains(is.Body, commentMarker)
}

func (e *engine) openIssue(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	if !r.HasIssues {
		return nil, fmt.Errorf("%s/%s has issues turned off: %w", e.config.Owner, r.Name, ErrState)
	}
	// Without knowing who the plugin writes as, it cannot tell its issues from anyone's, so it cannot avoid opening a duplicate.
	login, err := e.ownLogin(ctx)
	if err != nil {
		return nil, fmt.Errorf("cannot check for an issue already open: %w", err)
	}
	key := issueKey(req)
	marker := issueKeyMarker + key + " -->"
	fullName := e.config.Owner + "/" + r.Name
	own, err := firstPages[issue](ctx, e.c, repoPath(e.config.Owner, r.Name)+"/issues",
		url.Values{"created_by": {login}, "state": {"all"}, "type": {"issues"}}, maxOwnItems)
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
			return nil, fmt.Errorf("this was already reported and closed as %s; reopen that issue rather than reporting it again: %w", target, ErrState)
		}
		state := issueState(is)
		return &prepared{
			target:       target,
			kind:         kindIssue,
			summary:      fmt.Sprintf("Nothing to change: already reported as #%d on %s", is.Number, fullName),
			before:       state,
			after:        state,
			precondition: "open#" + strconv.FormatInt(is.Number, 10),
			run: func(context.Context) (any, *pluginsdk.ToolRequest, error) {
				return state, nil, nil
			},
		}, nil
	}

	title, text := req.StringParam("title"), req.StringParam("body")
	body := strings.TrimSpace(text) + footer("Reported", req.Origin) + "\n" + marker
	return &prepared{
		target:  fullName,
		kind:    kindIssue,
		summary: fmt.Sprintf("Open an issue on %s: %s", fullName, title),
		before:  map[string]any{},
		after:   map[string]any{"title": title, "body": body},
		diff:    "+ title: " + strconv.Quote(title) + "\n+ body: " + strconv.Quote(text) + "\n",
		// An issue opened for the key in the meantime changes the plan to returning it, which no longer matches this.
		precondition: "new:" + key,
		warnings:     []string{"people watching the repository are notified when the issue is opened, and closing it later does not recall that"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var is issue
			if _, err := e.c.do(ctx, http.MethodPost, repoPath(e.config.Owner, r.Name)+"/issues", nil, map[string]string{"title": title, "body": body}, &is); err != nil {
				return nil, nil, fmt.Errorf("opening an issue on %s: %w", fullName, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: toolCloseIssue, Params: map[string]any{"repo": r.Name, "number": is.Number}}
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
		return nil, fmt.Errorf("%s is a pull request; use %s or %s: %w", target, toolClosePullRequest, toolReopenPullRequest, ErrState)
	}
	login, err := e.ownLogin(ctx)
	if err != nil {
		return nil, err
	}
	if !isOwnIssue(is, login) {
		return nil, fmt.Errorf("%s is %w: it was opened by %s, or has no Marmot marker", target, ErrNotOurs, is.User.Login)
	}
	if is.State == want {
		return nil, fmt.Errorf("%s is already %s: %w", target, want, ErrState)
	}
	verb, inverse := "Close", toolReopenIssue
	if want == "open" {
		verb, inverse = "Reopen", toolCloseIssue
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
			if _, err := e.c.do(ctx, http.MethodPatch, repoPath(e.config.Owner, r.Name)+"/issues/"+strconv.FormatInt(number, 10), nil, map[string]string{"state": want}, &updated); err != nil {
				return nil, nil, fmt.Errorf("setting %s %s: %w", target, want, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "number": number}}
			return map[string]string{"state": updated.State}, undo, nil
		},
	}, nil
}

// findLabel looks a label up by its exact name among the repository's labels and, for an organisation, the organisation's.
func (e *engine) findLabel(ctx context.Context, r *repository, name string) (*label, error) {
	labels, err := getPaged[label](ctx, e.c, repoPath(e.config.Owner, r.Name)+"/labels", nil, maxChildren)
	if err != nil {
		return nil, fmt.Errorf("listing the labels of %s: %w", r.FullName, err)
	}
	orgLabels, err := getPaged[label](ctx, e.c, "/orgs/"+url.PathEscape(e.config.Owner)+"/labels", nil, maxChildren)
	if err := optional(err); err != nil {
		return nil, fmt.Errorf("listing the labels of %s: %w", e.config.Owner, err)
	}
	for _, l := range append(labels, orgLabels...) {
		if l.Name == name {
			return &l, nil
		}
	}
	return nil, fmt.Errorf("%s has no label %q; the plugin never creates labels: %w", r.FullName, name, ErrState)
}

// setLabel adds a label to, or removes it from, an issue or pull request.
func (e *engine) setLabel(ctx context.Context, r *repository, req pluginsdk.ToolRequest, add bool) (*prepared, error) {
	number, _ := req.IntParam("number")
	name := req.StringParam("label")
	is, err := e.getIssue(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	l, err := e.findLabel(ctx, r, name)
	if err != nil {
		return nil, err
	}
	current := labelNames(is.Labels)
	has := slices.Contains(current, name)
	switch {
	case add && has:
		return nil, fmt.Errorf("%s already has label %q: %w", target, name, ErrState)
	case !add && !has:
		return nil, fmt.Errorf("%s does not have label %q: %w", target, name, ErrState)
	case add && l.Exclusive:
		return nil, fmt.Errorf("label %q is exclusive: adding it removes the other labels in its scope, which remove_label cannot put back: %w", name, ErrState)
	}
	next := slices.DeleteFunc(slices.Clone(current), func(s string) bool { return s == name })
	verb, inverse := "Remove label "+strconv.Quote(name)+" from", toolAddLabel
	if add {
		next = append(next, name)
		verb, inverse = "Add label "+strconv.Quote(name)+" to", toolRemoveLabel
	}
	sorted := func(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }
	path := repoPath(e.config.Owner, r.Name) + "/issues/" + strconv.FormatInt(number, 10) + "/labels"
	return &prepared{
		target:       target,
		kind:         kindLabel,
		summary:      fmt.Sprintf("%s %s", verb, target),
		before:       map[string]any{"labels": sorted(current)},
		after:        map[string]any{"labels": sorted(next)},
		diff:         fmt.Sprintf("- labels: %s\n+ labels: %s\n", strings.Join(sorted(current), ", "), strings.Join(sorted(next), ", ")),
		precondition: "labels:" + strings.Join(sorted(current), ",") + "@" + is.UpdatedAt.UTC().Format(time.RFC3339),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var err error
			if add {
				_, err = e.c.do(ctx, http.MethodPost, path, nil, map[string]any{"labels": []int64{l.ID}}, nil)
			} else {
				_, err = e.c.do(ctx, http.MethodDelete, path+"/"+strconv.FormatInt(l.ID, 10), nil, nil, nil)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("changing the labels of %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "number": number, "label": name}}
			return map[string]any{"labels": sorted(next)}, undo, nil
		},
	}, nil
}

// unifiedDiff renders a change as a unified diff. An edit that keeps the line count is shown line by line; one that adds or removes lines is shown as the block between the lines both sides share at the start and end, so every line an approver is asked about is in the diff.
func unifiedDiff(path, before, after string) string {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	if len(a) != len(b) {
		return blockDiff(path, a, b)
	}
	var changed []int
	for i := range a {
		if a[i] != b[i] {
			changed = append(changed, i)
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	for i := 0; i < len(changed); {
		start := max(changed[i]-diffContext, 0)
		end := changed[i]
		j := i
		// Changes close enough to share context share a hunk.
		for j < len(changed) && changed[j] <= end+2*diffContext {
			end = changed[j]
			j++
		}
		end = min(end+diffContext, len(a)-1)
		n := end - start + 1
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", start+1, n, start+1, n)
		for k := start; k <= end; k++ {
			if a[k] == b[k] {
				fmt.Fprintf(&out, " %s\n", a[k])
				continue
			}
			fmt.Fprintf(&out, "-%s\n+%s\n", a[k], b[k])
		}
		i = j
	}
	return out.String()
}

// blockDiff renders the lines between a and b's common first and last lines as one hunk, with diffContext lines of context on each side.
func blockDiff(path string, a, b []string) string {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	start := max(prefix-diffContext, 0)
	endA := min(len(a)-suffix+diffContext, len(a))
	endB := min(len(b)-suffix+diffContext, len(b))

	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", start+1, endA-start, start+1, endB-start)
	for k := start; k < prefix; k++ {
		fmt.Fprintf(&out, " %s\n", a[k])
	}
	for k := prefix; k < len(a)-suffix; k++ {
		fmt.Fprintf(&out, "-%s\n", a[k])
	}
	for k := prefix; k < len(b)-suffix; k++ {
		fmt.Fprintf(&out, "+%s\n", b[k])
	}
	for k := len(a) - suffix; k < endA; k++ {
		fmt.Fprintf(&out, " %s\n", a[k])
	}
	return out.String()
}
