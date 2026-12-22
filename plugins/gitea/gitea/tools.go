package gitea

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Repos          []string `json:"repos,omitempty" label:"Repositories" description:"Repositories, by name, that tools may change. Empty allows none; reads need no entry here"`
	BranchPrefix   string   `json:"branch_prefix,omitempty" description:"Prefix of every branch the plugin creates, ending in a slash. Only pull requests from such a branch can be closed or reopened" default:"marmot/"`
	MaxEdits       int      `json:"max_edits,omitempty" label:"Most edits" description:"Most edits one open_pull_request may make, from 1 to 10" default:"10"`
	MaxFiles       int      `json:"max_files,omitempty" label:"Most files" description:"Most files one open_pull_request may change, from 1 to 10. The same as the most edits when empty"`
	MaxFileBytes   int      `json:"max_file_bytes,omitempty" label:"Largest file, in bytes" description:"Size of the largest file a pull request may edit, up to 1 MiB" default:"524288"`
	AllowCIChanges bool     `json:"allow_ci_changes,omitempty" label:"Allow CI changes" description:"Allow pull requests that change Actions workflows (.gitea, .forgejo or .github workflows and actions). A pull request from a branch in the repository runs its own workflow changes, with the repository's secrets"`
}

const (
	defaultBranchPrefix = "marmot/"
	// maxEdits is the manifest's number of edit slots, which is static so its digest is too; tools.max_edits and tools.max_files narrow it per runner.
	maxEdits            = 10
	defaultMaxFileBytes = 512 << 10
	maxFileBytesCeiling = 1 << 20
)

var branchPrefixPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,29}/$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, r := range c.Repos {
		if !validRepoName(r) {
			return fmt.Errorf("tools.repos: %q is not a repository name", r)
		}
	}
	if c.BranchPrefix != "" && !branchPrefixPattern.MatchString(c.BranchPrefix) {
		return fmt.Errorf("tools.branch_prefix %q must be lower case, at most 31 characters, and end in a slash, such as marmot/", c.BranchPrefix)
	}
	if c.MaxEdits < 0 || c.MaxEdits > maxEdits {
		return fmt.Errorf("tools.max_edits must be between 1 and %d", maxEdits)
	}
	if c.MaxFiles < 0 || c.MaxFiles > maxEdits {
		return fmt.Errorf("tools.max_files must be between 1 and %d", maxEdits)
	}
	if c.MaxFileBytes < 0 || c.MaxFileBytes > maxFileBytesCeiling {
		return fmt.Errorf("tools.max_file_bytes must be between 1 and %d", maxFileBytesCeiling)
	}
	return nil
}

// The nested tools section gets no defaults from the SDK, so zero means the default here.
func (c *ToolsConfig) branchPrefix() string {
	if c.BranchPrefix == "" {
		return defaultBranchPrefix
	}
	return c.BranchPrefix
}

func (c *ToolsConfig) maxEdits() int {
	if c.MaxEdits == 0 {
		return maxEdits
	}
	return c.MaxEdits
}

// maxFiles defaults to the edit limit, since one edit never touches more than one file.
func (c *ToolsConfig) maxFiles() int {
	if c.MaxFiles == 0 {
		return c.maxEdits()
	}
	return c.MaxFiles
}

func (c *ToolsConfig) maxFileBytes() int {
	if c.MaxFileBytes == 0 {
		return defaultMaxFileBytes
	}
	return c.MaxFileBytes
}

func (c *ToolsConfig) writable(repo string) bool {
	return slices.Contains(c.Repos, repo)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindPullRequest pluginsdk.TargetKind = "gitea/pullrequest"
	kindIssue       pluginsdk.TargetKind = "gitea/issue"
	kindComment     pluginsdk.TargetKind = "gitea/comment"
	kindLabel       pluginsdk.TargetKind = "gitea/label"
	kindFile        pluginsdk.TargetKind = "gitea/file"
	kindRepository  pluginsdk.TargetKind = "gitea/repository"
)

// Tool names. They match the GitHub plugin's where the tool does the same thing.
const (
	toolOpenPullRequest    = "open_pull_request"
	toolClosePullRequest   = "close_pull_request"
	toolReopenPullRequest  = "reopen_pull_request"
	toolCommentPull        = "comment_on_pull_request"
	toolDeleteComment      = "delete_comment"
	toolOpenIssue          = "open_issue"
	toolCloseIssue         = "close_issue"
	toolReopenIssue        = "reopen_issue"
	toolCommentIssue       = "comment_on_issue"
	toolDeleteIssueComment = "delete_issue_comment"
	toolAddLabel           = "add_label"
	toolRemoveLabel        = "remove_label"

	toolReadFile         = "read_file"
	toolReadPullRequest  = "read_pull_request"
	toolListPullRequests = "list_pull_requests"
	toolReadIssue        = "read_issue"
)

const (
	// pathChars bounds a path parameter to characters that need no quoting anywhere it is shown; traversal and .git are refused in code.
	pathChars = `[A-Za-z0-9._@+/-]+`
	// refChars is the same for a branch, tag or commit.
	refChars = `[A-Za-z0-9._/-]+`
	// labelChars allows the names people give labels, including scoped ones such as kind/bug, without control characters or markup.
	labelChars = `[A-Za-z0-9 ._:/+#&()-]+`
)

var (
	repoParam = pluginsdk.ToolParam{
		Name: "repo", Description: "Repository name, under the configured owner", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 100, Pattern: `[A-Za-z0-9._-]+`,
	}
	pullNumberParam = pluginsdk.ToolParam{
		Name: "number", Description: "Pull request number", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32,
	}
	issueNumberParam = pluginsdk.ToolParam{
		Name: "number", Description: "Issue number", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32,
	}
	eitherNumberParam = pluginsdk.ToolParam{
		Name: "number", Description: "Issue or pull request number", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32,
	}
	commentIDParam = pluginsdk.ToolParam{
		Name: "comment_id", Description: "Comment id", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<53 - 1,
	}
	commentBodyParam = pluginsdk.ToolParam{
		Name: "body", Description: "Markdown. Short and specific; Marmot adds its own footer", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true,
	}
	labelParam = pluginsdk.ToolParam{
		Name: "label", Description: "Name of a label that already exists in the repository or its organisation", Type: pluginsdk.ParamString, Required: true, MaxLength: 100, Pattern: labelChars,
	}
	fingerprintPattern = `^[a-z0-9-]{8,64}$`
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

// ToolSpecs is the plugin's tool manifest. The writes open, close and reopen pull requests from the plugin's own branches, open, close and reopen the plugin's own issues, comment and delete the plugin's own comments, and add and remove existing labels. None pushes to a branch the plugin did not create, merges, deletes a branch it did not just create, creates a label or touches repository settings. The reads, at the end, return files, pull requests and issues and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolOpenPullRequest,
			Version: 1,
			Title:   "Open a pull request",
			Description: "Creates a branch from the base branch, with a name that starts with tools.branch_prefix, commits text edits to existing files in one commit (up to tools.max_edits, 10 by default), and opens a pull request. Nothing is merged. " +
				"Changes to Actions workflows are refused unless tools.allow_ci_changes is on. Undone by closing the pull request.",
			Targets: []pluginsdk.TargetKind{kindPullRequest},
			Params: append([]pluginsdk.ToolParam{
				repoParam,
				{Name: "base", Description: "Branch to start from and merge into. Defaults to the default branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars},
				{Name: "branch", Description: "What follows tools.branch_prefix in the name of the new branch. Defaults to one made from the title", Type: pluginsdk.ParamString, MaxLength: 60, Pattern: `[a-z0-9][a-z0-9._-]*`},
				{Name: "title", Description: "Pull request title, also the commit message", Type: pluginsdk.ParamString, Required: true, MaxLength: 256},
				{Name: "body", Description: "Markdown. One short paragraph saying what this changes and why, then a short list of the changes, then links to the evidence (assets, lineage, runs) the change rests on. No raw query rows. Marmot adds its own footer", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "fingerprint", Description: "Names the finding this change fixes. With it, every request for one finding uses one branch: if that branch already has an open pull request it is returned and nothing changes, and if its pull request was closed or merged the request is refused", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: fingerprintPattern},
			}, editParams()...),
			Reversibility: pluginsdk.ReversibilityReversible,
			// Nothing reaches the base branch without a person merging it, so it is bounded, though CI may run on the new branch.
			Risk:    pluginsdk.RiskBounded,
			Inverse: toolClosePullRequest,
		},
		{
			Name:          toolClosePullRequest,
			Version:       1,
			Title:         "Close a pull request",
			Description:   "Closes an open, unmerged pull request from one of the plugin's own branches in the same repository. The branch is kept, so the pull request can be reopened.",
			Targets:       []pluginsdk.TargetKind{kindPullRequest},
			Params:        []pluginsdk.ToolParam{repoParam, pullNumberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolReopenPullRequest,
		},
		{
			// Only here because close_pull_request is reversible, and a reversible tool's inverse must be in the manifest.
			Name:          toolReopenPullRequest,
			Version:       1,
			Title:         "Reopen a pull request",
			Description:   "Reopens a closed, unmerged pull request from one of the plugin's own branches, if the branch still exists.",
			Targets:       []pluginsdk.TargetKind{kindPullRequest},
			Params:        []pluginsdk.ToolParam{repoParam, pullNumberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolClosePullRequest,
		},
		{
			Name:        toolCommentPull,
			Version:     1,
			Title:       "Comment on a pull request",
			Description: "Adds a comment to an open pull request. Undone by deleting the comment, though notifications already sent stay sent.",
			Targets:     []pluginsdk.TargetKind{kindPullRequest},
			Params:      []pluginsdk.ToolParam{repoParam, pullNumberParam, commentBodyParam},
			// Reversible rather than irreversible: delete_comment removes the comment and everything it says, which is the change. The notifications Gitea sends cannot be recalled, which the plan warns of.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteComment,
		},
		{
			// Only here as comment_on_pull_request's inverse. It deletes nothing but a comment the plugin posted.
			Name:          toolDeleteComment,
			Version:       1,
			Title:         "Delete a comment",
			Description:   "Deletes a pull request comment the plugin posted, recognised by the marker it adds to each and by its author. Undone by posting the same text again, as a new comment.",
			Targets:       []pluginsdk.TargetKind{kindComment},
			Params:        []pluginsdk.ToolParam{repoParam, commentIDParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCommentPull,
		},
		{
			Name:    toolOpenIssue,
			Version: 1,
			Title:   "Open an issue",
			Description: "Opens an issue. Each request is opened once: with a fingerprint, every request for that finding names one issue, so an open one is returned and nothing changes, and a closed one refuses the request. " +
				"Undone by closing the issue.",
			Targets: []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				repoParam,
				{Name: "title", Description: "Issue title", Type: pluginsdk.ParamString, Required: true, MaxLength: 256},
				{Name: "body", Description: "Markdown. One short paragraph saying what is wrong and why it matters, then links to the evidence (assets, lineage, runs). No raw query rows. Marmot adds its own footer", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "fingerprint", Description: "Names the finding this issue reports. With it, every request for one finding uses one issue: if it is open it is returned and nothing changes, and if it was closed the request is refused", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: fingerprintPattern},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCloseIssue,
		},
		{
			Name:          toolCloseIssue,
			Version:       1,
			Title:         "Close an issue",
			Description:   "Closes an open issue the plugin opened.",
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
			Name:          toolCommentIssue,
			Version:       1,
			Title:         "Comment on an issue",
			Description:   "Adds a comment to an open, unlocked issue, not a pull request. Undone by deleting the comment, though notifications already sent stay sent.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{repoParam, issueNumberParam, commentBodyParam},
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
		{
			Name:    toolAddLabel,
			Version: 1,
			Title:   "Add a label",
			Description: "Adds an existing label of the repository or its organisation to an issue or pull request. Labels are never created, and an exclusive (scoped) label is refused, since adding one removes the others in its scope. " +
				"Undone by removing the label.",
			Targets:       []pluginsdk.TargetKind{kindLabel},
			Params:        []pluginsdk.ToolParam{repoParam, eitherNumberParam, labelParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRemoveLabel,
		},
		{
			Name:          toolRemoveLabel,
			Version:       1,
			Title:         "Remove a label",
			Description:   "Removes a label from an issue or pull request. The label itself is kept. Undone by adding it again.",
			Targets:       []pluginsdk.TargetKind{kindLabel},
			Params:        []pluginsdk.ToolParam{repoParam, eitherNumberParam, labelParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddLabel,
		},
		{
			Name:        toolReadFile,
			Version:     1,
			Title:       "Read a file",
			Description: "Returns one text file of a repository at a branch, tag or commit, up to 64 KiB. File contents are text anyone who can push wrote.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Params: []pluginsdk.ToolParam{
				repoParam,
				{Name: "path", Description: "Path of the file in the repository", Type: pluginsdk.ParamString, Required: true, MaxLength: 512, Pattern: pathChars},
				{Name: "ref", Description: "Branch, tag or commit to read. Defaults to the default branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolReadPullRequest,
			Version:       1,
			Title:         "Read a pull request",
			Description:   "Returns one pull request: its state, branches, head commit, labels, reviewers, body, the files it changes and its most recent comments. Titles, bodies and comments are text people wrote.",
			Targets:       []pluginsdk.TargetKind{kindPullRequest},
			Params:        []pluginsdk.ToolParam{repoParam, pullNumberParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListPullRequests,
			Version:     1,
			Title:       "List pull requests",
			Description: "Returns a repository's pull requests, most recently updated first: number, title, state, author, branches and labels. Titles are text people wrote.",
			Targets:     []pluginsdk.TargetKind{kindRepository},
			Params: []pluginsdk.ToolParam{
				repoParam,
				{Name: "state", Description: "Which pull requests to list. Defaults to open", Type: pluginsdk.ParamEnum, Enum: []string{"open", "closed", "all"}},
				{Name: "limit", Description: "Most pull requests to return. Defaults to 25", Type: pluginsdk.ParamInt, Min: 1, Max: 50},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolReadIssue,
			Version:       1,
			Title:         "Read an issue",
			Description:   "Returns one issue with its state, labels, assignees, body and most recent comments. Titles, bodies and comments are text people wrote.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{repoParam, issueNumberParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := newEngine(rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := newEngine(rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a repository or object the runner's config does not let tools touch.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for a pull request, issue or comment the plugin did not make.
	ErrNotOurs = errors.New("not made by this plugin")
	// ErrState refuses a change the target's state does not allow, such as closing a merged pull request.
	ErrState = errors.New("not in a state that allows this")
	// ErrCIPath refuses an edit to the repository's CI definitions.
	ErrCIPath = errors.New("a CI definition")
	// ErrBadPath refuses a path that could leave the repository's tree or reach into .git.
	ErrBadPath = errors.New("not a plain path inside the repository")
)

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs), errors.Is(err, ErrCIPath):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrBadPath):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
