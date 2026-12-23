package gitlab

import (
	"cmp"
	"context"
	"crypto/sha256"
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

// The merge request tools propose a change to files and never make it: they push one commit to a new branch of their own, and a person merges.

const (
	defaultBranchPrefix = "marmot/"
	// maxEdits is the manifest's number of edit slots; tools.max_edits and tools.max_files narrow it per runner.
	maxEdits            = 10
	defaultMaxFileBytes = 512 << 10
	maxFileBytesCeiling = 1 << 20
	// maxRevertFiles bounds the files a revert restores.
	maxRevertFiles = 100
	// maxProtectedBranches bounds the protection rules read.
	maxProtectedBranches = 5000
	// maxTitleBytes keeps a title within the 255 characters GitLab takes.
	maxTitleBytes  = 255
	cleanUpTimeout = 30 * time.Second
	stateOpened    = "opened"
	stateClosed    = "closed"
	stateMerged    = "merged"
)

var (
	branchPrefixPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,29}/$`)
	nonSlug             = regexp.MustCompile(`[^a-z0-9]+`)
	// plainPath is a path that shows as it is: printable ASCII with single spaces inside.
	plainPath = regexp.MustCompile(`^[!-~]+( [!-~]+)*$`)
	fullSHA   = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

func editParams() []pluginsdk.ToolParam {
	var params []pluginsdk.ToolParam
	for i := 1; i <= maxEdits; i++ {
		params = append(params,
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("path_%d", i), Description: fmt.Sprintf("Path of the file edit %d changes, which must exist", i),
				Type: pluginsdk.ParamString, Required: i == 1, MaxLength: 512, Pattern: pathChars,
			},
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("old_%d", i), Description: fmt.Sprintf("Text edit %d replaces, which must occur exactly once in the file. It may span lines: to insert lines, give the line they follow and that line with the new ones after it", i),
				Type: pluginsdk.ParamString, Required: i == 1, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true,
			},
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("new_%d", i), Description: fmt.Sprintf("Text that replaces old_%d, which may span lines. Empty removes it", i),
				Type: pluginsdk.ParamString, Required: i == 1, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true,
			},
		)
	}
	return params
}

func mergeRequestWriteSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolOpenMR,
			Version: 1,
			Title:   "Open a merge request",
			Description: "Creates a branch from the base branch, with a name that starts with tools.branch_prefix, commits text edits to existing files in one commit (up to tools.max_edits, 10 by default), and opens a merge request. Nothing is merged. " +
				"Changes to .gitlab-ci.yml, the files it includes and files under .gitlab are refused unless tools.allow_ci_changes is on. Undone by closing the merge request, or by proposing a revert once it is merged.",
			Targets: []pluginsdk.TargetKind{kindMergeRequest},
			Params: append([]pluginsdk.ToolParam{
				projectParam,
				{Name: "base", Description: "Branch to start from and merge into. Defaults to the default branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars},
				{Name: "branch", Description: "What follows tools.branch_prefix in the name of the new branch. Defaults to one made from the title. Not used with a fingerprint, which names the branch itself", Type: pluginsdk.ParamString, MaxLength: 60, Pattern: `[a-z0-9][a-z0-9._-]*`},
				{Name: "title", Description: "Merge request title, also the commit message", Type: pluginsdk.ParamString, Required: true, MaxLength: 240},
				{Name: "body", Description: "Markdown. One short paragraph saying what this changes and why, then a short list of the changes, then links to the evidence (assets, lineage, runs) the change rests on. No raw query rows. @-mentions and quick actions in it do nothing, and Marmot adds its own footer", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "draft", Description: "Open the merge request as a draft", Type: pluginsdk.ParamBool},
				{Name: "fingerprint", Description: "Names the finding this change fixes. With it, every request for one finding uses one branch: if that branch already has an open merge request it is returned and nothing changes, and if its merge request was closed or merged the request is refused", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: `^[a-z0-9-]{8,64}$`},
			}, editParams()...),
			Reversibility: pluginsdk.ReversibilityReversible,
			// Nothing reaches the base branch without a person merging it, though CI may run on the new branch.
			Risk:    pluginsdk.RiskBounded,
			Inverse: toolUndoMR,
		},
		{
			// Its own inverse, since a manifest names one inverse for each tool: undoing a close reopens, undoing a revert closes it.
			Name:    toolUndoMR,
			Version: 1,
			Title:   "Undo a merge request",
			Description: "Takes back a merge request from one of the plugin's own branches. An open one is closed and its branch kept. A merged one stays merged: a new merge request is opened that restores the files it changed, for a person to merge, and it is refused if those files changed since. One that was closed without merging is reopened. " +
				"The plan says which. Undone by running it again on the merge request it returns.",
			Targets:       []pluginsdk.TargetKind{kindMergeRequest},
			Params:        []pluginsdk.ToolParam{projectParam, mrIIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUndoMR,
		},
	}
}

// changeRequest is a merge request as the merge request tools read it.
type changeRequest struct {
	IID             int64  `json:"iid"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	State           string `json:"state"`
	Draft           bool   `json:"draft"`
	WebURL          string `json:"web_url"`
	SourceBranch    string `json:"source_branch"`
	TargetBranch    string `json:"target_branch"`
	SourceProjectID int    `json:"source_project_id"`
	TargetProjectID int    `json:"target_project_id"`
	SHA             string `json:"sha"`
	MergeCommitSHA  string `json:"merge_commit_sha"`
	SquashCommitSHA string `json:"squash_commit_sha"`
	MergeStatus     string `json:"detailed_merge_status"`
	ChangesCount    string `json:"changes_count"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	MergedAt        string `json:"merged_at"`
	ClosedAt        string `json:"closed_at"`
	Author          struct {
		Username string `json:"username"`
	} `json:"author"`
	DiffRefs *struct {
		BaseSHA string `json:"base_sha"`
	} `json:"diff_refs"`
	HeadPipeline *pipeline `json:"head_pipeline"`
}

type repoCommit struct {
	ID        string   `json:"id"`
	ParentIDs []string `json:"parent_ids"`
	Message   string   `json:"message"`
}

func (e *engine) getMergeRequest(ctx context.Context, p *project, iid int64) (*changeRequest, error) {
	var mr changeRequest
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/merge_requests/"+strconv.FormatInt(iid, 10), nil, nil, &mr); err != nil {
		return nil, fmt.Errorf("reading merge request %s!%d: %w", p.PathWithNamespace, iid, err)
	}
	return &mr, nil
}

func (e *engine) getCommit(ctx context.Context, p *project, ref string) (*repoCommit, error) {
	var c repoCommit
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/repository/commits/"+url.PathEscape(ref), url.Values{"stats": {"false"}}, nil, &c); err != nil {
		return nil, fmt.Errorf("reading commit %s: %w", shortSHA(ref), err)
	}
	return &c, nil
}

// branchHead reads the id of the commit a branch points at.
func (e *engine) branchHead(ctx context.Context, p *project, name string) (string, error) {
	c, err := e.branchCommit(ctx, p, name)
	return c.ID, err
}

func (e *engine) branchCommit(ctx context.Context, p *project, name string) (repoCommit, error) {
	var b struct {
		Commit repoCommit `json:"commit"`
	}
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/repository/branches/"+url.PathEscape(name), nil, nil, &b); err != nil {
		return repoCommit{}, fmt.Errorf("reading branch %s: %w", name, err)
	}
	if !fullSHA.MatchString(b.Commit.ID) {
		return repoCommit{}, fmt.Errorf("GitLab named no commit for branch %s", name)
	}
	return b.Commit, nil
}

// isOurs reports whether the plugin opened a merge request: from a branch under the prefix in this same project, never a fork's.
func (e *engine) isOurs(p *project, mr *changeRequest) bool {
	return mr.SourceProjectID == p.ID && mr.TargetProjectID == p.ID && mr.SourceBranch != p.DefaultBranch &&
		strings.HasPrefix(mr.SourceBranch, e.config.Tools.branchPrefix())
}

// branchName is the same for a plan and its execution and differs for any other request, so executing twice finds the branch already there. With a fingerprint every request for one finding names one branch, whatever else it says.
func branchName(req pluginsdk.ToolRequest) string {
	if fp := req.StringParam("fingerprint"); fp != "" {
		return "finding-" + fp
	}
	name := req.StringParam("branch")
	if name == "" {
		name = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(req.StringParam("title")), "-"), "-")
		if len(name) > 40 {
			name = strings.TrimRight(name[:40], "-")
		}
		name = cmp.Or(name, "change")
	}
	params, _ := json.Marshal(req.Params)
	sum := sha256.Sum256([]byte(req.Origin + "\x00" + string(params)))
	return name + "-" + hex.EncodeToString(sum[:])[:8]
}

// checkNewBranch refuses a branch that exists or that a protection rule covers, since a protected branch's pipelines get the protected variables.
func (e *engine) checkNewBranch(ctx context.Context, p *project, branch string) error {
	if err := checkRef(branch); err != nil {
		return err
	}
	if branch == p.DefaultBranch {
		return fmt.Errorf("%s is the default branch, which is %w", branch, ErrOutOfScope)
	}
	_, err := e.branchHead(ctx, p, branch)
	if err == nil {
		return fmt.Errorf("branch %s already exists, so this change may already be proposed; change the title or branch to propose another", branch)
	}
	if !isNotFound(err) {
		return err
	}
	rules, err := getAll[struct {
		Name string `json:"name"`
	}](ctx, e.client, projectPath(p)+"/protected_branches", nil, maxProtectedBranches)
	if err != nil {
		return fmt.Errorf("checking the project's protected branches: %w", err)
	}
	if len(rules) >= maxProtectedBranches {
		return fmt.Errorf("the project has more than the %d protected branch rules that are read", maxProtectedBranches)
	}
	for _, rule := range rules {
		pattern := strings.ReplaceAll(regexp.QuoteMeta(rule.Name), `\*`, `.*`)
		if ok, err := regexp.MatchString(`(?s)^`+pattern+`$`, branch); ok || err != nil {
			return fmt.Errorf("branch %s would be protected by the rule %q, and pushing to a protected branch is %w; set another tools.branch_prefix", branch, oneLine(rule.Name), ErrOutOfScope)
		}
	}
	return nil
}

// proposal is one commit on a new branch and the merge request for it.
type proposal struct {
	branch, base, baseSHA string
	title, description    string
	commitDetail          string
	files                 []*fileChange
	warnings              []string
}

// prepareProposal plans opening a merge request. It is bound to the base branch and its commit, on which the commit is built.
func (e *engine) prepareProposal(p *project, req pluginsdk.ToolRequest, pr proposal, summary string) (*prepared, error) {
	diff, err := diffOf(pr.files)
	if err != nil {
		return nil, err
	}
	beforeFiles, afterFiles := fileStates(pr.files)
	request := map[string]any{"title": pr.title, "description": pr.description, "base": pr.base, "head": pr.branch}
	warnings := append([]string{"pipelines may run on the new branch, with the project's CI/CD variables that are not protected"}, pr.warnings...)
	if pr.base != p.DefaultBranch {
		warnings = append(warnings, fmt.Sprintf("the merge request targets %s, not the default branch %s", pr.base, p.DefaultBranch))
	}
	// The SDK bounds a precondition, and a branch name can be as long as that alone.
	base := pr.base
	if len(base) > 100 {
		sum := sha256.Sum256([]byte(base))
		base = hex.EncodeToString(sum[:])
	}
	return &prepared{
		target:       p.PathWithNamespace + ":" + pr.branch,
		kind:         kindMergeRequest,
		summary:      summary,
		before:       map[string]any{"base": pr.base, "base_sha": pr.baseSHA, "files": beforeFiles},
		after:        map[string]any{"branch": pr.branch, "files": afterFiles, "merge_request": request},
		diff:         diff,
		precondition: base + "@" + pr.baseSHA,
		warnings:     warnings,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			commit, mr, err := e.propose(ctx, p, req, pr)
			if err != nil {
				return nil, nil, err
			}
			after := map[string]any{"branch": pr.branch, "commit": commit, "files": afterFiles,
				"merge_request": map[string]any{"iid": mr.IID, "url": mr.WebURL, "title": pr.title, "base": pr.base, "head": pr.branch}}
			return after, undoMergeRequest(p, mr.IID), nil
		},
	}, nil
}

func undoMergeRequest(p *project, iid int64) *pluginsdk.ToolRequest {
	return &pluginsdk.ToolRequest{Tool: toolUndoMR, Params: map[string]any{"project": p.PathWithNamespace, "iid": iid}}
}

// propose commits the files on a new branch and opens the merge request. The branch is removed again when that fails.
func (e *engine) propose(ctx context.Context, p *project, req pluginsdk.ToolRequest, pr proposal) (string, *changeRequest, error) {
	message := pr.title + "\n\n"
	if pr.commitDetail != "" {
		message += pr.commitDetail + "\n\n"
	}
	message += fmt.Sprintf("Marmot-Origin: %s\nMarmot-Actor: %s\n", req.Origin, req.Identity)
	var commit repoCommit
	// With start_sha GitLab creates the branch, and refuses if it exists, so this can never move a branch someone else made.
	if err := e.client.do(ctx, http.MethodPost, projectPath(p)+"/repository/commits", nil, map[string]any{
		"branch": pr.branch, "start_sha": pr.baseSHA, "commit_message": message, "actions": commitActions(pr.files),
	}, &commit); err != nil {
		err = fmt.Errorf("committing to the new branch %s: %w", pr.branch, err)
		// A 4xx made nothing. After any other failure the branch may be there, and is this commit's if it says so.
		if status := statusOf(err); status < 400 || status >= 500 {
			err = e.cleanUp(ctx, p, pr, err, func(c repoCommit) bool { return strings.TrimSpace(c.Message) == strings.TrimSpace(message) })
		}
		return "", nil, err
	}
	mr, err := e.openFrom(ctx, p, pr, &commit)
	if err != nil {
		return "", nil, e.cleanUp(ctx, p, pr, err, func(c repoCommit) bool { return c.ID == commit.ID })
	}
	return commit.ID, mr, nil
}

// cleanUp removes the branch of a proposal that failed, and returns failed with what is left. A branch that holds anyone else's commit, or that a merge request was opened from after all, is kept.
func (e *engine) cleanUp(ctx context.Context, p *project, pr proposal, failed error, ours func(repoCommit) bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanUpTimeout)
	defer cancel()
	head, err := e.branchCommit(ctx, p, pr.branch)
	if isNotFound(err) {
		return failed
	}
	if err == nil && (!ours(head) || !slices.Equal(head.ParentIDs, []string{pr.baseSHA})) {
		return fmt.Errorf("%w (branch %s is kept, as it holds other commits)", failed, pr.branch)
	}
	if err == nil {
		var existing *prepared
		if existing, err = e.proposed(ctx, p, pr.branch); existing != nil {
			return fmt.Errorf("%w (a merge request from %s was opened all the same)", failed, pr.branch)
		}
	}
	if err == nil {
		err = e.client.do(ctx, http.MethodDelete, projectPath(p)+"/repository/branches/"+url.PathEscape(pr.branch), nil, nil, nil)
	}
	if err != nil {
		log.Warn().Err(err).Str("branch", pr.branch).Msg("Failed to remove the branch of a merge request that could not be opened")
		return fmt.Errorf("%w (branch %s may be left behind)", failed, pr.branch)
	}
	return failed
}

func (e *engine) openFrom(ctx context.Context, p *project, pr proposal, commit *repoCommit) (*changeRequest, error) {
	if !slices.Equal(commit.ParentIDs, []string{pr.baseSHA}) {
		return nil, fmt.Errorf("GitLab did not build the commit on %s", shortSHA(pr.baseSHA))
	}
	// GitLab can store other content than it was sent, such as a pointer for a path kept in Git LFS.
	w := e.walker(p)
	for _, fc := range pr.files {
		entry, err := w.lookupOptional(ctx, commit.ID, fc.path)
		if err != nil {
			return nil, fmt.Errorf("checking the new commit: %w", err)
		}
		var id, mode string
		if entry != nil {
			id, mode = entry.ID, entry.Mode
		}
		if id != fc.newID || (id != "" && mode != fc.newMode) {
			return nil, fmt.Errorf("GitLab stored %s other than as planned", fc.path)
		}
	}
	var mr changeRequest
	// Without target_project_id a fork's merge request may go to the project it was forked from.
	if err := e.client.do(ctx, http.MethodPost, projectPath(p)+"/merge_requests", nil, map[string]any{
		"source_branch": pr.branch, "target_branch": pr.base, "target_project_id": p.ID, "title": pr.title, "description": pr.description,
	}, &mr); err != nil {
		return nil, fmt.Errorf("opening the merge request: %w", err)
	}
	if mr.IID == 0 {
		return nil, fmt.Errorf("GitLab did not return the merge request it opened on %s", p.PathWithNamespace)
	}
	return &mr, nil
}

func (e *engine) openMergeRequest(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*prepared, error) {
	edits, paths, err := e.checkEdits(req)
	if err != nil {
		return nil, err
	}
	if err := e.checkCINames(p, paths); err != nil {
		return nil, err
	}
	base := cmp.Or(req.StringParam("base"), p.DefaultBranch)
	if err := checkRef(base); err != nil {
		return nil, err
	}
	title := inert(oneLine(req.StringParam("title")))
	if title == "" {
		return nil, fmt.Errorf("title is empty")
	}
	if req.BoolParam("draft") {
		title = "Draft: " + title
	}
	title = capText(title, maxTitleBytes)
	branch := e.config.Tools.branchPrefix() + branchName(req)
	if req.StringParam("fingerprint") != "" {
		if existing, err := e.proposed(ctx, p, branch); err != nil || existing != nil {
			return existing, err
		}
	}
	if err := e.checkNewBranch(ctx, p, branch); err != nil {
		return nil, err
	}
	baseSHA, err := e.branchHead(ctx, p, base)
	if err != nil {
		return nil, err
	}
	w := e.walker(p)
	warnings, err := e.checkCIPaths(ctx, w, p, baseSHA, paths)
	if err != nil {
		return nil, err
	}
	files, err := e.applyEdits(ctx, w, baseSHA, edits, paths)
	if err != nil {
		return nil, err
	}
	return e.prepareProposal(p, req, proposal{
		branch: branch, base: base, baseSHA: baseSHA, files: files, title: title, warnings: warnings,
		description: strings.TrimSpace(inert(req.StringParam("body"))) + footer(e.config.marmotRoot(), req.Origin),
	}, fmt.Sprintf("Open a merge request on %s from %s into %s changing %d file(s): %s", p.PathWithNamespace, branch, base, len(files), title))
}

// proposed looks for the plugin's own merge requests from a branch. An open one is the change already proposed, so the plan is to do nothing and return it. A closed or merged one is a decision someone made, which a later run must not undo by opening another.
func (e *engine) proposed(ctx context.Context, p *project, branch string) (*prepared, error) {
	mrs, err := getAll[changeRequest](ctx, e.client, projectPath(p)+"/merge_requests", url.Values{"state": {"all"}, "source_branch": {branch}}, 100)
	if err != nil {
		return nil, fmt.Errorf("looking for merge requests from %s: %w", branch, err)
	}
	var open, done *changeRequest
	for i := range mrs {
		mr := &mrs[i]
		switch {
		case mr.SourceBranch != branch || !e.isOurs(p, mr):
		case mr.State == stateOpened:
			open = cmp.Or(open, mr)
		case done == nil || mr.State == stateMerged:
			done = mr
		}
	}
	switch {
	case open == nil && done == nil:
		return nil, nil
	case open == nil:
		return nil, fmt.Errorf("this change was already proposed as %s!%d from %s, which is %s", p.PathWithNamespace, done.IID, branch, done.State)
	}
	state := map[string]any{"branch": branch, "merge_request": map[string]any{
		"iid": open.IID, "url": open.WebURL, "title": oneLine(open.Title), "base": open.TargetBranch, "head": branch}}
	return &prepared{
		target:       p.PathWithNamespace + ":" + branch,
		kind:         kindMergeRequest,
		summary:      fmt.Sprintf("Nothing to change: already proposed as !%d on %s from %s", open.IID, p.PathWithNamespace, branch),
		before:       state,
		after:        state,
		precondition: fmt.Sprintf("open!%d", open.IID),
		run: func(context.Context) (any, *pluginsdk.ToolRequest, error) {
			return state, nil, nil
		},
	}, nil
}

func (e *engine) undoMergeRequest(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*prepared, error) {
	iid, _ := req.IntParam("iid")
	mr, err := e.getMergeRequest(ctx, p, iid)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("%s!%d", p.PathWithNamespace, iid)
	if !e.isOurs(p, mr) {
		return nil, fmt.Errorf("%s is %w: it is not from a %s branch of this project", target, ErrNotOurs, e.config.Tools.branchPrefix())
	}
	switch mr.State {
	case stateOpened:
		return e.setMergeRequestState(p, mr, target, stateClosed), nil
	case stateClosed:
		head, err := e.branchHead(ctx, p, mr.SourceBranch)
		if err != nil {
			if isNotFound(err) {
				return nil, fmt.Errorf("%s cannot be reopened: its branch %s has been deleted", target, mr.SourceBranch)
			}
			return nil, err
		}
		prep := e.setMergeRequestState(p, mr, target, stateOpened)
		prep.precondition += "@" + head
		if head != mr.SHA {
			prep.warnings = append(prep.warnings, fmt.Sprintf("branch %s changed since %s was closed: it was at %s and is now at %s, and reopening proposes what it holds now", mr.SourceBranch, target, shortSHA(mr.SHA), shortSHA(head)))
		}
		return prep, nil
	case stateMerged:
		return e.revertMergeRequest(ctx, p, mr, target, req)
	}
	return nil, fmt.Errorf("%s is %s, so it is being merged now; try again shortly", target, oneLine(mr.State))
}

func (e *engine) setMergeRequestState(p *project, mr *changeRequest, target, want string) *prepared {
	summary, event := fmt.Sprintf("Close %s, which is not merged, and keep its branch %s", target, mr.SourceBranch), "close"
	if want == stateOpened {
		summary, event = fmt.Sprintf("Reopen %s, which was closed without merging, from %s", target, mr.SourceBranch), "reopen"
	}
	return &prepared{
		target:  target,
		kind:    kindMergeRequest,
		summary: summary,
		before:  map[string]string{"state": mr.State},
		after:   map[string]string{"state": want},
		diff:    fmt.Sprintf("- state: %s\n+ state: %s\n", mr.State, want),
		// Merging, pushing to and commenting on it all change this.
		precondition: mr.State + "@" + mr.SHA + "@" + mr.UpdatedAt,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var updated changeRequest
			if err := e.client.do(ctx, http.MethodPut, projectPath(p)+"/merge_requests/"+strconv.FormatInt(mr.IID, 10), nil, map[string]string{"state_event": event}, &updated); err != nil {
				return nil, nil, fmt.Errorf("setting %s %s: %w", target, want, err)
			}
			if updated.State != want {
				return nil, nil, fmt.Errorf("%s %w: GitLab left it %s", target, ErrStale, oneLine(updated.State))
			}
			return map[string]string{"state": updated.State}, undoMergeRequest(p, mr.IID), nil
		},
	}
}

// mergedRange finds the commits between which a merge changed the target branch: from the commit before it to the one it made. A fast-forward leaves no commit of its own, so there it is the merge request's own commits.
func (e *engine) mergedRange(ctx context.Context, p *project, mr *changeRequest) (string, string, error) {
	made := cmp.Or(mr.MergeCommitSHA, mr.SquashCommitSHA)
	if made != "" && made != mr.SHA {
		c, err := e.getCommit(ctx, p, made)
		if err != nil {
			return "", "", err
		}
		if len(c.ParentIDs) == 0 {
			return "", "", fmt.Errorf("%s has no parent", shortSHA(made))
		}
		// Only a merge commit or a squash holds the whole merge request in one commit.
		if len(c.ParentIDs) == 1 && made != mr.SquashCommitSHA {
			return "", "", errors.New("GitLab does not say which commits it merged; revert it by hand")
		}
		return c.ParentIDs[0], c.ID, nil
	}
	if mr.DiffRefs == nil || !fullSHA.MatchString(mr.DiffRefs.BaseSHA) || !fullSHA.MatchString(mr.SHA) {
		return "", "", errors.New("GitLab does not say which commits it merged; revert it by hand")
	}
	return mr.DiffRefs.BaseSHA, mr.SHA, nil
}

// isAncestor reports whether commit a is b or one of b's ancestors.
func (e *engine) isAncestor(ctx context.Context, p *project, a, b string) (bool, error) {
	var c repoCommit
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/repository/merge_base", url.Values{"refs[]": {a, b}}, nil, &c); err != nil {
		if isNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("comparing %s with %s: %w", shortSHA(a), shortSHA(b), err)
	}
	return c.ID == a, nil
}

// revertMergeRequest plans a merge request that restores what a merged one changed, for a person to merge.
func (e *engine) revertMergeRequest(ctx context.Context, p *project, mr *changeRequest, target string, req pluginsdk.ToolRequest) (*prepared, error) {
	base := mr.TargetBranch
	if err := checkRef(base); err != nil {
		return nil, err
	}
	from, to, err := e.mergedRange(ctx, p, mr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", target, err)
	}
	branch := fmt.Sprintf("%srevert-%d-%s", e.config.Tools.branchPrefix(), mr.IID, shortSHA(to))
	if existing, err := e.proposed(ctx, p, branch); err != nil || existing != nil {
		return existing, err
	}
	if err := e.checkNewBranch(ctx, p, branch); err != nil {
		return nil, err
	}
	head, err := e.branchHead(ctx, p, base)
	if err != nil {
		return nil, err
	}
	for _, pair := range [][2]string{{from, to}, {to, head}} {
		ok, err := e.isAncestor(ctx, p, pair[0], pair[1])
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%s: what it merged is no longer part of %s; revert it by hand", target, base)
		}
	}
	files, warnings, err := e.restoreChanges(ctx, p, from, to, head)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", target, err)
	}
	merged := fmt.Sprintf("!%d, merged as %s", mr.IID, to)
	return e.prepareProposal(p, req, proposal{
		branch: branch, base: base, baseSHA: head, files: files, warnings: warnings,
		title:        capText(inert(fmt.Sprintf("Revert !%d: %s", mr.IID, oneLine(visible(mr.Title)))), maxTitleBytes),
		description:  "Reverts " + merged + "." + footer(e.config.marmotRoot(), req.Origin),
		commitDetail: "This reverts " + merged + ".",
	}, fmt.Sprintf("%s is already merged, so open a merge request from %s into %s that reverts it, restoring %d file(s); nothing changes until a person merges it", target, branch, base, len(files)))
}

// restoreChanges works out how to undo, on top of onto, what changed from commit from to commit to. Every path must still be as to left it, or restoring it would silently drop a later change.
func (e *engine) restoreChanges(ctx context.Context, p *project, from, to, onto string) ([]*fileChange, []string, error) {
	var cmp struct {
		Diffs []struct {
			OldPath string `json:"old_path"`
			NewPath string `json:"new_path"`
		} `json:"diffs"`
		Timeout bool `json:"compare_timeout"`
	}
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/repository/compare", url.Values{"from": {from}, "to": {to}, "straight": {"true"}}, nil, &cmp); err != nil {
		return nil, nil, fmt.Errorf("comparing %s with %s: %w", shortSHA(from), shortSHA(to), err)
	}
	if cmp.Timeout || len(cmp.Diffs) > maxRevertFiles {
		return nil, nil, fmt.Errorf("the change touches more than the %d files a revert restores; revert it by hand", maxRevertFiles)
	}
	var paths []string
	for _, d := range cmp.Diffs {
		for _, path := range []string{d.OldPath, d.NewPath} {
			if err := checkPath(path); err != nil {
				return nil, nil, err
			}
			if !plainPath.MatchString(path) {
				return nil, nil, fmt.Errorf("the path %q has characters that may not show as they are; revert it by hand", path)
			}
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
	}
	slices.Sort(paths)
	w := e.walker(p)
	warnings, err := e.checkCIPaths(ctx, w, p, onto, paths)
	if err != nil {
		return nil, nil, err
	}
	var out []*fileChange
	for _, path := range paths {
		var at [3]*treeEntry
		for i, commit := range []string{from, to, onto} {
			entry, err := w.lookupOptional(ctx, commit, path)
			if err != nil {
				return nil, nil, err
			}
			at[i] = entry
		}
		before, after, current := at[0], at[1], at[2]
		if sameEntry(before, after) {
			continue
		}
		if !sameEntry(current, after) {
			return nil, nil, fmt.Errorf("%s changed again after %s, so restoring it would drop that change; revert it by hand", path, shortSHA(to))
		}
		fc := &fileChange{path: path}
		if after != nil {
			fc.oldID, fc.oldMode = after.ID, after.Mode
			if fc.oldText, err = w.text(ctx, after, path, e.config.Tools.maxFileBytes()); err != nil {
				return nil, nil, fmt.Errorf("%w; revert it by hand", err)
			}
		}
		if before != nil {
			fc.newID, fc.newMode = before.ID, before.Mode
			if fc.newText, err = w.text(ctx, before, path, e.config.Tools.maxFileBytes()); err != nil {
				return nil, nil, fmt.Errorf("%w; revert it by hand", err)
			}
		}
		out = append(out, fc)
	}
	if len(out) == 0 {
		return nil, nil, errors.New("it changed no files, so there is nothing to revert")
	}
	return out, warnings, nil
}

func sameEntry(a, b *treeEntry) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID && a.Mode == b.Mode
}
