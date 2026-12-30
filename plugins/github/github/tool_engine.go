package github

import (
	"cmp"
	"context"
	"crypto/sha1" //nolint:gosec // G505: git's own object id, not a security hash
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	// commentMarker is appended, hidden, to every comment the plugin posts,
	// so delete_comment can refuse comments it did not write.
	commentMarker = "<!-- created-by: marmot -->"
	// footerRule starts the footer the plugin appends to what it writes. It
	// also starts the footer of comments posted before the footer changed.
	footerRule = "\n\n---\n"
	// symlinkMode and submoduleType are git entries that are not files.
	symlinkMode   = "120000"
	submoduleType = "commit"
	// maxEarlierPulls is how many of the newest pull requests are searched for one an earlier release opened.
	maxEarlierPulls = 300
)

// engine plans and executes the plugin's tools against one owner.
type engine struct {
	client *client
	config *Config
}

func newEngine(rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	return newEngineFor(rawConfig, origin, "")
}

// newToolEngine is newEngine for one request, asking an installation token
// for the Actions permission only when the tool needs it.
func newToolEngine(rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	return newEngineFor(rawConfig, req.Origin, req.Tool)
}

func newEngineFor(rawConfig pluginsdk.RawConfig, origin, tool string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII
	// without spaces, so it cannot split the header.
	c, err := config.newAPIClient(config.toolPermissionsFor(tool), fmt.Sprintf("marmot-plugin-github/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{client: c, config: config}, nil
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

// Execute runs a read, or a write only if its target is still in the state
// its plan saw. GitHub has no conditional write for most of these calls, so
// the check is a fresh read just before the write; open_pull_request is the
// exception that needs none, since its commit is built on the planned base
// commit itself and never on whatever the branch points at by then.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if isRead(req.Tool) {
		return e.read(ctx, req)
	}
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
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
	r, err := repositoryInScope(ctx, e.client, e.config, repo)
	if err != nil {
		return nil, err
	}
	if r.Archived {
		return nil, fmt.Errorf("repository %s is archived and read-only", r.FullName)
	}
	switch req.Tool {
	case toolOpenPullRequest:
		return e.openPullRequest(ctx, r, req)
	case toolClosePullRequest:
		return e.setPullRequestState(ctx, r, req, "closed")
	case toolReopenPullRequest:
		return e.setPullRequestState(ctx, r, req, "open")
	case toolComment:
		return e.comment(ctx, r, req)
	case toolDeleteComment:
		return e.deleteComment(ctx, r, req)
	case toolPush:
		return e.pushToPullRequest(ctx, r, req)
	case toolRevertCommit:
		return e.revertCommit(ctx, r, req)
	case toolReview:
		return e.review(ctx, r, req)
	case toolWithdrawReview:
		return e.withdrawReview(ctx, r, req)
	case toolMerge:
		return e.merge(ctx, r, req)
	case toolOpenRevert:
		return e.openRevert(ctx, r, req)
	case toolUndoPullRequest:
		return e.undoPullRequest(ctx, r, req)
	case toolOpenIssue:
		return e.openIssue(ctx, r, req)
	case toolCloseIssue:
		return e.setIssueState(ctx, r, req, "closed")
	case toolReopenIssue:
		return e.setIssueState(ctx, r, req, "open")
	case toolCommentIssue:
		return e.commentOnIssue(ctx, r, req)
	case toolDeleteIssueComment:
		return e.deleteIssueComment(ctx, r, req)
	case toolAddLabel:
		return e.setLabel(ctx, r, req, true)
	case toolRemoveLabel:
		return e.setLabel(ctx, r, req, false)
	case toolAssignIssue:
		return e.setAssignee(ctx, r, req, true)
	case toolUnassignIssue:
		return e.setAssignee(ctx, r, req, false)
	case toolRerunFailedJobs:
		return e.rerunFailedJobs(ctx, r, req)
	case toolCancelWorkflowRun:
		return e.cancelWorkflowRun(ctx, r, req)
	case toolDispatchWorkflow:
		return e.dispatchWorkflow(ctx, r, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// edit is one slot of open_pull_request or push_to_pull_request.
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
		ed := edit{path: p.(string), old: o.(string), new: n.(string)}
		if ed.old == "" {
			return nil, fmt.Errorf("old_%d is empty: an edit replaces text that is already in the file", i)
		}
		if ed.old == ed.new {
			return nil, fmt.Errorf("edit %d changes nothing", i)
		}
		edits = append(edits, ed)
	}
	return edits, nil
}

// checkPath refuses a path that is not a plain path inside the tree: no
// absolute paths, traversal, empty segments or .git, whatever the pattern
// already let through.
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

// checkEdits reads a request's edits and holds them to the runner's
// limits, returning them with the distinct paths they touch.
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
		if err := e.checkCIPath(ed.path); err != nil {
			return nil, nil, err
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

// applyEdits reads each path in the tree of commit and applies the edits to
// it, refusing an edit whose old text does not occur exactly once.
func (e *engine) applyEdits(ctx context.Context, r *repository, commit gitCommit, edits []edit, paths []string) ([]*fileChange, error) {
	walker := &treeWalker{client: e.client, repo: repoPath(e.config.Owner, r.Name), cache: map[string]*tree{}}
	if err := e.checkActionFiles(ctx, walker, commit.Tree.SHA, paths); err != nil {
		return nil, err
	}
	var files []*fileChange
	for _, p := range paths {
		fc, err := e.readForEdit(ctx, walker, commit.Tree.SHA, p)
		if err != nil {
			return nil, err
		}
		files = append(files, fc)
	}
	for i, ed := range edits {
		fc := files[slices.Index(paths, ed.path)]
		if n := strings.Count(fc.newText, ed.old); n != 1 {
			return nil, fmt.Errorf("old_%d occurs %d times in %s at %s; it must occur exactly once", i+1, n, ed.path, shortSHA(commit.SHA))
		}
		fc.newText = strings.Replace(fc.newText, ed.old, ed.new, 1)
	}
	for _, fc := range files {
		if int64(len(fc.newText)) > e.config.Tools.maxFileBytes() {
			return nil, fmt.Errorf("%s would be %d bytes, above the pipeline's tools.max_file_bytes of %d", fc.path, len(fc.newText), e.config.Tools.maxFileBytes())
		}
		if fc.newText == fc.oldText {
			return nil, fmt.Errorf("the edits leave %s unchanged", fc.path)
		}
		fc.newSHA = blobSHA(fc.newText)
	}
	return files, nil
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
	fullName := e.config.Owner + "/" + r.Name
	branch := e.config.Tools.branchPrefix() + branchName(req)
	if req.StringParam("fingerprint") != "" {
		existing, err := e.proposed(ctx, r, branch)
		if err == nil && existing == nil {
			existing, err = e.proposedBefore(ctx, r, req.StringParam("fingerprint"))
		}
		if err != nil || existing != nil {
			return existing, err
		}
	}
	switch err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/git/ref/heads/"+escapePath(branch), nil, nil, &gitRef{}); {
	case err == nil && req.StringParam("fingerprint") != "":
		return nil, fmt.Errorf("branch %s already exists with no pull request from it, so it is not this plugin's to change", branch)
	case err == nil:
		return nil, fmt.Errorf("branch %s already exists, so this pull request may already be open; change the title or branch to open another", branch)
	case !isNotFound(err):
		return nil, fmt.Errorf("checking for branch %s: %w", branch, err)
	}

	var ref gitRef
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/git/ref/heads/"+escapePath(base), nil, nil, &ref); err != nil {
		return nil, fmt.Errorf("reading branch %s: %w", base, err)
	}
	baseSHA := ref.Object.SHA
	var commit gitCommit
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/git/commits/"+url.PathEscape(baseSHA), nil, nil, &commit); err != nil {
		return nil, fmt.Errorf("reading commit %s: %w", baseSHA, err)
	}

	commit.SHA = baseSHA
	files, err := e.applyEdits(ctx, r, commit, edits, paths)
	if err != nil {
		return nil, err
	}

	title, body, draft := capText(inert(req.StringParam("title")), maxTitle), inert(req.StringParam("body")), req.BoolParam("draft")
	diff, err := diffOf(files)
	if err != nil {
		return nil, err
	}
	beforeFiles, afterFiles := map[string]any{}, map[string]any{}
	for _, fc := range files {
		beforeFiles[fc.path] = map[string]string{"blob": fc.oldSHA}
		afterFiles[fc.path] = map[string]string{"blob": fc.newSHA}
	}
	p := &prepared{
		target:       fmt.Sprintf("%s:%s", fullName, branch),
		kind:         kindPullRequest,
		summary:      fmt.Sprintf("Open a pull request on %s from %s into %s changing %d file(s): %s", fullName, branch, base, len(files), title),
		before:       map[string]any{"base": base, "base_sha": baseSHA, "files": beforeFiles},
		after:        map[string]any{"branch": branch, "files": afterFiles, "pull_request": map[string]any{"title": title, "base": base, "head": branch, "draft": draft}},
		diff:         diff,
		precondition: basePrecondition(base, baseSHA),
		warnings:     []string{"workflows that run on pull_request will run against the new branch"},
	}
	if base != r.DefaultBranch {
		p.warnings = append(p.warnings, fmt.Sprintf("the pull request targets %s, not the default branch %s", base, r.DefaultBranch))
	}

	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		repo := repoPath(e.config.Owner, r.Name)
		entries := make([]map[string]string, 0, len(files))
		for _, fc := range files {
			entries = append(entries, map[string]string{"path": fc.path, "mode": fc.newMode, "type": "blob", "content": fc.newText})
		}
		var newTree tree
		if err := e.client.do(ctx, "POST", repo+"/git/trees", nil, map[string]any{"base_tree": commit.Tree.SHA, "tree": entries}, &newTree); err != nil {
			return nil, nil, fmt.Errorf("creating the tree: %w", err)
		}
		message := fmt.Sprintf("%s\n\nMarmot-Origin: %s\nMarmot-Actor: %s\n", title, req.Origin, req.Identity)
		var newCommit gitCommit
		if err := e.client.do(ctx, "POST", repo+"/git/commits", nil, map[string]any{"message": message, "tree": newTree.SHA, "parents": []string{baseSHA}}, &newCommit); err != nil {
			return nil, nil, fmt.Errorf("creating the commit: %w", err)
		}
		prBody := strings.TrimSpace(body) + footer("Proposed", e.config.marmotRoot(), req.Origin)
		pr, err := e.openFrom(ctx, r, branch, newCommit.SHA, map[string]any{"title": title, "head": branch, "base": base, "body": prBody, "draft": draft})
		if err != nil {
			return nil, nil, err
		}
		after := map[string]any{"branch": branch, "commit": newCommit.SHA, "files": afterFiles,
			"pull_request": map[string]any{"number": pr.Number, "url": pr.HTMLURL, "title": title, "base": base, "head": branch, "draft": pr.Draft}}
		undo := &pluginsdk.ToolRequest{Tool: toolUndoPullRequest, Params: map[string]any{"repo": r.Name, "number": int64(pr.Number)}}
		return after, undo, nil
	}
	return p, nil
}

// openFrom creates a branch at commit and opens a pull request from it. When that fails, the branch is removed again.
func (e *engine) openFrom(ctx context.Context, r *repository, branch, commit string, payload map[string]any) (*pullRequest, error) {
	repo := repoPath(e.config.Owner, r.Name)
	// Creating a ref fails if it exists, so this can never move a branch someone else made in the meantime.
	if err := e.client.do(ctx, "POST", repo+"/git/refs", nil, map[string]string{"ref": "refs/heads/" + branch, "sha": commit}, nil); err != nil {
		err = fmt.Errorf("creating branch %s: %w", branch, err)
		// A 4xx made nothing; after any other failure the branch may be there.
		if status := statusOf(err); status < 400 || status >= 500 {
			err = e.cleanUp(ctx, r, branch, commit, err)
		}
		return nil, err
	}
	var pr pullRequest
	if err := e.client.do(ctx, "POST", repo+"/pulls", nil, payload, &pr); err != nil {
		return nil, e.cleanUp(ctx, r, branch, commit, fmt.Errorf("opening the pull request: %w", err))
	}
	return &pr, nil
}

// cleanUp removes the branch of a proposal that failed, and returns failed with what is left. A branch that holds anyone else's commit, or that a pull request was opened from after all, is kept.
func (e *engine) cleanUp(ctx context.Context, r *repository, branch, commit string, failed error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanUpTimeout)
	defer cancel()
	head, err := e.branchHead(ctx, r, branch)
	if isNotFound(err) {
		return failed
	}
	if err == nil && head != commit {
		return fmt.Errorf("%w (branch %s is kept, as it holds other commits)", failed, branch)
	}
	if err == nil {
		var existing *prepared
		if existing, err = e.proposed(ctx, r, branch); existing != nil {
			return fmt.Errorf("%w (a pull request from %s was opened all the same)", failed, branch)
		}
	}
	if err == nil {
		err = e.client.do(ctx, "DELETE", repoPath(e.config.Owner, r.Name)+"/git/refs/heads/"+escapePath(branch), nil, nil, nil)
	}
	if err != nil {
		log.Warn().Err(err).Str("branch", branch).Msg("Failed to remove the branch of a pull request that could not be opened")
		return fmt.Errorf("%w (branch %s may be left behind)", failed, branch)
	}
	return failed
}

// proposed looks for the plugin's own pull requests from a fingerprint's
// branch. An open one is the change already proposed, so the plan is to do
// nothing and return it. A closed or merged one is a decision someone made,
// which a later run for the same finding must not undo by opening another.
// It returns nil, nil when there is none.
func (e *engine) proposed(ctx context.Context, r *repository, branch string) (*prepared, error) {
	prs, err := getPaged[pullRequest](ctx, e.client, repoPath(e.config.Owner, r.Name)+"/pulls",
		url.Values{"state": {"all"}, "head": {e.config.Owner + ":" + branch}}, 100)
	if err != nil {
		return nil, fmt.Errorf("looking for pull requests from %s: %w", branch, err)
	}
	var open, merged, closed *pullRequest
	for i := range prs {
		pr := &prs[i]
		if pr.Head.Ref != branch || !e.isOurs(r, pr) {
			continue
		}
		switch {
		case pr.State == "open":
			open = cmp.Or(open, pr)
		case pr.MergedAt != nil:
			merged = cmp.Or(merged, pr)
		default:
			closed = cmp.Or(closed, pr)
		}
	}
	fullName := e.config.Owner + "/" + r.Name
	switch {
	case open != nil:
	case merged != nil:
		return nil, fmt.Errorf("this change was already merged as %s#%d from %s", fullName, merged.Number, branch)
	case closed != nil:
		return nil, fmt.Errorf("this change was already proposed and closed as %s#%d from %s; reopen that pull request rather than proposing it again", fullName, closed.Number, branch)
	default:
		return nil, nil
	}
	state := map[string]any{"branch": branch, "pull_request": map[string]any{
		"number": open.Number, "url": open.HTMLURL, "title": open.Title, "base": open.Base.Ref, "head": branch, "draft": open.Draft}}
	return &prepared{
		target:  fmt.Sprintf("%s:%s", fullName, branch),
		kind:    kindPullRequest,
		summary: fmt.Sprintf("Nothing to change: already proposed as #%d on %s from %s", open.Number, fullName, branch),
		before:  state,
		after:   state,
		// Bound to the pull request, not its head: a push to it changes
		// nothing about there being nothing to do.
		precondition: fmt.Sprintf("open#%d", open.Number),
		run: func(context.Context) (any, *pluginsdk.ToolRequest, error) {
			return state, nil, nil
		},
	}, nil
}

// endsInHash is a fingerprint no other one ends in, so a branch name that ends in it is its own.
var endsInHash = regexp.MustCompile(`[0-9a-f]{8}$`)

// proposedBefore is proposed for a pull request from an earlier release, which put the title of the first request in the branch's name as well.
func (e *engine) proposedBefore(ctx context.Context, r *repository, fingerprint string) (*prepared, error) {
	prs, err := getPaged[pullRequest](ctx, e.client, repoPath(e.config.Owner, r.Name)+"/pulls", url.Values{"state": {"all"}, "sort": {"created"}, "direction": {"desc"}}, maxEarlierPulls)
	if err != nil {
		return nil, fmt.Errorf("looking for earlier pull requests: %w", err)
	}
	prefix := e.config.Tools.branchPrefix()
	for i := range prs {
		ref := prs[i].Head.Ref
		if e.isOurs(r, &prs[i]) && strings.HasSuffix(ref, "-"+fingerprint) && endsInHash.MatchString(fingerprint) && !strings.HasPrefix(ref, prefix+"finding-") {
			return e.proposed(ctx, r, ref)
		}
	}
	return nil, nil
}

func (e *engine) readForEdit(ctx context.Context, w *treeWalker, rootTree, path string) (*fileChange, error) {
	entry, err := w.lookup(ctx, rootTree, path)
	if err != nil {
		return nil, err
	}
	switch {
	case entry.Type == submoduleType:
		return nil, fmt.Errorf("%s is a submodule, not a file", path)
	case entry.Type != "blob":
		return nil, fmt.Errorf("%s is a directory, not a file", path)
	case entry.Mode == symlinkMode:
		return nil, fmt.Errorf("%s is a symbolic link; edit the file it points at", path)
	case entry.Size > e.config.Tools.maxFileBytes():
		return nil, fmt.Errorf("%s is %d bytes, above the pipeline's tools.max_file_bytes of %d", path, entry.Size, e.config.Tools.maxFileBytes())
	}
	data, err := w.blob(ctx, entry.SHA)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if isBinary(data) {
		return nil, fmt.Errorf("%s is binary", path)
	}
	return &fileChange{path: path, oldMode: entry.Mode, newMode: entry.Mode, oldSHA: entry.SHA, oldText: string(data), newText: string(data)}, nil
}

// treeWalker finds paths one directory at a time, which reads only the
// trees on the way rather than the whole repository.
type treeWalker struct {
	client *client
	repo   string
	cache  map[string]*tree
	// paths holds every entry of a root tree listed whole.
	paths map[string]map[string]treeEntry
	blobs map[string][]byte
}

func (w *treeWalker) tree(ctx context.Context, sha string, recursive bool) (*tree, error) {
	key := sha
	var query url.Values
	if recursive {
		key += "?recursive"
		query = url.Values{"recursive": {"1"}}
	}
	if t, ok := w.cache[key]; ok {
		return t, nil
	}
	var t tree
	if err := w.client.do(ctx, "GET", w.repo+"/git/trees/"+url.PathEscape(sha), query, nil, &t); err != nil {
		return nil, err
	}
	w.cache[key] = &t
	if recursive && !t.Truncated {
		if w.paths == nil {
			w.paths = map[string]map[string]treeEntry{}
		}
		w.paths[sha] = make(map[string]treeEntry, len(t.Tree))
		for _, e := range t.Tree {
			w.paths[sha][e.Path] = e
		}
	}
	return &t, nil
}

// lookup returns the entry at path, or the root itself for "".
func (w *treeWalker) lookup(ctx context.Context, rootTree, path string) (treeEntry, error) {
	cur := treeEntry{Path: "", Type: "tree", SHA: rootTree, Mode: "040000"}
	if path == "" {
		return cur, nil
	}
	if entry, ok := w.paths[rootTree][path]; ok {
		return entry, nil
	}
	for _, seg := range strings.Split(path, "/") {
		if cur.Type != "tree" {
			return treeEntry{}, fmt.Errorf("%s does not exist: %s is not a directory: %w", path, cur.Path, errNoPath)
		}
		t, err := w.tree(ctx, cur.SHA, false)
		if err != nil {
			return treeEntry{}, fmt.Errorf("reading the tree of %s: %w", path, err)
		}
		i := slices.IndexFunc(t.Tree, func(e treeEntry) bool { return e.Path == seg })
		if i < 0 {
			return treeEntry{}, fmt.Errorf("%s does not exist: %w", path, errNoPath)
		}
		name := seg
		if cur.Path != "" {
			name = cur.Path + "/" + seg
		}
		cur = t.Tree[i]
		cur.Path = name
	}
	return cur, nil
}

var errNoPath = errors.New("no such path")

func (w *treeWalker) blob(ctx context.Context, sha string) ([]byte, error) {
	if data, ok := w.blobs[sha]; ok {
		return data, nil
	}
	var b blob
	if err := w.client.do(ctx, "GET", w.repo+"/git/blobs/"+url.PathEscape(sha), nil, nil, &b); err != nil {
		return nil, err
	}
	data := []byte(b.Content)
	if b.Encoding == "base64" {
		var err error
		if data, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(b.Content, "\n", "")); err != nil {
			return nil, err
		}
	}
	if w.blobs == nil {
		w.blobs = map[string][]byte{}
	}
	w.blobs[sha] = data
	return data, nil
}

// blobSHA is git's object id for a blob, so the plan names the exact blob
// the commit will hold.
func blobSHA(content string) string {
	h := sha1.New() //nolint:gosec // G401: git's object id
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write([]byte(content))
	return hex.EncodeToString(h.Sum(nil))
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// branchName is the same for a plan and its execution, which carry the
// same origin and parameters, and differs for any other request, so
// executing twice finds the branch already there instead of opening a
// second pull request. With a fingerprint it depends on that only, so
// every request for one finding, whatever its title or origin, names one
// branch.
func branchName(req pluginsdk.ToolRequest) string {
	if fp := req.StringParam("fingerprint"); fp != "" {
		return "finding-" + fp
	}
	params, _ := json.Marshal(req.Params)
	sum := sha256.Sum256([]byte(req.Origin + "\x00" + string(params)))
	return nameSlug(req) + "-" + hex.EncodeToString(sum[:])[:8]
}

func nameSlug(req pluginsdk.ToolRequest) string {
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
	return name
}

// basePrecondition binds a plan to its base branch and that branch's commit. The SDK bounds a precondition, and a branch name can be as long as that alone.
func basePrecondition(base, sha string) string {
	if len(base) > 100 {
		sum := sha256.Sum256([]byte(base))
		base = hex.EncodeToString(sum[:])
	}
	return base + "@" + sha
}

// taskRunOrigin is the origin of a request made by a Marmot task run.
var taskRunOrigin = regexp.MustCompile(`^task_run:([0-9a-f-]{36})$`)

// footer is appended to everything the plugin writes for people to read.
// It links the Marmot instance, root being a value publicRoot returned, and
// the task run the request came from when the origin is exactly one. It
// never shows the identity, the raw origin, or anything else a person or
// the agent chose, so none of it can reach the markdown.
func footer(verb, root, origin string) string {
	text := verb + " by Marmot"
	if root != "" {
		text = verb + " by [Marmot](" + root + ")"
		if m := taskRunOrigin.FindStringSubmatch(origin); m != nil {
			text += " · [View the task run](" + root + "/tasks/runs/" + m[1] + ")"
		}
	}
	return footerRule + "<sub>" + text + "</sub>\n" + commentMarker
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// pullRequestPrecondition changes with any push to the pull request and
// any change to it at all, such as a comment, a label or a state change.
func pullRequestPrecondition(pr *pullRequest) string {
	return pr.Head.SHA + "@" + pr.UpdatedAt.UTC().Format(time.RFC3339)
}

func (e *engine) getPullRequest(ctx context.Context, r *repository, number int64) (*pullRequest, error) {
	var pr pullRequest
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.FormatInt(number, 10), nil, nil, &pr); err != nil {
		return nil, fmt.Errorf("reading pull request %s#%d: %w", r.FullName, number, err)
	}
	return &pr, nil
}

// isOurs reports whether the plugin opened a pull request: its head is a
// branch under the prefix in this same repository. A fork can name a
// branch anything, so the head repository must be this one.
func (e *engine) isOurs(r *repository, pr *pullRequest) bool {
	return opensFromOurBranch(e.config, r, pr)
}

// opensFromOurBranch reports whether pr's head is a branch under the
// prefix in r itself, never a fork's.
func opensFromOurBranch(config *Config, r *repository, pr *pullRequest) bool {
	return pr.Head.Repo != nil && strings.EqualFold(pr.Head.Repo.FullName, config.Owner+"/"+r.Name) &&
		strings.HasPrefix(pr.Head.Ref, config.Tools.branchPrefix())
}

func (e *engine) setPullRequestState(ctx context.Context, r *repository, req pluginsdk.ToolRequest, want string) (*prepared, error) {
	number, _ := req.IntParam("number")
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	if !e.isOurs(r, pr) {
		return nil, fmt.Errorf("%s is %w: its head is not a %s branch in this repository", target, ErrNotOurs, e.config.Tools.branchPrefix())
	}
	if pr.MergedAt != nil {
		return nil, fmt.Errorf("%s is merged", target)
	}
	if pr.State == want {
		return nil, fmt.Errorf("%s is already %s", target, want)
	}
	if want == "open" {
		return e.reopen(ctx, r, pr, target, toolClosePullRequest)
	}
	return e.changeState(r, pr, target, want, toolReopenPullRequest), nil
}

// reopen plans reopening a closed pull request. Its branch may hold other commits by now, which the plan says.
func (e *engine) reopen(ctx context.Context, r *repository, pr *pullRequest, target, inverse string) (*prepared, error) {
	head, err := e.branchHead(ctx, r, pr.Head.Ref)
	if isNotFound(err) {
		return nil, fmt.Errorf("%s cannot be reopened: its branch %s has been deleted", target, pr.Head.Ref)
	}
	if err != nil {
		return nil, err
	}
	p := e.changeState(r, pr, target, "open", inverse)
	p.precondition += "@" + head
	if head != pr.Head.SHA {
		p.warnings = append(p.warnings, fmt.Sprintf("branch %s changed since %s was closed: it was at %s and is now at %s, and reopening proposes what it holds now", pr.Head.Ref, target, shortSHA(pr.Head.SHA), shortSHA(head)))
	}
	return p, nil
}

func (e *engine) changeState(r *repository, pr *pullRequest, target, want, inverse string) *prepared {
	number := int64(pr.Number)
	summary := fmt.Sprintf("Close %s, which is not merged, and keep its branch %s", target, pr.Head.Ref)
	if want == "open" {
		summary = fmt.Sprintf("Reopen %s, which was closed without merging, from %s", target, pr.Head.Ref)
	}
	return &prepared{
		target:       target,
		kind:         kindPullRequest,
		summary:      summary,
		before:       map[string]string{"state": pr.State},
		after:        map[string]string{"state": want},
		diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", pr.State, want),
		precondition: pullRequestPrecondition(pr),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var updated pullRequest
			if err := e.client.do(ctx, "PATCH", repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.FormatInt(number, 10), nil, map[string]string{"state": want}, &updated); err != nil {
				return nil, nil, fmt.Errorf("setting %s %s: %w", target, want, err)
			}
			// GitHub calls a merged pull request closed too.
			if updated.State != want || updated.MergedAt != nil {
				return nil, nil, fmt.Errorf("%s %w: GitHub left it %s, merged: %t", target, ErrStale, stripControl(updated.State), updated.MergedAt != nil)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "number": number}}
			return map[string]string{"state": updated.State}, undo, nil
		},
	}
}

func (e *engine) comment(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	number, _ := req.IntParam("number")
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	if pr.State != "open" {
		return nil, fmt.Errorf("%s is %s; only open pull requests take comments", target, pr.State)
	}
	text := req.StringParam("body")
	body := inert(text) + footer("Posted", e.config.marmotRoot(), req.Origin)
	return &prepared{
		target:  target,
		kind:    kindPullRequest,
		summary: fmt.Sprintf("Comment on %s", target),
		before:  map[string]any{"head_sha": pr.Head.SHA},
		after:   map[string]any{"head_sha": pr.Head.SHA, "comment": body},
		diff:    "+ comment: " + strconv.Quote(text) + "\n",
		// The comment is about the code as it stands; once someone pushes,
		// it may no longer be true.
		precondition: pr.Head.SHA,
		warnings:     []string{"people watching the pull request are notified when the comment is posted, and deleting it later does not recall that"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var c issueComment
			if err := e.client.do(ctx, "POST", repoPath(e.config.Owner, r.Name)+"/issues/"+strconv.FormatInt(number, 10)+"/comments", nil, map[string]string{"body": body}, &c); err != nil {
				return nil, nil, fmt.Errorf("commenting on %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: toolDeleteComment, Params: map[string]any{"repo": r.Name, "comment_id": c.ID}}
			return map[string]any{"head_sha": pr.Head.SHA, "comment_id": c.ID, "url": c.HTMLURL}, undo, nil
		},
	}, nil
}

// checkCommentAuthor requires a comment to be written by the identity
// holding the token, since the marker is plain text anyone can paste. With
// an installation token, which has no /user, Marmot sets app_slug, and the
// comment must be posted through that app by its bot: any other app's bot,
// such as github-actions[bot], is not the plugin. Without app_slug the
// token is a person's, and the comment must be theirs.
func (e *engine) checkCommentAuthor(ctx context.Context, c *issueComment) error {
	slug, err := e.appSlug(ctx)
	if err != nil {
		return err
	}
	if slug != "" {
		if c.PerformedViaGitHubApp == nil || c.PerformedViaGitHubApp.Slug != slug || c.User.Login != slug+"[bot]" {
			return fmt.Errorf("%w: it was written by %s, not by the %s app", ErrNotOurs, c.User.Login, slug)
		}
		return nil
	}
	var me account
	switch err := e.client.do(ctx, "GET", "/user", nil, nil, &me); {
	case statusOf(err) == http.StatusForbidden || statusOf(err) == http.StatusUnauthorized:
		return fmt.Errorf("%w: the token has no user of its own, and app_slug is not set to name its app", ErrNotOurs)
	case err != nil:
		return fmt.Errorf("checking who the token is: %w", err)
	case me.Login == "" || !strings.EqualFold(me.Login, c.User.Login):
		return fmt.Errorf("%w: it was written by %s", ErrNotOurs, c.User.Login)
	}
	return nil
}

// appSlug names the GitHub App whose bot writes as the plugin: app_slug
// when Marmot set it, or the App the plugin signs in as itself.
func (e *engine) appSlug(ctx context.Context) (string, error) {
	if e.config.AppSlug != "" {
		return e.config.AppSlug, nil
	}
	return e.client.appSlug(ctx)
}

var issueNumber = regexp.MustCompile(`/issues/([0-9]+)$`)

func (e *engine) deleteComment(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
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
		return nil, fmt.Errorf("%s is not on an issue or pull request of this repository", target)
	}
	number, _ := strconv.ParseInt(m[1], 10, 64)
	if _, err := e.getPullRequest(ctx, r, number); err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("%s is on an issue, not a pull request: %w", target, ErrNotOurs)
		}
		return nil, err
	}
	if !strings.HasSuffix(strings.TrimSpace(c.Body), commentMarker) {
		return nil, fmt.Errorf("%s is %w: it has no Marmot marker", target, ErrNotOurs)
	}
	if err := e.checkCommentAuthor(ctx, &c); err != nil {
		return nil, fmt.Errorf("%s is %w", target, err)
	}

	// What was posted, less the footer, is what posting it again needs.
	text := c.Body
	if i := strings.LastIndex(text, footerRule); i >= 0 {
		text = text[:i]
	}
	return &prepared{
		target:       target,
		kind:         kindComment,
		summary:      fmt.Sprintf("Delete %s on pull request #%d", target, number),
		before:       map[string]any{"comment": c.Body},
		after:        map[string]any{},
		diff:         "- comment: " + strconv.Quote(text) + "\n",
		precondition: c.UpdatedAt.UTC().Format(time.RFC3339Nano),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			if err := e.client.do(ctx, "DELETE", repo+"/issues/comments/"+strconv.FormatInt(id, 10), nil, nil, nil); err != nil {
				return nil, nil, fmt.Errorf("deleting %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: toolComment, Params: map[string]any{"repo": r.Name, "number": number, "body": asWritten(text)}}
			return map[string]any{}, undo, nil
		},
	}, nil
}
