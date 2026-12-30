package azuredevops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// commentMarker is appended, hidden, to every comment and pull request the plugin writes, so delete_comment can refuse comments it did not write.
	commentMarker = "<!-- created-by: marmot -->"
	// footerRule starts the footer the plugin appends to what it writes.
	footerRule   = "\n\n---\n"
	zeroObjectID = "0000000000000000000000000000000000000000"
)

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
		return nil, fmt.Errorf("open_pull_request needs at least one edit")
	}
	return edits, nil
}

// checkPath refuses a path that is not a plain path inside the tree: no absolute paths, traversal, empty segments or .git.
func checkPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.ContainsAny(p, "\\\x00") {
		return fmt.Errorf("%q is %w", p, errBadPath)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".git") {
			return fmt.Errorf("%q is %w", p, errBadPath)
		}
	}
	return nil
}

var refSegment = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// checkRef holds a branch to git's own rules, within what the pattern allows.
func checkRef(ref string) error {
	if strings.HasSuffix(ref, ".lock") || strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") {
		return fmt.Errorf("%q is not a valid branch or commit", ref)
	}
	for _, seg := range strings.Split(ref, "/") {
		if !refSegment.MatchString(seg) {
			return fmt.Errorf("%q is not a valid branch or commit", ref)
		}
	}
	return nil
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// branchName is the same for a plan and its execution, which carry the same origin and parameters, and differs for any other request. With a fingerprint it depends on the slug and the fingerprint only, so every request for one finding names one branch.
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
	params, _ := json.Marshal(req.Params)
	sum := sha256.Sum256([]byte(req.Origin + "\x00" + string(params)))
	return name + "-" + hex.EncodeToString(sum[:])[:8]
}

var taskRunOrigin = regexp.MustCompile(`^task_run:([0-9a-f-]{36})$`)

// hostPattern is a DNS name or address with an optional port: nothing that could end a markdown link.
var hostPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?(?::[0-9]{1,5})?$`)

// publicRoot returns raw as https://<host> when it is an https URL with a host and nothing else, or "".
func publicRoot(raw string) string {
	if strings.ContainsAny(raw, "?#@\\ \t\r\n") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || !hostPattern.MatchString(u.Host) {
		return ""
	}
	return "https://" + u.Host
}

// footer is appended to everything the plugin writes for people to read. It links the Marmot instance and the task run, and never shows anything a person or the agent chose.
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

func withoutFooter(body string) string {
	if i := strings.LastIndex(body, footerRule); i >= 0 {
		return body[:i]
	}
	return body
}

// writableRepo reads a repository the runner lets tools change.
func (e *engine) writableRepo(ctx context.Context, proj, name string) (*repository, error) {
	if !e.config.Tools.repoWritable(proj, name) {
		return nil, fmt.Errorf("repository %s/%s is %w: add it to tools.repos", proj, name, errOutOfScope)
	}
	r, err := e.c.getRepository(ctx, proj, name)
	if err != nil {
		return nil, fmt.Errorf("reading repository %s/%s: %w", proj, name, err)
	}
	if r.IsDisabled {
		return nil, refuse("repository %s/%s is disabled", proj, name)
	}
	return r, nil
}

// fileChange is one file open_pull_request rewrites.
type fileChange struct {
	path, objectID, oldText, newText string
}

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
		if !slices.Contains(paths, ed.path) {
			paths = append(paths, ed.path)
		}
	}
	if limit := e.config.Tools.maxFiles(); len(paths) > limit {
		return nil, nil, fmt.Errorf("%d files is above the pipeline's tools.max_files of %d", len(paths), limit)
	}
	return edits, paths, nil
}

// pipelineFiles are the YAML files the repository's pipelines run, without a leading slash and in lower case.
func (e *engine) pipelineFiles(ctx context.Context, proj string, r *repository) ([]string, error) {
	defs, err := e.c.listDefinitions(ctx, proj, url.Values{"repositoryId": {r.ID}, "repositoryType": {"TfsGit"}})
	if err != nil {
		return nil, fmt.Errorf("listing the pipelines of %s/%s: %w", proj, r.Name, err)
	}
	var out []string
	for _, d := range defs {
		if d.Process.YAMLFilename != "" {
			out = append(out, strings.ToLower(strings.TrimPrefix(d.Process.YAMLFilename, "/")))
		}
	}
	return out, nil
}

func (e *engine) openPullRequest(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	proj := req.StringParam("project")
	edits, paths, err := e.checkEdits(req)
	if err != nil {
		return nil, err
	}
	r, err := e.writableRepo(ctx, proj, req.StringParam("repo"))
	if err != nil {
		return nil, err
	}
	base := req.StringParam("base")
	if base == "" {
		base = branchOf(r.DefaultBranch)
	}
	if base == "" {
		return nil, refuse("repository %s/%s is empty", proj, r.Name)
	}
	if err := checkRef(base); err != nil {
		return nil, err
	}
	fullName := proj + "/" + r.Name
	branch := e.config.Tools.branchPrefix() + branchName(req)
	if req.StringParam("fingerprint") != "" {
		existing, err := e.proposed(ctx, proj, r, branch)
		if err != nil || existing != nil {
			return existing, err
		}
	}
	switch existing, err := e.c.getRef(ctx, proj, r.ID, branch); {
	case err != nil:
		return nil, fmt.Errorf("checking for branch %s: %w", branch, err)
	case existing != nil:
		return nil, refuse("branch %s already exists, so this pull request may already be open; change the title or branch to open another", branch)
	}
	baseRef, err := e.c.getRef(ctx, proj, r.ID, base)
	if err != nil {
		return nil, fmt.Errorf("reading branch %s: %w", base, err)
	}
	if baseRef == nil {
		return nil, refuse("branch %s does not exist in %s", base, fullName)
	}
	baseSHA := baseRef.ObjectID

	ciFiles, err := e.pipelineFiles(ctx, proj, r)
	if err != nil {
		return nil, err
	}
	var files []*fileChange
	for _, p := range paths {
		it, err := e.c.getItem(ctx, proj, r.ID, "/"+p, baseSHA, "commit")
		if isNotFound(err) {
			return nil, refuse("%s does not exist at %s; the plugin edits existing files only", p, shortSHA(baseSHA))
		}
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", p, err)
		}
		if it.IsFolder || it.GitObjectType != "blob" || (it.ContentMetadata != nil && it.ContentMetadata.IsBinary) || !utf8.ValidString(it.Content) {
			return nil, refuse("%s is not a text file", p)
		}
		files = append(files, &fileChange{path: p, objectID: it.ObjectID, oldText: it.Content, newText: it.Content})
	}
	for i, ed := range edits {
		fc := files[slices.Index(paths, ed.path)]
		if n := strings.Count(fc.newText, ed.old); n != 1 {
			return nil, refuse("old_%d occurs %d times in %s at %s; it must occur exactly once", i+1, n, ed.path, shortSHA(baseSHA))
		}
		fc.newText = strings.Replace(fc.newText, ed.old, ed.new, 1)
	}
	for _, fc := range files {
		if len(fc.newText) > e.config.Tools.maxFileBytes() {
			return nil, fmt.Errorf("%s would be %d bytes, above the pipeline's tools.max_file_bytes of %d", fc.path, len(fc.newText), e.config.Tools.maxFileBytes())
		}
		if fc.newText == fc.oldText {
			return nil, refuse("the edits leave %s unchanged", fc.path)
		}
		// A validation build runs the branch's own pipeline YAML with the pipeline's secrets before anyone reviews it.
		isCI := slices.Contains(ciFiles, strings.ToLower(fc.path)) || looksLikePipeline(fc.path, fc.oldText) || looksLikePipeline(fc.path, fc.newText)
		if isCI && !e.config.Tools.AllowCIChanges {
			return nil, fmt.Errorf("%s is %w, which a validation build of the new branch would run unreviewed with the pipeline's secrets; set tools.allow_ci_changes to allow it: %w", fc.path, errCIPath, errOutOfScope)
		}
	}

	title, body, draft := req.StringParam("title"), req.StringParam("body"), req.BoolParam("draft")
	beforeFiles, afterFiles := map[string]any{}, map[string]any{}
	var diff strings.Builder
	for _, fc := range files {
		beforeFiles[fc.path] = map[string]string{"object_id": fc.objectID}
		afterFiles[fc.path] = map[string]any{"bytes": len(fc.newText)}
		diff.WriteString(unifiedDiff(fc.path, fc.oldText, fc.newText))
	}
	p := &prepared{
		target:       fmt.Sprintf("%s:%s", fullName, branch),
		kind:         kindPullRequest,
		summary:      fmt.Sprintf("Open a pull request on %s from %s into %s changing %d file(s): %s", fullName, branch, base, len(files), title),
		before:       map[string]any{"base": base, "base_commit": baseSHA, "files": beforeFiles},
		after:        map[string]any{"branch": branch, "files": afterFiles, "pull_request": map[string]any{"title": title, "base": base, "head": branch, "draft": draft}},
		diff:         diff.String(),
		precondition: baseSHA,
		warnings:     []string{"build validation policies and pipelines with branch triggers run against the new branch"},
	}
	if base != branchOf(r.DefaultBranch) {
		p.warnings = append(p.warnings, fmt.Sprintf("the pull request targets %s, not the default branch %s", base, branchOf(r.DefaultBranch)))
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		changes := make([]map[string]any, 0, len(files))
		for _, fc := range files {
			changes = append(changes, map[string]any{
				"changeType": "edit",
				"item":       map[string]string{"path": "/" + fc.path},
				"newContent": map[string]string{"content": fc.newText, "contentType": "rawtext"},
			})
		}
		message := fmt.Sprintf("%s\n\nMarmot-Origin: %s\nMarmot-Actor: %s\n", title, req.Origin, req.Identity)
		// A new ref whose old object is the base commit creates the branch from it, with the commit on top.
		var push struct {
			Commits []struct {
				CommitID string `json:"commitId"`
			} `json:"commits"`
		}
		err := e.c.post(ctx, e.c.coreURL(proj, "_apis", "git", "repositories", r.ID, "pushes"), map[string]any{
			"refUpdates": []map[string]string{{"name": "refs/heads/" + branch, "oldObjectId": baseSHA}},
			"commits":    []map[string]any{{"comment": message, "changes": changes}},
		}, &push)
		if err != nil {
			return nil, nil, fmt.Errorf("pushing branch %s: %w", branch, err)
		}
		commit := ""
		if len(push.Commits) > 0 {
			commit = push.Commits[0].CommitID
		}
		var pr pullRequest
		err = e.c.post(ctx, e.c.coreURL(proj, "_apis", "git", "repositories", r.ID, "pullrequests"), map[string]any{
			"sourceRefName": "refs/heads/" + branch, "targetRefName": "refs/heads/" + base,
			"title": title, "description": strings.TrimSpace(body) + footer("Proposed", publicRoot(e.config.MarmotURL), req.Origin), "isDraft": draft,
		}, &pr)
		if err != nil {
			// The branch is the plugin's own and was made a moment ago, so it is removed rather than left behind.
			if commit != "" {
				derr := e.c.post(ctx, e.c.coreURL(proj, "_apis", "git", "repositories", r.ID, "refs"), []map[string]string{{"name": "refs/heads/" + branch, "oldObjectId": commit, "newObjectId": zeroObjectID}}, nil)
				if derr != nil {
					log.Warn().Err(derr).Str("branch", branch).Msg("Failed to delete the branch of a pull request that could not be opened")
				}
			}
			return nil, nil, fmt.Errorf("opening the pull request: %w", err)
		}
		after := map[string]any{"branch": branch, "commit": commit, "files": afterFiles,
			"pull_request": map[string]any{"number": pr.PullRequestID, "title": title, "base": base, "head": branch, "draft": pr.IsDraft}}
		undo := &pluginsdk.ToolRequest{Tool: toolAbandonPullRequest, Params: map[string]any{"project": proj, "repo": r.Name, "number": int64(pr.PullRequestID)}}
		return after, undo, nil
	}
	return p, nil
}

// proposed looks for pull requests from a fingerprint's branch. An active one is the change already proposed, so the plan does nothing and returns it. An abandoned or completed one is a decision someone made, which a later run for the same finding must not undo.
func (e *engine) proposed(ctx context.Context, proj string, r *repository, branch string) (*prepared, error) {
	prs, err := listSkip[pullRequest](ctx, e.c, e.c.coreURL(proj, "_apis", "git", "repositories", r.ID, "pullrequests"),
		url.Values{"searchCriteria.sourceRefName": {"refs/heads/" + branch}, "searchCriteria.status": {"all"}}, 100)
	if err != nil {
		return nil, fmt.Errorf("looking for pull requests from %s: %w", branch, err)
	}
	for _, pr := range prs {
		if pr.ForkSource != nil {
			continue
		}
		if pr.Status != "active" {
			return nil, refuse("pull request %d from %s is %s, so this finding was already decided", pr.PullRequestID, branch, pr.Status)
		}
		target := fmt.Sprintf("%s/%s!%d", proj, r.Name, pr.PullRequestID)
		state := map[string]any{"number": pr.PullRequestID, "status": pr.Status}
		return &prepared{
			target: target, kind: kindPullRequest,
			summary: fmt.Sprintf("Pull request %d from %s already proposes this change; nothing changes", pr.PullRequestID, branch),
			before:  state, after: state,
			precondition: "existing:" + strconv.Itoa(pr.PullRequestID) + "@" + pr.sourceCommit(),
			run: func(context.Context) (any, *pluginsdk.ToolRequest, error) {
				undo := &pluginsdk.ToolRequest{Tool: toolAbandonPullRequest, Params: map[string]any{"project": proj, "repo": r.Name, "number": int64(pr.PullRequestID)}}
				return state, undo, nil
			},
		}, nil
	}
	return nil, nil
}

// ownPullRequest reads a pull request and requires it to come from one of the plugin's branches in the same repository.
func (e *engine) ownPullRequest(ctx context.Context, proj string, r *repository, number int) (*pullRequest, string, error) {
	target := fmt.Sprintf("%s/%s!%d", proj, r.Name, number)
	pr, err := e.c.getPullRequest(ctx, proj, r.ID, number)
	if err != nil {
		return nil, target, fmt.Errorf("reading pull request %s: %w", target, err)
	}
	if pr.ForkSource != nil || !strings.HasPrefix(pr.SourceRefName, "refs/heads/"+e.config.Tools.branchPrefix()) {
		return nil, target, fmt.Errorf("pull request %s is %w: it is not from a %s branch of this repository", target, errNotOurs, e.config.Tools.branchPrefix())
	}
	return pr, target, nil
}

func (e *engine) setPullRequestStatus(ctx context.Context, req pluginsdk.ToolRequest, want string) (*prepared, error) {
	proj, number := req.StringParam("project"), intParam(req, "number")
	r, err := e.writableRepo(ctx, proj, req.StringParam("repo"))
	if err != nil {
		return nil, err
	}
	pr, target, err := e.ownPullRequest(ctx, proj, r, number)
	if err != nil {
		return nil, err
	}
	from := "active"
	inverse := toolReactivatePullRequest
	verb := "Abandon"
	if want == "active" {
		from, inverse, verb = "abandoned", toolAbandonPullRequest, "Reactivate"
	}
	if pr.Status != from {
		return nil, refuse("pull request %s is %s, not %s", target, pr.Status, from)
	}
	var warnings []string
	if want == "active" {
		warnings = []string{"reactivating fails if the branch was deleted"}
	}
	return &prepared{
		target: target, kind: kindPullRequest,
		summary:      fmt.Sprintf("%s pull request %s: %s", verb, target, oneLine(pr.Title)),
		before:       map[string]any{"status": pr.Status},
		after:        map[string]any{"status": want},
		diff:         fmt.Sprintf("- status: %s\n+ status: %s\n", pr.Status, want),
		precondition: pr.Status + "@" + pr.sourceCommit(),
		warnings:     warnings,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var updated pullRequest
			if err := e.c.patch(ctx, e.c.coreURL(proj, "_apis", "git", "repositories", r.ID, "pullrequests", strconv.Itoa(number)), map[string]string{"status": want}, &updated, ""); err != nil {
				return nil, nil, fmt.Errorf("changing pull request %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"project": proj, "repo": r.Name, "number": int64(number)}}
			return map[string]any{"status": updated.Status}, undo, nil
		},
	}, nil
}

func (e *engine) comment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	proj, number := req.StringParam("project"), intParam(req, "number")
	r, err := e.writableRepo(ctx, proj, req.StringParam("repo"))
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s!%d", proj, r.Name, number)
	pr, err := e.c.getPullRequest(ctx, proj, r.ID, number)
	if err != nil {
		return nil, fmt.Errorf("reading pull request %s: %w", target, err)
	}
	if pr.Status != "active" {
		return nil, refuse("pull request %s is %s", target, pr.Status)
	}
	text := strings.TrimSpace(req.StringParam("body"))
	body := text + footer("Posted", publicRoot(e.config.MarmotURL), req.Origin)
	return &prepared{
		target: target, kind: kindPullRequest,
		summary:      fmt.Sprintf("Comment on pull request %s: %s", target, oneLine(pr.Title)),
		after:        map[string]any{"comment": body},
		diff:         "+ comment: " + strconv.Quote(text) + "\n",
		precondition: pr.Status + "@" + pr.sourceCommit(),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var t thread
			err := e.c.post(ctx, e.c.coreURL(proj, "_apis", "git", "repositories", r.ID, "pullRequests", strconv.Itoa(number), "threads"), map[string]any{
				"comments": []map[string]any{{"parentCommentId": 0, "content": body, "commentType": 1}},
				"status":   1,
			}, &t)
			if err != nil {
				return nil, nil, fmt.Errorf("commenting on %s: %w", target, err)
			}
			if len(t.Comments) == 0 {
				return map[string]any{"thread_id": t.ID}, nil, nil
			}
			c := t.Comments[0]
			undo := &pluginsdk.ToolRequest{Tool: toolDeleteComment, Params: map[string]any{"project": proj, "repo": r.Name, "number": int64(number), "thread_id": int64(t.ID), "comment_id": int64(c.ID)}}
			return map[string]any{"thread_id": t.ID, "comment_id": c.ID}, undo, nil
		},
	}, nil
}

func (e *engine) deleteComment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	proj, number := req.StringParam("project"), intParam(req, "number")
	threadID, commentID := intParam(req, "thread_id"), intParam(req, "comment_id")
	r, err := e.writableRepo(ctx, proj, req.StringParam("repo"))
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s/%s!%d thread %d comment %d", proj, r.Name, number, threadID, commentID)
	t, err := e.c.getThread(ctx, proj, r.ID, number, threadID)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", target, err)
	}
	i := slices.IndexFunc(t.Comments, func(c comment) bool { return c.ID == commentID })
	if i < 0 || t.Comments[i].IsDeleted {
		return nil, refuse("%s does not exist", target)
	}
	c := t.Comments[i]
	if !strings.HasSuffix(strings.TrimSpace(c.Content), commentMarker) {
		return nil, fmt.Errorf("%s is %w: it has no Marmot marker", target, errNotOurs)
	}
	// The marker is plain text anyone can paste, so the author must be the identity the plugin signs in as.
	me, err := e.c.me(ctx)
	if err != nil {
		return nil, fmt.Errorf("checking who the credential is: %w", err)
	}
	if me == "" || !strings.EqualFold(me, c.Author.ID) {
		return nil, fmt.Errorf("%s is %w: it was written by %s", target, errNotOurs, c.Author.DisplayName)
	}
	text := withoutFooter(c.Content)
	return &prepared{
		target: target, kind: kindComment,
		summary:      fmt.Sprintf("Delete %s", target),
		before:       map[string]any{"comment": c.Content},
		after:        map[string]any{},
		diff:         "- comment: " + strconv.Quote(text) + "\n",
		precondition: c.LastContentUpdatedDate,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			_, err := e.c.do(ctx, request{method: "DELETE", url: e.c.coreURL(proj, "_apis", "git", "repositories", r.ID, "pullRequests", strconv.Itoa(number), "threads", strconv.Itoa(threadID), "comments", strconv.Itoa(commentID))}, nil)
			if err != nil {
				return nil, nil, fmt.Errorf("deleting %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: toolComment, Params: map[string]any{"project": proj, "repo": r.Name, "number": int64(number), "body": capText(text, pluginsdk.MaxStringParamLength)}}
			return map[string]any{}, undo, nil
		},
	}, nil
}

func (e *engine) tag(ctx context.Context, req pluginsdk.ToolRequest, add bool) (*prepared, error) {
	proj, id, tag := req.StringParam("project"), intParam(req, "id"), strings.TrimSpace(req.StringParam("tag"))
	if !e.config.Tools.projectWritable(proj) {
		return nil, fmt.Errorf("project %s is %w: add it to tools.projects", proj, errOutOfScope)
	}
	target := fmt.Sprintf("%s#%d", proj, id)
	w, err := e.c.getWorkItem(ctx, proj, id, []string{"System.TeamProject", "System.Tags", "System.Title"})
	if err != nil {
		return nil, fmt.Errorf("reading work item %s: %w", target, err)
	}
	if !strings.EqualFold(w.field("System.TeamProject"), proj) {
		return nil, fmt.Errorf("work item %d is in project %s, which is %w", id, w.field("System.TeamProject"), errOutOfScope)
	}
	before := splitTags(w.field("System.Tags"))
	has := slices.ContainsFunc(before, func(t string) bool { return strings.EqualFold(t, tag) })
	after := slices.Clone(before)
	verb, inverse := "Add", toolRemoveTag
	switch {
	case add && has:
		return nil, refuse("work item %s already has tag %q", target, tag)
	case !add && !has:
		return nil, refuse("work item %s has no tag %q", target, tag)
	case add:
		after = append(after, tag)
	default:
		after = slices.DeleteFunc(after, func(t string) bool { return strings.EqualFold(t, tag) })
		verb, inverse = "Remove", toolAddTag
	}
	rev := w.Rev
	return &prepared{
		target: target, kind: kindWorkItem,
		summary:      fmt.Sprintf("%s tag %q on work item %s: %s", verb, tag, target, oneLine(w.field("System.Title"))),
		before:       map[string]any{"tags": nonNil(before)},
		after:        map[string]any{"tags": nonNil(after)},
		diff:         fmt.Sprintf("- tags: %s\n+ tags: %s\n", strings.Join(before, "; "), strings.Join(after, "; ")),
		precondition: "rev:" + strconv.Itoa(rev),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			// The test operation makes Azure DevOps refuse the change if anyone edited the work item since the plan.
			ops := []map[string]any{
				{"op": "test", "path": "/rev", "value": rev},
				{"op": "add", "path": "/fields/System.Tags", "value": strings.Join(after, "; ")},
			}
			var updated workItem
			if err := e.c.patch(ctx, e.c.coreURL(proj, "_apis", "wit", "workitems", strconv.Itoa(id)), ops, &updated, "application/json-patch+json"); err != nil {
				return nil, nil, fmt.Errorf("changing the tags of work item %s: %w", target, err)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"project": proj, "id": int64(id), "tag": tag}}
			return map[string]any{"tags": nonNil(splitTags(updated.field("System.Tags")))}, undo, nil
		},
	}, nil
}

// runParamValues reads the parameter slots of run_pipeline, refusing a value without a name and a name given twice.
func runParamValues(req pluginsdk.ToolRequest) (map[string]string, error) {
	out := map[string]string{}
	for i := 1; i <= maxRunParams; i++ {
		name, hasName := req.Params[fmt.Sprintf("param_%d_name", i)]
		value, hasValue := req.Params[fmt.Sprintf("param_%d_value", i)]
		switch {
		case !hasName && !hasValue:
			continue
		case !hasName || !hasValue:
			return nil, fmt.Errorf("parameter %d needs param_%d_name and param_%d_value together", i, i, i)
		}
		n := fmt.Sprint(name)
		if _, dup := out[n]; dup {
			return nil, fmt.Errorf("parameter %q is given twice", n)
		}
		out[n] = fmt.Sprint(value)
	}
	return out, nil
}

// checkRunParams holds the values to the parameters the pipeline's YAML declares and returns them typed as Azure DevOps takes them. Only scalar parameters can be set; a parameter with no default must be given.
func checkRunParams(declared []pipelineParam, given map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for name, value := range given {
		i := slices.IndexFunc(declared, func(p pipelineParam) bool { return p.Name == name })
		if i < 0 {
			return nil, refuse("the pipeline declares no parameter %q", name)
		}
		p := declared[i]
		typ := strings.ToLower(p.Type)
		if typ == "" {
			typ = "string"
		}
		switch typ {
		case "boolean":
			if value != "true" && value != "false" {
				return nil, refuse("parameter %q is a boolean; give true or false", name)
			}
		case "number":
			if _, err := strconv.ParseFloat(value, 64); err != nil {
				return nil, refuse("parameter %q is a number; %q is not one", name, value)
			}
		case "string":
		default:
			return nil, refuse("parameter %q is of type %s, which run_pipeline cannot set", name, p.Type)
		}
		if len(p.Values) > 0 && !slices.ContainsFunc(p.Values, func(v any) bool { return fmt.Sprint(v) == value }) {
			return nil, refuse("parameter %q takes one of %v, not %q", name, p.Values, value)
		}
		out[name] = value
	}
	for _, p := range declared {
		if _, ok := out[p.Name]; !ok && p.Default == nil {
			return nil, refuse("parameter %q has no default, so it must be given", p.Name)
		}
	}
	return out, nil
}

func (e *engine) runPipeline(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	proj, id := req.StringParam("project"), intParam(req, "pipeline_id")
	if !e.config.Tools.pipelineWritable(proj, id) {
		return nil, fmt.Errorf("pipeline %s/%d is %w: add it to tools.pipelines", proj, id, errOutOfScope)
	}
	given, err := runParamValues(req)
	if err != nil {
		return nil, err
	}
	d, err := e.c.getDefinition(ctx, proj, id)
	if err != nil {
		return nil, fmt.Errorf("reading pipeline %s/%d: %w", proj, id, err)
	}
	target := fmt.Sprintf("%s/pipeline/%d", proj, id)
	if d.Process.Type != processYAML || !strings.EqualFold(d.Repository.Type, "TfsGit") {
		return nil, refuse("pipeline %s is not a YAML pipeline in Azure Repos, so its parameters cannot be checked", d.Name)
	}
	if d.QueueStatus != "" && d.QueueStatus != "enabled" {
		return nil, refuse("pipeline %s is %s", d.Name, d.QueueStatus)
	}
	branch := req.StringParam("branch")
	if branch == "" {
		branch = branchOf(d.Repository.DefaultBranch)
	}
	if err := checkRef(branch); err != nil {
		return nil, err
	}
	path := d.Process.YAMLFilename
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	it, err := e.c.getItem(ctx, proj, d.Repository.ID, path, branch, "branch")
	if err != nil {
		return nil, fmt.Errorf("reading %s on %s: %w", path, branch, err)
	}
	parsed, err := parsePipeline(it.Content)
	if err != nil {
		return nil, refuse("%s on %s: %v", path, branch, err)
	}
	params, err := checkRunParams(parsed.Parameters, given)
	if err != nil {
		return nil, err
	}
	active, err := e.c.listBuilds(ctx, proj, url.Values{"definitions": {strconv.Itoa(id)}, "statusFilter": {"inProgress,notStarted"}, "$top": {"1"}})
	if err != nil {
		return nil, fmt.Errorf("checking for runs of %s in progress: %w", d.Name, err)
	}
	if len(active) > 0 {
		return nil, refuse("pipeline %s already has run %d %s", d.Name, active[0].ID, active[0].Status)
	}
	state := map[string]any{"revision": d.Revision, "yaml": it.ObjectID, "branch": branch, "params": params}
	sum := sha256.Sum256(jsonRaw(state))
	return &prepared{
		target: target, kind: kindPipeline,
		summary:      fmt.Sprintf("Run pipeline %s on %s", d.Name, branch),
		before:       map[string]any{"active_runs": 0},
		after:        map[string]any{"branch": branch, "parameters": params},
		precondition: "v1:" + hex.EncodeToString(sum[:16]),
		warnings:     []string{fmt.Sprintf("the run executes %s from %s, including every deployment it makes", path, branch)},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			body := map[string]any{"resources": map[string]any{"repositories": map[string]any{"self": map[string]string{"refName": "refs/heads/" + branch}}}}
			if len(params) > 0 {
				body["templateParameters"] = params
			}
			var run struct {
				ID    int    `json:"id"`
				State string `json:"state"`
				Links links  `json:"_links"`
			}
			if err := e.c.post(ctx, e.c.coreURL(proj, "_apis", "pipelines", strconv.Itoa(id), "runs"), body, &run); err != nil {
				return nil, nil, fmt.Errorf("running pipeline %s: %w", d.Name, err)
			}
			log.Info().Str("tool", toolRunPipeline).Str("target", target).Str("origin", req.Origin).Str("identity", req.Identity).Int("run", run.ID).Msg("Ran Azure DevOps pipeline")
			return map[string]any{"run_id": run.ID, "state": run.State, "url": run.Links.Web.Href}, nil, nil
		},
	}, nil
}

func (e *engine) cancelRun(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	proj, id := req.StringParam("project"), intParam(req, "run_id")
	b, err := e.c.getBuild(ctx, proj, id)
	if err != nil {
		return nil, fmt.Errorf("reading run %d: %w", id, err)
	}
	if !e.config.Tools.pipelineWritable(proj, b.Definition.ID) {
		return nil, fmt.Errorf("run %d is of pipeline %s/%d, which is %w: add it to tools.pipelines", id, proj, b.Definition.ID, errOutOfScope)
	}
	if b.Status != "inProgress" && b.Status != "notStarted" {
		return nil, refuse("run %d of %s is %s", id, b.Definition.Name, b.Status)
	}
	target := fmt.Sprintf("%s/run/%d", proj, id)
	return &prepared{
		target: target, kind: kindRun,
		summary:      fmt.Sprintf("Cancel run %s of pipeline %s on %s", b.BuildNumber, b.Definition.Name, branchOf(b.SourceBranch)),
		before:       map[string]any{"status": b.Status},
		after:        map[string]any{"status": "cancelling"},
		diff:         fmt.Sprintf("- status: %s\n+ status: cancelling\n", b.Status),
		precondition: b.Status + "@" + b.StartTime,
		warnings:     []string{"steps already finished stay finished, and a cancelled run cannot be resumed"},
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var updated build
			if err := e.c.patch(ctx, e.c.coreURL(proj, "_apis", "build", "builds", strconv.Itoa(id)), map[string]string{"status": "cancelling"}, &updated, ""); err != nil {
				return nil, nil, fmt.Errorf("cancelling run %d: %w", id, err)
			}
			log.Info().Str("tool", toolCancelRun).Str("target", target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Cancelled Azure DevOps run")
			return map[string]any{"status": updated.Status}, nil, nil
		},
	}, nil
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
