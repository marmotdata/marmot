package github

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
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
	// maxReviewComments is the manifest's number of line comment slots on
	// a review.
	maxReviewComments = 10
	// maxRevertFiles bounds the files a revert restores. GitHub lists at
	// most 300 files in a comparison, so a larger change could not be
	// reverted whole anyway.
	maxRevertFiles = 100
	// compareFilesCap is how many files GitHub lists in a comparison
	// before it stops.
	compareFilesCap = 300
	// maxRevertCommits bounds the commits of a rebased pull request a revert looks back over.
	maxRevertCommits = 100
	submoduleMode    = "160000"
	cleanUpTimeout   = 30 * time.Second
)

var (
	// plainPath is a path that shows as it is: printable ASCII with single spaces inside.
	plainPath = regexp.MustCompile(`^[!-~]+( [!-~]+)*$`)
	fullSHA   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

var reviewEvents = []string{"COMMENT", "APPROVE", "REQUEST_CHANGES"}

func reviewCommentParams() []pluginsdk.ToolParam {
	var params []pluginsdk.ToolParam
	for i := 1; i <= maxReviewComments; i++ {
		params = append(params,
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("comment_path_%d", i), Description: fmt.Sprintf("Path of the file line comment %d is on, which the pull request changes", i),
				Type: pluginsdk.ParamString, MaxLength: 512, Pattern: pathChars,
			},
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("comment_line_%d", i), Description: fmt.Sprintf("Line, in the new version of the file, that line comment %d is on. It must be in the pull request's diff", i),
				Type: pluginsdk.ParamInt, Min: 1, Max: math.MaxInt32,
			},
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("comment_body_%d", i), Description: fmt.Sprintf("Markdown of line comment %d", i),
				Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true,
			},
		)
	}
	return params
}

func pullRequestWriteSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolPush,
			Version: 2,
			Title:   "Push to a pull request",
			Description: "Commits text edits to existing files, as one commit, to an open pull request from one of the plugin's own branches. Never the default branch, a branch someone else made or a fork. " +
				"Refused if the pull request has new commits since the plan. Changes to files that define CI, such as anything under .github, are refused unless tools.allow_ci_changes is on. Undone by a commit restoring the files as they were.",
			Targets: []pluginsdk.TargetKind{kindPullRequest},
			Params: append([]pluginsdk.ToolParam{
				repoParam, numberParam,
				{Name: "message", Description: "Commit message, one line", Type: pluginsdk.ParamString, Required: true, MaxLength: 256},
			}, editParams()...),
			Reversibility: pluginsdk.ReversibilityReversible,
			// Only the plugin's own branch moves, and nothing reaches the
			// base branch without someone merging it.
			Risk:    pluginsdk.RiskBounded,
			Inverse: toolRevertCommit,
		},
		{
			// Here as push_to_pull_request's inverse, and its own: reverting
			// a revert puts the change back.
			Name:    toolRevertCommit,
			Version: 1,
			Title:   "Revert a commit on a pull request",
			Description: "Adds a commit to an open pull request from one of the plugin's own branches that restores the files a commit on that branch changed to what they were before it. " +
				"Refused if a later commit changed the same files. Never rewrites history. Undone by reverting the new commit.",
			Targets: []pluginsdk.TargetKind{kindPullRequest},
			Params: []pluginsdk.ToolParam{
				repoParam, numberParam,
				shaParam("commit", "Full id of the commit to revert, which must be on the pull request's branch and not on its base"),
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRevertCommit,
		},
		{
			Name:    toolReview,
			Version: 2,
			Title:   "Review a pull request",
			Description: "Submits a review of an open pull request, on the commit the plan saw: COMMENT, REQUEST_CHANGES or, only with tools.allow_approve on, APPROVE, with a body and optional line comments. " +
				"A review from the plugin's token is an agent's, not a person's: never rely on its approval as a human review. Undone by dismissing the review, or a follow-up comment where GitHub cannot dismiss it.",
			Targets: []pluginsdk.TargetKind{kindPullRequest, kindReview},
			Params: append([]pluginsdk.ToolParam{
				repoParam, numberParam,
				{Name: "event", Description: "What the review says", Type: pluginsdk.ParamEnum, Required: true, Enum: reviewEvents},
				{Name: "body", Description: "Markdown. Short and specific. @-mentions, words that close an issue and slash commands in it do nothing, and Marmot adds its own footer", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
			}, reviewCommentParams()...),
			Reversibility: pluginsdk.ReversibilityReversible,
			// Costly rather than bounded: an approval can count towards a
			// protected branch's required reviews, which lets someone merge
			// on the strength of a review no person gave.
			Risk:    pluginsdk.RiskCostly,
			Inverse: toolWithdrawReview,
		},
		{
			// Here as review_pull_request's inverse. It touches only a
			// review the plugin submitted.
			Name:    toolWithdrawReview,
			Version: 1,
			Title:   "Withdraw a review",
			Description: "Dismisses an approval or a request for changes the plugin submitted. A comment review cannot be dismissed, and neither can a review GitHub refuses to dismiss, so for those it posts a follow-up comment withdrawing it. " +
				"Undone by submitting the same review again.",
			Targets: []pluginsdk.TargetKind{kindReview},
			Params: []pluginsdk.ToolParam{
				repoParam, numberParam,
				{Name: "review_id", Description: "Review id", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<53 - 1},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolReview,
		},
		{
			Name:    toolMerge,
			Version: 1,
			Title:   "Merge a pull request",
			Description: "Merges, squashes or rebases an open pull request into its base, only with tools.allow_merge on. Refused unless every check on the head commit succeeded, the pull request is not a draft, GitHub reports it cleanly mergeable and its head is the commit the plan saw. " +
				"Only the plugin's own pull requests unless tools.merge_any_branch is on, and never a fork's. Undone by opening a pull request that reverts it; nothing is force-pushed.",
			Targets: []pluginsdk.TargetKind{kindPullRequest},
			Params: []pluginsdk.ToolParam{
				repoParam, numberParam,
				{Name: "method", Description: "How to merge, which the repository must allow", Type: pluginsdk.ParamEnum, Required: true, Enum: []string{"merge", "squash", "rebase"}},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			// The highest tier: the change reaches the base branch, which
			// may deploy, and its undo is a revert someone must merge.
			Risk:    pluginsdk.RiskDestructive,
			Inverse: toolOpenRevert,
		},
		{
			// Here as merge_pull_request's inverse. It proposes the revert;
			// a person merges it.
			Name:    toolOpenRevert,
			Version: 1,
			Title:   "Open a pull request reverting a merge",
			Description: "Opens a pull request, from a new branch that starts with tools.branch_prefix, that restores the files a merged pull request changed to what they were before it was merged. " +
				"Refused if the base branch changed those files since. Nothing is merged. Undone by closing the pull request.",
			Targets: []pluginsdk.TargetKind{kindPullRequest},
			Params: []pluginsdk.ToolParam{
				repoParam, numberParam,
				shaParam("parent_sha", "Full id of the base branch's commit just before the merge"),
				shaParam("merged_sha", "Full id of the base branch's commit the merge made, the last one for a rebase"),
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolClosePullRequest,
		},
		{
			// Its own inverse, since a manifest names one inverse for each tool: undoing a close reopens, undoing a revert closes it.
			Name:    toolUndoPullRequest,
			Version: 1,
			Title:   "Undo a pull request",
			Description: "Takes back a pull request from one of the plugin's own branches. An open one is closed and its branch kept. A merged one stays merged: a new pull request is opened that restores the files it changed, for a person to merge, and it is refused if those files changed since. One that was closed without merging is reopened. " +
				"The plan says which. Undone by running it again on the pull request it returns.",
			Targets:       []pluginsdk.TargetKind{kindPullRequest},
			Params:        []pluginsdk.ToolParam{repoParam, numberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUndoPullRequest,
		},
	}
}

// ownOpenPullRequest reads a pull request a change may push to: open, from
// one of the plugin's own branches in this repository, and never the
// default branch.
func (e *engine) ownOpenPullRequest(ctx context.Context, r *repository, number int64) (*pullRequest, string, error) {
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, "", err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	switch {
	case !e.isOurs(r, pr):
		return nil, "", fmt.Errorf("%s is %w: its head is not a %s branch in this repository", target, ErrNotOurs, e.config.Tools.branchPrefix())
	case pr.Head.Ref == r.DefaultBranch:
		return nil, "", fmt.Errorf("%s is %w: its head is the default branch", target, ErrNotOurs)
	case pr.MergedAt != nil:
		return nil, "", fmt.Errorf("%s is merged", target)
	case pr.State != "open":
		return nil, "", fmt.Errorf("%s is %s; reopen it first", target, pr.State)
	}
	return pr, target, nil
}

// branchHead reads the commit a branch points at.
func (e *engine) branchHead(ctx context.Context, r *repository, branch string) (string, error) {
	var ref gitRef
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/git/ref/heads/"+escapePath(branch), nil, nil, &ref); err != nil {
		return "", fmt.Errorf("reading branch %s: %w", branch, err)
	}
	return ref.Object.SHA, nil
}

// pullRequestHead is the commit the pull request's branch points at,
// refusing when GitHub's pull request has not caught up with the branch, so
// a plan never shows one commit and builds on another.
func (e *engine) pullRequestHead(ctx context.Context, r *repository, pr *pullRequest, target string) (string, error) {
	head, err := e.branchHead(ctx, r, pr.Head.Ref)
	if err != nil {
		return "", err
	}
	if head != pr.Head.SHA {
		return "", fmt.Errorf("%s: its branch is at %s but the pull request at %s, so it is still updating; %w", target, shortSHA(head), shortSHA(pr.Head.SHA), ErrStale)
	}
	return head, nil
}

func (e *engine) getCommit(ctx context.Context, r *repository, sha string) (*gitCommit, error) {
	var c gitCommit
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/git/commits/"+url.PathEscape(sha), nil, nil, &c); err != nil {
		return nil, fmt.Errorf("reading commit %s: %w", shortSHA(sha), err)
	}
	return &c, nil
}

func (e *engine) compare(ctx context.Context, r *repository, base, head string) (*comparison, error) {
	var c comparison
	if err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/compare/"+escapePath(base)+"..."+escapePath(head), nil, nil, &c); err != nil {
		return nil, fmt.Errorf("comparing %s with %s: %w", shortSHA(base), shortSHA(head), err)
	}
	return &c, nil
}

// isAncestor reports whether commit a is b or one of b's ancestors.
func (e *engine) isAncestor(ctx context.Context, r *repository, a, b string) (bool, error) {
	c, err := e.compare(ctx, r, a, b)
	if err != nil {
		return false, err
	}
	return c.Status == "ahead" || c.Status == "identical", nil
}

// createCommit writes entries over baseTree as one commit on parent, with
// the trailers that trace it back to the request.
func (e *engine) createCommit(ctx context.Context, r *repository, baseTree, parent string, entries []map[string]any, subject, detail string, req pluginsdk.ToolRequest) (string, error) {
	repo := repoPath(e.config.Owner, r.Name)
	var newTree tree
	if err := e.client.do(ctx, "POST", repo+"/git/trees", nil, map[string]any{"base_tree": baseTree, "tree": entries}, &newTree); err != nil {
		return "", fmt.Errorf("creating the tree: %w", err)
	}
	message := subject + "\n\n"
	if detail != "" {
		message += detail + "\n\n"
	}
	message += fmt.Sprintf("Marmot-Origin: %s\nMarmot-Actor: %s\n", req.Origin, req.Identity)
	var c gitCommit
	if err := e.client.do(ctx, "POST", repo+"/git/commits", nil, map[string]any{"message": message, "tree": newTree.SHA, "parents": []string{parent}}, &c); err != nil {
		return "", fmt.Errorf("creating the commit: %w", err)
	}
	return c.SHA, nil
}

// moveBranch fast-forwards one of the plugin's branches to commit. It is
// never forced, so if anyone pushed after the plan GitHub refuses it rather
// than drop their commits.
func (e *engine) moveBranch(ctx context.Context, r *repository, branch, commit string) error {
	err := e.client.do(ctx, "PATCH", repoPath(e.config.Owner, r.Name)+"/git/refs/heads/"+escapePath(branch), nil, map[string]any{"sha": commit, "force": false}, nil)
	if statusOf(err) == http.StatusUnprocessableEntity || statusOf(err) == http.StatusConflict {
		return fmt.Errorf("branch %s %w: %w", branch, ErrStale, err)
	}
	if err != nil {
		return fmt.Errorf("updating branch %s: %w", branch, err)
	}
	return nil
}

func (e *engine) pushToPullRequest(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	edits, paths, err := e.checkEdits(req)
	if err != nil {
		return nil, err
	}
	number, _ := req.IntParam("number")
	pr, target, err := e.ownOpenPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	head, err := e.pullRequestHead(ctx, r, pr, target)
	if err != nil {
		return nil, err
	}
	commit, err := e.getCommit(ctx, r, head)
	if err != nil {
		return nil, err
	}
	commit.SHA = head
	files, err := e.applyEdits(ctx, r, *commit, edits, paths)
	if err != nil {
		return nil, err
	}

	diff, err := diffOf(files)
	if err != nil {
		return nil, err
	}
	message := inert(req.StringParam("message"))
	beforeFiles, afterFiles := map[string]any{}, map[string]any{}
	entries := make([]map[string]any, 0, len(files))
	for _, fc := range files {
		beforeFiles[fc.path] = map[string]string{"blob": fc.oldSHA}
		afterFiles[fc.path] = map[string]string{"blob": fc.newSHA}
		entries = append(entries, map[string]any{"path": fc.path, "mode": fc.newMode, "type": "blob", "content": fc.newText})
	}
	branch := pr.Head.Ref
	return &prepared{
		target:  target,
		kind:    kindPullRequest,
		summary: fmt.Sprintf("Push one commit to %s on %s changing %d file(s): %s", target, branch, len(files), message),
		before:  map[string]any{"branch": branch, "head_sha": head, "files": beforeFiles},
		after:   map[string]any{"branch": branch, "files": afterFiles},
		diff:    diff,
		// The commit is built on this head and the branch only
		// fast-forwards, so a push in between fails rather than being lost.
		precondition: head,
		warnings:     []string{"workflows that run on pull_request will run again on the new commit"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			sha, err := e.createCommit(ctx, r, commit.Tree.SHA, head, entries, message, "", req)
			if err != nil {
				return nil, nil, err
			}
			if err := e.moveBranch(ctx, r, branch, sha); err != nil {
				return nil, nil, err
			}
			undo := &pluginsdk.ToolRequest{Tool: toolRevertCommit, Params: map[string]any{"repo": r.Name, "number": number, "commit": sha}}
			return map[string]any{"branch": branch, "commit": sha, "files": afterFiles}, undo, nil
		},
	}, nil
}

// lookupOptional is lookup with a missing path as nil rather than an error.
func lookupOptional(ctx context.Context, w *treeWalker, rootTree, path string) (*treeEntry, error) {
	entry, err := w.lookup(ctx, rootTree, path)
	if errors.Is(err, errNoPath) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if entry.Type == "tree" {
		return nil, fmt.Errorf("%s is a directory, not a file", path)
	}
	return &entry, nil
}

func sameEntry(a, b *treeEntry) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.SHA == b.SHA && a.Mode == b.Mode
}

// restoreChanges works out how to undo, on top of onto, what changed from
// commit from to commit to. Every path to changed must still be as to left
// it at onto: otherwise someone changed it since, and restoring the old
// version would silently drop their change.
func (e *engine) restoreChanges(ctx context.Context, r *repository, from, to, onto string) ([]*fileChange, string, string, error) {
	cmp, err := e.compare(ctx, r, from, to)
	if err != nil {
		return nil, "", "", err
	}
	if len(cmp.Files) >= compareFilesCap || len(cmp.Files) > maxRevertFiles {
		return nil, "", "", fmt.Errorf("the change touches %d or more files, above the %d a revert restores; revert it by hand", len(cmp.Files), maxRevertFiles)
	}
	var paths []string
	for _, f := range cmp.Files {
		for _, p := range []string{f.Filename, f.PreviousFilename} {
			if p != "" && !slices.Contains(paths, p) {
				paths = append(paths, p)
			}
		}
	}
	slices.Sort(paths)

	trees := map[string]string{}
	for _, sha := range []string{from, to, onto} {
		c, err := e.getCommit(ctx, r, sha)
		if err != nil {
			return nil, "", "", err
		}
		trees[sha] = c.Tree.SHA
	}
	w := &treeWalker{client: e.client, repo: repoPath(e.config.Owner, r.Name), cache: map[string]*tree{}}
	var changed []string
	var out []*fileChange
	for _, p := range paths {
		if err := checkPath(p); err != nil {
			return nil, "", "", err
		}
		if !plainPath.MatchString(p) {
			return nil, "", "", fmt.Errorf("the path %q has characters that may not show as they are; revert it by hand", p)
		}
		before, err := lookupOptional(ctx, w, trees[from], p)
		if err != nil {
			return nil, "", "", err
		}
		after, err := lookupOptional(ctx, w, trees[to], p)
		if err != nil {
			return nil, "", "", err
		}
		current, err := lookupOptional(ctx, w, trees[onto], p)
		if err != nil {
			return nil, "", "", err
		}
		if sameEntry(before, after) {
			continue
		}
		if !sameEntry(current, after) {
			return nil, "", "", fmt.Errorf("%s changed again after %s, so restoring it would drop that change; revert it by hand", p, shortSHA(to))
		}
		if err := e.checkCIPath(p); err != nil {
			return nil, "", "", err
		}
		fc, err := e.restoreFile(ctx, w, p, after, before)
		if err != nil {
			return nil, "", "", err
		}
		changed, out = append(changed, p), append(out, fc)
	}
	if len(out) == 0 {
		return nil, "", "", fmt.Errorf("%s changes no files, so there is nothing to revert", shortSHA(to))
	}
	// Both trees, as a revert can put an action back or change one that is there.
	for _, commit := range []string{onto, from} {
		if err := e.checkActionFiles(ctx, w, trees[commit], changed); err != nil {
			return nil, "", "", err
		}
	}
	diff, err := diffOf(out)
	if err != nil {
		return nil, "", "", err
	}
	return out, trees[onto], diff, nil
}

// restoreFile is the change of one path from one entry to another, with its text when it is a text file small enough to edit.
func (e *engine) restoreFile(ctx context.Context, w *treeWalker, path string, from, to *treeEntry) (*fileChange, error) {
	fc := &fileChange{path: path}
	text := func(entry *treeEntry) (string, error) {
		if entry == nil {
			return "", nil
		}
		if entry.Type != "blob" || entry.Mode == symlinkMode || entry.Size > e.config.Tools.maxFileBytes() {
			fc.opaque = true
			return "", nil
		}
		data, err := w.blob(ctx, entry.SHA)
		if err != nil {
			return "", fmt.Errorf("reading %s: %w", path, err)
		}
		if isBinary(data) {
			fc.opaque = true
		}
		return string(data), nil
	}
	var err error
	if from != nil {
		fc.oldSHA, fc.oldMode = from.SHA, from.Mode
	}
	if to != nil {
		fc.newSHA, fc.newMode = to.SHA, to.Mode
	}
	if fc.oldText, err = text(from); err != nil {
		return nil, err
	}
	fc.newText, err = text(to)
	return fc, err
}

// unseen warns of the files a plan's diff names without showing.
func unseen(files []*fileChange) []string {
	n := 0
	for _, fc := range files {
		if fc.opaque {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return []string{fmt.Sprintf("the diff does not show the content of %d file(s), which it only names", n)}
}

func restoreEntries(files []*fileChange) []map[string]any {
	kind := func(mode string) string {
		if mode == submoduleMode {
			return submoduleType
		}
		return "blob"
	}
	entries := make([]map[string]any, 0, len(files))
	for _, fc := range files {
		if fc.newSHA == "" {
			// A null sha removes the path from the tree.
			entries = append(entries, map[string]any{"path": fc.path, "mode": fc.oldMode, "type": kind(fc.oldMode), "sha": nil})
			continue
		}
		entries = append(entries, map[string]any{"path": fc.path, "mode": fc.newMode, "type": kind(fc.newMode), "sha": fc.newSHA})
	}
	return entries
}

func restoreState(files []*fileChange) (map[string]any, map[string]any) {
	state := func(sha string) any {
		if sha == "" {
			return nil
		}
		return map[string]string{"blob": sha}
	}
	before, after := map[string]any{}, map[string]any{}
	for _, fc := range files {
		before[fc.path], after[fc.path] = state(fc.oldSHA), state(fc.newSHA)
	}
	return before, after
}

func (e *engine) revertCommit(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	number, _ := req.IntParam("number")
	sha := req.StringParam("commit")
	pr, target, err := e.ownOpenPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	head, err := e.pullRequestHead(ctx, r, pr, target)
	if err != nil {
		return nil, err
	}
	c, err := e.getCommit(ctx, r, sha)
	if err != nil {
		return nil, err
	}
	if len(c.Parents) != 1 {
		return nil, fmt.Errorf("%s has %d parents; only a commit with one can be reverted", shortSHA(sha), len(c.Parents))
	}
	onBranch, err := e.isAncestor(ctx, r, sha, head)
	if err != nil {
		return nil, err
	}
	if !onBranch {
		return nil, fmt.Errorf("%s is not on %s's branch %s", shortSHA(sha), target, pr.Head.Ref)
	}
	// A commit the base already has is not the branch's to take back.
	onBase, err := e.isAncestor(ctx, r, sha, pr.Base.Ref)
	if err != nil {
		return nil, err
	}
	if onBase {
		return nil, fmt.Errorf("%s is already on the base branch %s; revert it there", shortSHA(sha), pr.Base.Ref)
	}
	restores, headTree, diff, err := e.restoreChanges(ctx, r, c.Parents[0].SHA, sha, head)
	if err != nil {
		return nil, err
	}
	beforeFiles, afterFiles := restoreState(restores)
	branch := pr.Head.Ref
	subject := "Revert " + shortSHA(sha)
	return &prepared{
		target:       target,
		kind:         kindPullRequest,
		summary:      fmt.Sprintf("Push a commit to %s on %s restoring %d file(s) to before %s", target, branch, len(restores), shortSHA(sha)),
		before:       map[string]any{"branch": branch, "head_sha": head, "files": beforeFiles},
		after:        map[string]any{"branch": branch, "files": afterFiles},
		diff:         diff,
		precondition: head,
		warnings:     []string{"workflows that run on pull_request will run again on the new commit"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			newSHA, err := e.createCommit(ctx, r, headTree, head, restoreEntries(restores), subject, "This reverts commit "+sha+".", req)
			if err != nil {
				return nil, nil, err
			}
			if err := e.moveBranch(ctx, r, branch, newSHA); err != nil {
				return nil, nil, err
			}
			undo := &pluginsdk.ToolRequest{Tool: toolRevertCommit, Params: map[string]any{"repo": r.Name, "number": number, "commit": newSHA}}
			return map[string]any{"branch": branch, "commit": newSHA, "files": afterFiles}, undo, nil
		},
	}, nil
}

// lineComment is one line comment of a review.
type lineComment struct {
	path string
	line int64
	body string
}

func lineCommentsOf(req pluginsdk.ToolRequest) ([]lineComment, error) {
	var out []lineComment
	for i := 1; i <= maxReviewComments; i++ {
		p, okPath := req.Params[fmt.Sprintf("comment_path_%d", i)]
		_, okLine := req.Params[fmt.Sprintf("comment_line_%d", i)]
		b, okBody := req.Params[fmt.Sprintf("comment_body_%d", i)]
		if !okPath && !okLine && !okBody {
			continue
		}
		if !okPath || !okLine || !okBody {
			return nil, fmt.Errorf("line comment %d needs comment_path_%d, comment_line_%d and comment_body_%d together", i, i, i, i)
		}
		line, _ := req.IntParam(fmt.Sprintf("comment_line_%d", i))
		c := lineComment{path: p.(string), line: line, body: b.(string)}
		if err := checkPath(c.path); err != nil {
			return nil, err
		}
		if strings.TrimSpace(c.body) == "" {
			return nil, fmt.Errorf("comment_body_%d is empty", i)
		}
		out = append(out, c)
	}
	return out, nil
}

// pullRequestFiles lists the files a pull request changes, up to limit.
func (e *engine) pullRequestFiles(ctx context.Context, r *repository, number int64, limit int) ([]prFile, error) {
	files, err := getPaged[prFile](ctx, e.client, repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.FormatInt(number, 10)+"/files", nil, limit)
	if err != nil {
		return nil, fmt.Errorf("listing the files of pull request #%d: %w", number, err)
	}
	return files, nil
}

var hunkHeader = regexp.MustCompile(`^@@ -[0-9]+(?:,[0-9]+)? \+([0-9]+)(?:,[0-9]+)? @@`)

// diffLines lists the lines of the new version of a file that a patch
// shows, added or context, which are the lines GitHub lets a review
// comment on.
func diffLines(patch string) map[int64]bool {
	lines := map[int64]bool{}
	var n int64
	in := false
	for _, l := range strings.Split(patch, "\n") {
		if m := hunkHeader.FindStringSubmatch(l); m != nil {
			n, _ = strconv.ParseInt(m[1], 10, 64)
			in = true
			continue
		}
		if !in || l == "" {
			continue
		}
		switch l[0] {
		case '+', ' ':
			lines[n] = true
			n++
		case '-', '\\':
		}
	}
	return lines
}

func (e *engine) review(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	number, _ := req.IntParam("number")
	event := req.StringParam("event")
	if event == "APPROVE" && !e.config.Tools.AllowApprove {
		return nil, fmt.Errorf("approving is %w: an approval from this token is an agent's, not a person's; set tools.allow_approve to allow it", ErrOutOfScope)
	}
	comments, err := lineCommentsOf(req)
	if err != nil {
		return nil, err
	}
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	if pr.State != "open" {
		return nil, fmt.Errorf("%s is %s; only open pull requests take reviews", target, pr.State)
	}
	if len(comments) > 0 {
		files, err := e.pullRequestFiles(ctx, r, number, compareFilesCap)
		if err != nil {
			return nil, err
		}
		for i, c := range comments {
			j := slices.IndexFunc(files, func(f prFile) bool { return f.Filename == c.path })
			switch {
			case j < 0:
				return nil, fmt.Errorf("line comment %d: %s is not changed by %s", i+1, c.path, target)
			case files[j].Patch == "":
				return nil, fmt.Errorf("line comment %d: %s has no diff GitHub shows, so its lines take no comments", i+1, c.path)
			case !diffLines(files[j].Patch)[c.line]:
				return nil, fmt.Errorf("line comment %d: line %d of %s is not in the diff", i+1, c.line, c.path)
			}
		}
	}

	text := req.StringParam("body")
	body := inert(text) + footer("Reviewed", e.config.marmotRoot(), req.Origin)
	var diff strings.Builder
	fmt.Fprintf(&diff, "+ review: %s on %s\n+ body: %s\n", event, shortSHA(pr.Head.SHA), strconv.Quote(text))
	posted := make([]map[string]any, 0, len(comments))
	for i, c := range comments {
		text, err := inertComment(c.body)
		if err != nil {
			return nil, fmt.Errorf("line comment %d: %w", i+1, err)
		}
		fmt.Fprintf(&diff, "+ %s:%d: %s\n", c.path, c.line, strconv.Quote(c.body))
		posted = append(posted, map[string]any{"path": c.path, "line": c.line, "side": "RIGHT", "body": text + "\n\n" + commentMarker})
	}
	warnings := []string{"people watching the pull request are notified when the review is submitted, and withdrawing it later does not recall that"}
	if event == "APPROVE" {
		warnings = append(warnings, "this approval comes from the plugin's token, so it is an agent's review, not a person's; it may count towards required reviews on a protected branch, but must not be relied on as a human approval")
	}
	head := pr.Head.SHA
	return &prepared{
		target:  target,
		kind:    kindPullRequest,
		summary: fmt.Sprintf("Review %s: %s with %d line comment(s)", target, event, len(comments)),
		before:  map[string]any{"head_sha": head},
		after:   map[string]any{"head_sha": head, "review": map[string]any{"event": event, "body": body, "comments": len(comments)}},
		diff:    diff.String(),
		// The review is about this commit, and is submitted on it.
		precondition: head,
		warnings:     warnings,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var rv review
			payload := map[string]any{"commit_id": head, "body": body, "event": event, "comments": posted}
			if err := e.client.do(ctx, "POST", repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.FormatInt(number, 10)+"/reviews", nil, payload, &rv); err != nil {
				return nil, nil, fmt.Errorf("reviewing %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: toolWithdrawReview, Params: map[string]any{"repo": r.Name, "number": number, "review_id": rv.ID}}
			return map[string]any{"head_sha": head, "review_id": rv.ID, "state": rv.State, "url": rv.HTMLURL}, undo, nil
		},
	}, nil
}

// ownLogin is who the token writes as: the app's bot when Marmot set
// app_slug with an installation token, otherwise the token's user.
func (e *engine) ownLogin(ctx context.Context) (string, error) {
	slug, err := e.appSlug(ctx)
	if err != nil {
		return "", err
	}
	if slug != "" {
		return slug + "[bot]", nil
	}
	var me account
	switch err := e.client.do(ctx, "GET", "/user", nil, nil, &me); {
	case statusOf(err) == http.StatusForbidden || statusOf(err) == http.StatusUnauthorized:
		return "", fmt.Errorf("%w: the token has no user of its own, and app_slug is not set to name its app", ErrNotOurs)
	case err != nil:
		return "", fmt.Errorf("checking who the token is: %w", err)
	case me.Login == "":
		return "", fmt.Errorf("%w: the token has no login", ErrNotOurs)
	}
	return me.Login, nil
}

// withoutFooter is what the plugin was asked to write, less its footer.
func withoutFooter(body string) string {
	if i := strings.LastIndex(body, footerRule); i >= 0 {
		return body[:i]
	}
	return body
}

var reviewStateEvent = map[string]string{"APPROVED": "APPROVE", "CHANGES_REQUESTED": "REQUEST_CHANGES", "COMMENTED": "COMMENT"}

func (e *engine) withdrawReview(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	number, _ := req.IntParam("number")
	id, _ := req.IntParam("review_id")
	reviewPath := repoPath(e.config.Owner, r.Name) + "/pulls/" + strconv.FormatInt(number, 10) + "/reviews/" + strconv.FormatInt(id, 10)
	target := fmt.Sprintf("%s/%s#%d review %d", e.config.Owner, r.Name, number, id)
	var rv review
	if err := e.client.do(ctx, "GET", reviewPath, nil, nil, &rv); err != nil {
		return nil, fmt.Errorf("reading %s: %w", target, err)
	}
	if !strings.HasSuffix(strings.TrimSpace(rv.Body), commentMarker) {
		return nil, fmt.Errorf("%s is %w: it has no Marmot marker", target, ErrNotOurs)
	}
	login, err := e.ownLogin(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s is %w", target, err)
	}
	if !strings.EqualFold(login, rv.User.Login) {
		return nil, fmt.Errorf("%s is %w: it was submitted by %s", target, ErrNotOurs, rv.User.Login)
	}
	event, ok := reviewStateEvent[rv.State]
	if !ok {
		return nil, fmt.Errorf("%s is %s, so there is nothing to withdraw", target, strings.ToLower(rv.State))
	}
	comments, err := getPaged[reviewComment](ctx, e.client, reviewPath+"/comments", nil, maxReviewComments+1)
	if err != nil {
		return nil, fmt.Errorf("reading the comments of %s: %w", target, err)
	}
	text := asWritten(withoutFooter(rv.Body))
	undoParams := map[string]any{"repo": r.Name, "number": number, "event": event, "body": text}
	if len(comments) > maxReviewComments {
		return nil, fmt.Errorf("%s has more than %d line comments, more than a review from this plugin can have", target, maxReviewComments)
	}
	for i, c := range comments {
		if c.Line == nil {
			continue
		}
		n := i + 1
		undoParams[fmt.Sprintf("comment_path_%d", n)] = c.Path
		undoParams[fmt.Sprintf("comment_line_%d", n)] = int64(*c.Line)
		undoParams[fmt.Sprintf("comment_body_%d", n)] = asWritten(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(c.Body), commentMarker)))
	}

	dismissable := rv.State != "COMMENTED"
	note := "Marmot withdraws its review"
	if rv.HTMLURL != "" {
		note = "Marmot withdraws [its review](" + rv.HTMLURL + ")"
	}
	note += "; disregard it." + footer("Posted", e.config.marmotRoot(), req.Origin)
	summary := fmt.Sprintf("Dismiss %s (%s)", target, strings.ToLower(rv.State))
	diff := fmt.Sprintf("- review: %s\n+ review: DISMISSED\n", rv.State)
	warnings := []string{"if GitHub refuses the dismissal, for example on a protected branch, a follow-up comment withdraws the review instead"}
	if !dismissable {
		summary = fmt.Sprintf("Withdraw %s with a follow-up comment, since GitHub cannot dismiss a comment review", target)
		diff = "+ comment: " + strconv.Quote(withoutFooter(note)) + "\n"
		warnings = nil
	}
	withdrawWithComment := func(ctx context.Context) (any, error) {
		var c issueComment
		if err := e.client.do(ctx, "POST", repoPath(e.config.Owner, r.Name)+"/issues/"+strconv.FormatInt(number, 10)+"/comments", nil, map[string]string{"body": note}, &c); err != nil {
			return nil, fmt.Errorf("withdrawing %s with a comment: %w", target, err)
		}
		return map[string]any{"state": rv.State, "withdrawn_by_comment": c.ID, "url": c.HTMLURL}, nil
	}
	return &prepared{
		target:       target,
		kind:         kindReview,
		summary:      summary,
		before:       map[string]any{"state": rv.State},
		after:        map[string]any{"state": "DISMISSED"},
		diff:         diff,
		precondition: rv.State,
		warnings:     warnings,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			undo := &pluginsdk.ToolRequest{Tool: toolReview, Params: undoParams}
			if !dismissable {
				after, err := withdrawWithComment(ctx)
				return after, undo, err
			}
			var dismissed review
			err := e.client.do(ctx, "PUT", reviewPath+"/dismissals", nil, map[string]string{"message": "Withdrawn by Marmot", "event": "DISMISS"}, &dismissed)
			switch statusOf(err) {
			case 0:
				return map[string]any{"state": dismissed.State}, undo, nil
			case http.StatusForbidden, http.StatusUnprocessableEntity:
				log.Info().Str("review", target).Msg("GitHub refused to dismiss the review; withdrawing it with a comment")
				after, err := withdrawWithComment(ctx)
				return after, undo, err
			}
			return nil, nil, fmt.Errorf("dismissing %s: %w", target, err)
		},
	}, nil
}

// mergeStateMeaning explains GitHub's merge states that block a merge.
var mergeStateMeaning = map[string]string{
	"dirty":     "it has conflicts with its base",
	"blocked":   "branch protection or a ruleset blocks it, such as a required review or check",
	"behind":    "its branch is behind its base, which the base requires to be up to date",
	"unstable":  "a check that is not required has failed or is still running",
	"draft":     "it is a draft",
	"has_hooks": "GitHub reports pre-receive hooks it cannot check in advance",
}

func (e *engine) merge(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	if !e.config.Tools.AllowMerge {
		return nil, fmt.Errorf("merging is %w: set tools.allow_merge to allow it", ErrOutOfScope)
	}
	number, _ := req.IntParam("number")
	method := req.StringParam("method")
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	switch {
	case pr.MergedAt != nil:
		return nil, fmt.Errorf("%s is already merged", target)
	case pr.State != "open":
		return nil, fmt.Errorf("%s is %s", target, pr.State)
	case pr.Head.Repo == nil || !strings.EqualFold(pr.Head.Repo.FullName, e.config.Owner+"/"+r.Name):
		return nil, fmt.Errorf("%s is from a fork, which is %w and never merged", target, ErrNotOurs)
	case !e.config.Tools.MergeAnyBranch && !e.isOurs(r, pr):
		return nil, fmt.Errorf("%s is %w: its head is not a %s branch, and tools.merge_any_branch is off", target, ErrNotOurs, e.config.Tools.branchPrefix())
	case pr.Draft:
		return nil, fmt.Errorf("%s is %w: it is a draft", target, ErrNotReady)
	case pr.Mergeable == nil || pr.MergeableState == "" || pr.MergeableState == "unknown":
		return nil, fmt.Errorf("%s is %w: GitHub is still working out whether it can be merged; plan it again shortly", target, ErrNotReady)
	case pr.MergeableState != "clean" || !*pr.Mergeable:
		why := mergeStateMeaning[pr.MergeableState]
		if why == "" {
			why = "GitHub reports its merge state as " + pr.MergeableState
		}
		return nil, fmt.Errorf("%s is %w: %s", target, ErrNotReady, why)
	}
	head := pr.Head.SHA
	checks, err := e.checksOf(ctx, r, head)
	if err != nil {
		return nil, err
	}
	if checks.State != "success" && checks.State != "none" {
		var waiting []string
		for _, c := range checks.Checks {
			if c.Result != "success" {
				waiting = append(waiting, c.Name+" ("+c.Result+")")
			}
		}
		return nil, fmt.Errorf("%s is %w: not every check on %s succeeded: %s", target, ErrNotReady, shortSHA(head), strings.Join(waiting, ", "))
	}
	// Without branch protection, as on a private repository on GitHub
	// Free, GitHub reports a pull request clean whatever ran, so "clean"
	// proves nothing there and no checks at all is refused unless the
	// runner says otherwise.
	if checks.State == "none" && !e.config.Tools.AllowMergeWithoutChecks {
		return nil, fmt.Errorf("%s is %w: no check runs or commit statuses ran on %s, so nothing tested it; set tools.allow_merge_without_checks to merge anyway", target, ErrNotReady, shortSHA(head))
	}
	if checks.Truncated {
		return nil, fmt.Errorf("%s is %w: %s has more checks than the plugin reads, so it cannot tell they all succeeded", target, ErrNotReady, shortSHA(head))
	}
	warnings := []string{
		"the change reaches " + pr.Base.Ref + " and anything that deploys from it; undo opens a pull request reverting it, which someone must merge",
	}
	if checks.State == "none" {
		warnings = append(warnings, "no checks ran on "+shortSHA(head)+", so nothing tested it")
	}
	if pr.Base.Ref != r.DefaultBranch {
		warnings = append(warnings, fmt.Sprintf("it merges into %s, not the default branch %s", pr.Base.Ref, r.DefaultBranch))
	}
	return &prepared{
		target:  target,
		kind:    kindPullRequest,
		summary: fmt.Sprintf("Merge %s from %s into %s by %s, at %s", target, pr.Head.Ref, pr.Base.Ref, method, shortSHA(head)),
		before:  map[string]any{"state": "open", "head_sha": head, "base": pr.Base.Ref, "checks": checks.State},
		after:   map[string]any{"state": "merged", "method": method},
		diff:    fmt.Sprintf("- state: open\n+ state: merged (%s into %s)\n", method, pr.Base.Ref),
		// GitHub merges only if the head is still this commit, so a push
		// after the plan fails the merge rather than merging unchecked code.
		precondition: head,
		warnings:     warnings,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			payload := map[string]any{"merge_method": method, "sha": head}
			if method != "rebase" {
				payload["commit_message"] = fmt.Sprintf("Marmot-Origin: %s\nMarmot-Actor: %s\n", req.Origin, req.Identity)
			}
			var result struct {
				SHA    string `json:"sha"`
				Merged bool   `json:"merged"`
			}
			err := e.client.do(ctx, "PUT", repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.FormatInt(number, 10)+"/merge", nil, payload, &result)
			if statusOf(err) == http.StatusConflict {
				return nil, nil, fmt.Errorf("%s %w: its head moved: %w", target, ErrStale, err)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("merging %s: %w", target, err)
			}
			after := map[string]any{"state": "merged", "method": method, "merge_sha": result.SHA}
			parent, err := e.beforeMerge(ctx, r, pr, result.SHA, method)
			if err != nil {
				// The merge happened; without its parent the revert
				// cannot be offered, but failing would report no merge.
				log.Warn().Err(err).Str("pull_request", target).Msg("Merged, but could not find the commit before the merge to offer a revert")
				return after, nil, nil
			}
			undo := &pluginsdk.ToolRequest{Tool: toolOpenRevert, Params: map[string]any{"repo": r.Name, "number": number, "parent_sha": parent, "merged_sha": result.SHA}}
			return after, undo, nil
		},
	}, nil
}

func (e *engine) openRevert(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	number, _ := req.IntParam("number")
	parent, merged := req.StringParam("parent_sha"), req.StringParam("merged_sha")
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	if pr.MergedAt == nil {
		return nil, fmt.Errorf("%s/%s#%d is not merged, so there is nothing to revert", e.config.Owner, r.Name, number)
	}
	return e.revertMerged(ctx, r, pr, parent, merged, toolClosePullRequest, req)
}

// revertMerged plans a pull request that restores what a merged one changed, from the base branch's commit before the merge to the one it made. A person merges it.
func (e *engine) revertMerged(ctx context.Context, r *repository, pr *pullRequest, parent, merged, inverse string, req pluginsdk.ToolRequest) (*prepared, error) {
	number := int64(pr.Number)
	fullName := e.config.Owner + "/" + r.Name
	target := fmt.Sprintf("%s#%d", fullName, number)
	base := pr.Base.Ref
	if err := checkRef(base); err != nil {
		return nil, err
	}
	branch := fmt.Sprintf("%srevert-%d-%s", e.config.Tools.branchPrefix(), number, merged[:12])
	if existing, err := e.proposed(ctx, r, branch); err != nil || existing != nil {
		return existing, err
	}
	switch err := e.client.do(ctx, "GET", repoPath(e.config.Owner, r.Name)+"/git/ref/heads/"+escapePath(branch), nil, nil, &gitRef{}); {
	case err == nil:
		return nil, fmt.Errorf("branch %s already exists with no pull request from it, so it is not this plugin's to change", branch)
	case !isNotFound(err):
		return nil, fmt.Errorf("checking for branch %s: %w", branch, err)
	}
	baseHead, err := e.branchHead(ctx, r, base)
	if err != nil {
		return nil, err
	}
	if ok, err := e.isAncestor(ctx, r, parent, merged); err != nil || !ok || parent == merged {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s is not an earlier commit than %s", shortSHA(parent), shortSHA(merged))
	}
	if ok, err := e.isAncestor(ctx, r, merged, baseHead); err != nil || !ok {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s is not on %s", shortSHA(merged), base)
	}
	restores, baseTree, diff, err := e.restoreChanges(ctx, r, parent, merged, baseHead)
	if err != nil {
		return nil, err
	}
	if err := e.checkRevertIsWhole(ctx, r, number, restores); err != nil {
		return nil, err
	}
	beforeFiles, afterFiles := restoreState(restores)
	title := capText(inert(fmt.Sprintf("Revert #%d: %s", number, oneLine(visible(stripControl(pr.Title))))), maxTitle)
	body := fmt.Sprintf("Reverts #%d, merged as %s.", number, merged) + footer("Proposed", e.config.marmotRoot(), req.Origin)
	return &prepared{
		target:       fmt.Sprintf("%s:%s", fullName, branch),
		kind:         kindPullRequest,
		summary:      fmt.Sprintf("%s is already merged, so open a pull request from %s into %s that reverts it, restoring %d file(s); nothing changes until a person merges it", target, branch, base, len(restores)),
		before:       map[string]any{"base": base, "base_sha": baseHead, "files": beforeFiles},
		after:        map[string]any{"branch": branch, "files": afterFiles, "pull_request": map[string]any{"title": title, "base": base, "head": branch}},
		diff:         diff,
		precondition: basePrecondition(base, baseHead),
		warnings:     append([]string{"workflows that run on pull_request will run against the new branch"}, unseen(restores)...),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			sha, err := e.createCommit(ctx, r, baseTree, baseHead, restoreEntries(restores), title, "This reverts #"+strconv.FormatInt(number, 10)+", merged as "+merged+".", req)
			if err != nil {
				return nil, nil, err
			}
			opened, err := e.openFrom(ctx, r, branch, sha, map[string]any{"title": title, "head": branch, "base": base, "body": body})
			if err != nil {
				return nil, nil, err
			}
			after := map[string]any{"branch": branch, "commit": sha, "files": afterFiles,
				"pull_request": map[string]any{"number": opened.Number, "url": opened.HTMLURL, "title": title, "base": base, "head": branch}}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "number": int64(opened.Number)}}
			return after, undo, nil
		},
	}, nil
}

func (e *engine) undoPullRequest(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*prepared, error) {
	number, _ := req.IntParam("number")
	pr, err := e.getPullRequest(ctx, r, number)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number)
	if !e.isOurs(r, pr) || pr.Head.Ref == r.DefaultBranch {
		return nil, fmt.Errorf("%s is %w: it is not from a %s branch of this repository", target, ErrNotOurs, e.config.Tools.branchPrefix())
	}
	switch {
	case pr.MergedAt != nil:
		parent, err := e.beforeMerge(ctx, r, pr, pr.MergeCommitSHA, "")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", target, err)
		}
		return e.revertMerged(ctx, r, pr, parent, pr.MergeCommitSHA, toolUndoPullRequest, req)
	case pr.State == "open":
		return e.changeState(r, pr, target, "closed", toolUndoPullRequest), nil
	}
	return e.reopen(ctx, r, pr, target, toolUndoPullRequest)
}

// beforeMerge finds the base branch's commit before a pull request was merged as the commit merged. GitHub does not say how that was done, so without a method it is told from the commits: a merge commit has the pull request's head as its second parent, a rebase ends in copies of the pull request's own commits, and anything else is one squash commit.
func (e *engine) beforeMerge(ctx context.Context, r *repository, pr *pullRequest, merged, method string) (string, error) {
	unknown := errors.New("it cannot be told which commits its merge added; revert it by hand")
	if !fullSHA.MatchString(merged) {
		return "", unknown
	}
	last, err := e.getCommit(ctx, r, merged)
	if err != nil {
		return "", err
	}
	switch {
	case len(last.Parents) == 0:
		return "", unknown
	case len(last.Parents) == 2 && last.Parents[1].SHA == pr.Head.SHA, len(last.Parents) == 1 && method == "squash":
		return last.Parents[0].SHA, nil
	case len(last.Parents) != 1, pr.Commits < 1, pr.Commits > maxRevertCommits:
		// Two other parents are a larger branch that held this one.
		return "", unknown
	}
	if merged != pr.Head.SHA {
		// A squash and a rebase make new commits, so a head that is on the base as it is was pushed there, with whatever came after it.
		if pushed, err := e.isAncestor(ctx, r, pr.Head.SHA, merged); err != nil || pushed {
			return "", cmp.Or(err, unknown)
		}
	}
	own, err := getPaged[commitInfo](ctx, e.client, repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.Itoa(pr.Number)+"/commits", nil, maxRevertCommits)
	if err != nil {
		return "", fmt.Errorf("listing its commits: %w", err)
	}
	if len(own) != pr.Commits {
		return "", unknown
	}
	same := func(c *gitCommit, message string) bool {
		return strings.TrimSpace(c.Message) == strings.TrimSpace(message)
	}
	if method == "" && !slices.ContainsFunc(own, func(c commitInfo) bool { return same(last, c.Commit.Message) }) {
		return last.Parents[0].SHA, nil
	}
	replayed, err := e.replayed(ctx, r, own)
	if err != nil {
		return "", err
	}
	at, parent := last, ""
	for i, message := range slices.Backward(replayed) {
		if len(at.Parents) != 1 || !same(at, message) {
			return "", unknown
		}
		parent = at.Parents[0].SHA
		if i > 0 {
			if at, err = e.getCommit(ctx, r, parent); err != nil {
				return "", err
			}
		}
	}
	if parent == "" {
		return "", unknown
	}
	return parent, nil
}

// replayed lists the messages of the commits a rebase copies: GitHub leaves out merge commits and those that were empty to begin with.
func (e *engine) replayed(ctx context.Context, r *repository, own []commitInfo) ([]string, error) {
	trees := map[string]string{}
	for _, c := range own {
		trees[c.SHA] = c.Commit.Tree.SHA
	}
	var messages []string
	for _, c := range own {
		if len(c.Parents) != 1 {
			continue
		}
		parent := c.Parents[0].SHA
		if trees[parent] == "" {
			before, err := e.getCommit(ctx, r, parent)
			if err != nil {
				return nil, err
			}
			trees[parent] = before.Tree.SHA
		}
		if trees[parent] != c.Commit.Tree.SHA {
			messages = append(messages, c.Commit.Message)
		}
	}
	return messages, nil
}

// checkRevertIsWhole refuses a revert that restores other files than the pull request changed, which would leave part of it or take back someone else's change.
func (e *engine) checkRevertIsWhole(ctx context.Context, r *repository, number int64, restores []*fileChange) error {
	files, err := getPaged[prFile](ctx, e.client, repoPath(e.config.Owner, r.Name)+"/pulls/"+strconv.FormatInt(number, 10)+"/files", nil, compareFilesCap)
	if err != nil {
		return fmt.Errorf("listing the files it changed: %w", err)
	}
	theirs := map[string]bool{}
	for _, f := range files {
		theirs[f.Filename] = true
		if f.Status == "renamed" {
			theirs[f.PreviousFilename] = true
		}
	}
	for _, fc := range restores {
		if !theirs[fc.path] {
			return fmt.Errorf("the merge changed %s, which #%d did not; revert it by hand", fc.path, number)
		}
		delete(theirs, fc.path)
	}
	if len(theirs) > 0 {
		return fmt.Errorf("#%d changed %s, which the merge did not; revert it by hand", number, slices.Sorted(maps.Keys(theirs))[0])
	}
	return nil
}
