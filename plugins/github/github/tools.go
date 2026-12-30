package github

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"regexp"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what
// the token itself may do. It is the runner's own config, so a caller
// choosing a tool cannot widen it.
type ToolsConfig struct {
	Repos          []string `json:"repos,omitempty" label:"Repositories" description:"Repositories, by name, that tools may change. Empty allows none; reads need no entry here"`
	BranchPrefix   string   `json:"branch_prefix,omitempty" description:"Prefix of every branch the plugin creates, ending in a slash. Only pull requests from such a branch can be closed or reopened" default:"marmot/"`
	MaxEdits       int      `json:"max_edits,omitempty" label:"Most edits" description:"Most edits one open_pull_request or push_to_pull_request may make, from 1 to 10" default:"10"`
	MaxFiles       int      `json:"max_files,omitempty" label:"Most files" description:"Most files one open_pull_request or push_to_pull_request may change, from 1 to 10. The same as the most edits when empty"`
	MaxFileBytes   int      `json:"max_file_bytes,omitempty" label:"Largest file, in bytes" description:"Size of the largest file a pull request may edit, up to 1 MiB" default:"524288"`
	AllowCIChanges bool     `json:"allow_ci_changes,omitempty" label:"Allow CI changes" description:"Allow pull requests that change files that define CI: anything under .github, actions the repository holds, and the files of other CI systems. A pull request from a branch in the repository runs its own changes to them, with the repository's secrets"`
	// AllowApprove is off by default because an approval from the
	// plugin's token can satisfy a required review on a protected branch,
	// though no person looked at the change.
	AllowApprove bool `json:"allow_approve,omitempty" label:"Allow approvals" description:"Let review_pull_request approve. An approval from the plugin's token is an agent's review, never a person's; do not count it towards required reviews"`
	AllowMerge   bool `json:"allow_merge,omitempty" label:"Allow merging" description:"Let merge_pull_request merge a pull request whose checks have all passed. Off by default"`
	// MergeAnyBranch widens merging past the plugin's own branches; a
	// fork's pull request stays refused, since nothing in it came from
	// someone with push access.
	MergeAnyBranch bool `json:"merge_any_branch,omitempty" label:"Merge any branch" description:"Let merge_pull_request merge pull requests from any branch of the repository, not only the plugin's own. Forks are never merged"`
	// AllowMergeWithoutChecks is off by default because a repository
	// without branch protection reports every pull request cleanly
	// mergeable, so with no checks nothing at all vouches for the change.
	AllowMergeWithoutChecks bool `json:"allow_merge_without_checks,omitempty" label:"Merge without checks" description:"Let merge_pull_request merge a pull request whose head has no check runs or commit statuses at all. Off by default"`
	// Workflows bounds the Actions tools on top of repos, since a workflow
	// run can deploy with the repository's secrets.
	Workflows []string `json:"workflows,omitempty" description:"Workflow files, by file name such as ci.yml, whose runs rerun_failed_jobs, cancel_workflow_run and dispatch_workflow may start or stop in the repositories listed. Empty allows none"`
}

const (
	defaultBranchPrefix = "marmot/"
	// maxEdits is the manifest's number of edit slots, which is static so
	// its digest is too; tools.max_edits and tools.max_files narrow it per
	// runner. Tool parameters are scalars only, so each edit is three
	// parameters, and ten keeps the schema a model reads small.
	maxEdits            = 10
	defaultMaxEdits     = 10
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
	for _, w := range c.Workflows {
		if !workflowFilePattern.MatchString(w) {
			return fmt.Errorf("tools.workflows: %q is not a workflow file name such as ci.yml", w)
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

// The nested tools section gets no defaults from the SDK, so zero means
// the default here.
func (c *ToolsConfig) branchPrefix() string {
	if c.BranchPrefix == "" {
		return defaultBranchPrefix
	}
	return c.BranchPrefix
}

func (c *ToolsConfig) maxEdits() int {
	if c.MaxEdits == 0 {
		return defaultMaxEdits
	}
	return c.MaxEdits
}

// maxFiles defaults to the edit limit, since one edit never touches more
// than one file.
func (c *ToolsConfig) maxFiles() int {
	if c.MaxFiles == 0 {
		return c.maxEdits()
	}
	return c.MaxFiles
}

func (c *ToolsConfig) maxFileBytes() int64 {
	if c.MaxFileBytes == 0 {
		return defaultMaxFileBytes
	}
	return int64(c.MaxFileBytes)
}

func (c *ToolsConfig) writable(repo string) bool {
	return slices.Contains(c.Repos, repo)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindPullRequest pluginsdk.TargetKind = "github/pullrequest"
	kindComment     pluginsdk.TargetKind = "github/comment"
	kindFile        pluginsdk.TargetKind = "github/file"
	kindRepository  pluginsdk.TargetKind = "github/repository"
	kindIssue       pluginsdk.TargetKind = "github/issue"
	kindReview      pluginsdk.TargetKind = "github/review"
	kindWorkflowRun pluginsdk.TargetKind = "github/workflowrun"
	kindWorkflow    pluginsdk.TargetKind = "github/workflow"
)

// Tool names.
const (
	toolOpenPullRequest    = "open_pull_request"
	toolClosePullRequest   = "close_pull_request"
	toolReopenPullRequest  = "reopen_pull_request"
	toolComment            = "comment_on_pull_request"
	toolDeleteComment      = "delete_comment"
	toolPush               = "push_to_pull_request"
	toolRevertCommit       = "revert_pull_request_commit"
	toolReview             = "review_pull_request"
	toolWithdrawReview     = "withdraw_review"
	toolMerge              = "merge_pull_request"
	toolOpenRevert         = "open_revert_pull_request"
	toolUndoPullRequest    = "undo_pull_request"
	toolOpenIssue          = "open_issue"
	toolCloseIssue         = "close_issue"
	toolReopenIssue        = "reopen_issue"
	toolCommentIssue       = "comment_on_issue"
	toolDeleteIssueComment = "delete_issue_comment"
	toolAddLabel           = "add_label"
	toolRemoveLabel        = "remove_label"
	toolAssignIssue        = "assign_issue"
	toolUnassignIssue      = "unassign_issue"
	toolRerunFailedJobs    = "rerun_failed_jobs"
	toolCancelWorkflowRun  = "cancel_workflow_run"
	toolDispatchWorkflow   = "dispatch_workflow"
)

const (
	// pathChars bounds a path parameter to characters that need no quoting
	// anywhere it is shown; traversal and .git are refused in code.
	pathChars = `[A-Za-z0-9._@+/-]+`
	// refChars is the same for a branch, tag or commit.
	refChars = `[A-Za-z0-9._/-]+`
)

var (
	repoParam = pluginsdk.ToolParam{
		Name: "repo", Description: "Repository name, under the configured owner", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 100, Pattern: `[A-Za-z0-9._-]+`,
	}
	numberParam = pluginsdk.ToolParam{
		Name: "number", Description: "Pull request number", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32,
	}
	issueNumberParam = pluginsdk.ToolParam{
		Name: "number", Description: "Issue number", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32,
	}
	commentIDParam = pluginsdk.ToolParam{
		Name: "comment_id", Description: "Comment id", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<53 - 1,
	}
	shaParam = func(name, description string) pluginsdk.ToolParam {
		return pluginsdk.ToolParam{Name: name, Description: description, Type: pluginsdk.ParamString, Required: true, MaxLength: 40, Pattern: `[0-9a-f]{40}`}
	}
	refParam = pluginsdk.ToolParam{
		Name: "ref", Description: "Branch, tag or commit to read. Defaults to the default branch", Type: pluginsdk.ParamString,
		MaxLength: 255, Pattern: refChars,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes open, close and
// reopen pull requests from the plugin's own branches, push to and revert
// commits on those branches, comment, review, merge when the runner allows
// it, and open and comment on issues. None pushes to a branch the plugin
// did not create, deletes a branch it did not just create, force-pushes or
// touches repository settings. The reads, at the end, return files and pull
// requests and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return append(writeSpecs(), readSpecs()...)
}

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

func writeSpecs() []pluginsdk.ToolSpec {
	// The original tools come first, so their places in the manifest stay
	// where they were.
	return append(append([]pluginsdk.ToolSpec{
		{
			Name:    toolOpenPullRequest,
			Version: 4,
			Title:   "Open a pull request",
			Description: "Creates a branch from the base branch, with a name that starts with tools.branch_prefix, commits text edits to existing files in one commit (up to tools.max_edits, 10 by default), and opens a pull request. Nothing is merged. " +
				"Changes to files that define CI, such as anything under .github or in an action the repository holds, are refused unless tools.allow_ci_changes is on. Undone by closing the pull request, or by proposing a revert once it is merged.",
			Targets: []pluginsdk.TargetKind{kindPullRequest},
			Params: append([]pluginsdk.ToolParam{
				repoParam,
				{Name: "base", Description: "Branch to start from and merge into. Defaults to the default branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars},
				{Name: "branch", Description: "What follows tools.branch_prefix in the name of the new branch. Defaults to one made from the title. Not used with a fingerprint, which names the branch itself", Type: pluginsdk.ParamString, MaxLength: 60, Pattern: `[a-z0-9][a-z0-9._-]*`},
				{Name: "title", Description: "Pull request title, also the commit message", Type: pluginsdk.ParamString, Required: true, MaxLength: 256},
				{Name: "body", Description: "Markdown. One short paragraph saying what this changes and why, then a short list of the changes, then links to the evidence (assets, lineage, runs) the change rests on. No raw query rows. @-mentions, words that close an issue and slash commands in it do nothing, and Marmot adds its own footer", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "draft", Description: "Open the pull request as a draft", Type: pluginsdk.ParamBool},
				{Name: "fingerprint", Description: "Names the finding this change fixes. With it, every request for one finding uses one branch: if that branch already has an open pull request it is returned and nothing changes, and if its pull request was closed or merged the request is refused", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: `^[a-z0-9-]{8,64}$`},
			}, editParams()...),
			Reversibility: pluginsdk.ReversibilityReversible,
			// Nothing reaches the base branch without a person merging it,
			// so it is bounded, though CI may run on the new branch.
			Risk:    pluginsdk.RiskBounded,
			Inverse: toolUndoPullRequest,
		},
		{
			Name:          toolClosePullRequest,
			Version:       1,
			Title:         "Close a pull request",
			Description:   "Closes an open, unmerged pull request from one of the plugin's own branches in the same repository. The branch is kept, so the pull request can be reopened.",
			Targets:       []pluginsdk.TargetKind{kindPullRequest},
			Params:        []pluginsdk.ToolParam{repoParam, numberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolReopenPullRequest,
		},
		{
			// Only here because close_pull_request is reversible, and a
			// reversible tool's inverse must be in the manifest.
			Name:          toolReopenPullRequest,
			Version:       1,
			Title:         "Reopen a pull request",
			Description:   "Reopens a closed, unmerged pull request from one of the plugin's own branches, if the branch still exists.",
			Targets:       []pluginsdk.TargetKind{kindPullRequest},
			Params:        []pluginsdk.ToolParam{repoParam, numberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolClosePullRequest,
		},
		{
			Name:        toolComment,
			Version:     3,
			Title:       "Comment on a pull request",
			Description: "Adds a comment to an open pull request. Undone by deleting the comment, though notifications already sent stay sent.",
			Targets:     []pluginsdk.TargetKind{kindPullRequest},
			Params: []pluginsdk.ToolParam{
				repoParam, numberParam,
				{Name: "body", Description: "Markdown. Short and specific. @-mentions, words that close an issue and slash commands in it do nothing, and Marmot adds its own footer", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
			},
			// Reversible rather than irreversible: delete_comment removes
			// the comment and everything it says, which is the change. The
			// e-mails GitHub sends when it is posted cannot be recalled;
			// the plan warns of that instead of the tier pretending a
			// comment cannot be taken back.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteComment,
		},
		{
			// Only here as comment_on_pull_request's inverse. It deletes
			// nothing but a comment the plugin posted.
			Name:        toolDeleteComment,
			Version:     2,
			Title:       "Delete a comment",
			Description: "Deletes a pull request comment the plugin posted, recognised by the marker it adds to each. Undone by posting the same text again, as a new comment.",
			Targets:     []pluginsdk.TargetKind{kindComment},
			Params: []pluginsdk.ToolParam{
				repoParam,
				{Name: "comment_id", Description: "Comment id", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<53 - 1},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolComment,
		},
	}, pullRequestWriteSpecs()...), slices.Concat(issueWriteSpecs(), issueTriageSpecs(), actionsWriteSpecs())...)
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	engine, err := newToolEngine(rawConfig, req)
	if err != nil {
		return nil, err
	}
	engine.client.patience = answerBackoff
	plan, err := engine.Plan(ctx, req)
	return plan, wireError(unanswered(err))
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	engine, err := newToolEngine(rawConfig, req)
	if err != nil {
		return nil, err
	}
	// A write under way waits a limit out rather than stop half done, and
	// says all there is to say about how it ended.
	write := slices.ContainsFunc(writeSpecs(), func(s pluginsdk.ToolSpec) bool { return s.Name == req.Tool })
	if !write {
		engine.client.patience = answerBackoff
	}
	result, err := engine.Execute(ctx, req)
	if !write {
		err = unanswered(err)
	}
	return result, wireError(err)
}

// unanswered is err in words for whoever asked when GitHub is down or takes
// no more requests, with when to ask again.
func unanswered(err error) error {
	var answer *apiError
	var network net.Error
	switch {
	case errors.As(err, &answer) && answer.Limited:
		return status.Error(codes.ResourceExhausted, "GitHub takes no more requests for now. "+later(answer.RetryAfter))
	case answer != nil && answer.Status >= http.StatusInternalServerError,
		answer == nil && errors.As(err, &network):
		return status.Error(codes.Unavailable, "GitHub did not answer. Try again in a moment.")
	}
	return err
}

func later(wait time.Duration) string {
	switch minutes := int(math.Ceil(wait.Minutes())); {
	case wait <= 0:
		return "Try again in a few minutes."
	case minutes == 1:
		return "Try again in a minute."
	case minutes < 55:
		return fmt.Sprintf("Try again in %d minutes.", minutes)
	}
	return "Try again in an hour."
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a repository or object the runner's
	// config does not let tools touch.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for a pull request or comment the plugin did
	// not make.
	ErrNotOurs = errors.New("not made by this plugin")
	// ErrCIPath refuses an edit to the repository's CI definitions.
	ErrCIPath = errors.New("a CI definition")
	// ErrBadPath refuses a path that could leave the repository's tree or
	// reach into .git.
	ErrBadPath = errors.New("not a plain path inside the repository")
	// ErrNotReady refuses a merge GitHub, the checks or the pull request
	// itself are not ready for.
	ErrNotReady = errors.New("not ready to merge")
)

// wireError gives a refusal the gRPC code that says what to do about it, so
// Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady):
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
