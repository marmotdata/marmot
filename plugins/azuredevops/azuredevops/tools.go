package azuredevops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the credential itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Every list is empty by default, which allows no writes; reads need no entry.
type ToolsConfig struct {
	Repos          []string `json:"repos,omitempty" label:"Repositories" description:"Repositories, as project/repository, that pull request tools may change. Empty allows none; reads need no entry here"`
	Projects       []string `json:"projects,omitempty" label:"Projects for work item tags" description:"Projects, by name, whose work items may be tagged. Empty allows none"`
	Pipelines      []string `json:"pipelines,omitempty" description:"Pipelines, as project/pipeline ID, that may be run and whose runs may be cancelled. Empty allows none"`
	BranchPrefix   string   `json:"branch_prefix,omitempty" description:"Prefix of every branch the plugin creates, ending in a slash. Only pull requests from such a branch can be abandoned or reactivated" default:"marmot/"`
	MaxEdits       int      `json:"max_edits,omitempty" label:"Most edits" description:"Most edits one open_pull_request may make, from 1 to 10" default:"10"`
	MaxFiles       int      `json:"max_files,omitempty" label:"Most files" description:"Most files one open_pull_request may change, from 1 to 10. The same as the most edits when empty"`
	MaxFileBytes   int      `json:"max_file_bytes,omitempty" label:"Largest file, in bytes" description:"Size of the largest file a pull request may edit, up to 1 MiB" default:"524288"`
	AllowCIChanges bool     `json:"allow_ci_changes,omitempty" label:"Allow CI changes" description:"Allow pull requests that change a pipeline's YAML file or a pipeline template. A pull request validation build runs the YAML of the branch, with the pipeline's secrets"`
}

const (
	defaultBranchPrefix = "marmot/"
	// maxEdits is the manifest's number of edit slots, which is static so its digest is too; tools.max_edits and tools.max_files narrow it per runner.
	maxEdits            = 10
	defaultMaxFileBytes = 512 << 10
	maxFileBytesCeiling = 1 << 20
	// maxRunParams is the number of template parameter slots run_pipeline has.
	maxRunParams = 5
)

var (
	branchPrefixPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,29}/$`)
	pipelineRefPattern  = regexp.MustCompile(`^[^/]+/[0-9]{1,10}$`)
)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, r := range c.Repos {
		proj, repo, ok := strings.Cut(r, "/")
		if !ok || !validName(proj) || !validName(repo) {
			return invalid("tools.repos", fmt.Sprintf("%q is not project/repository", r))
		}
	}
	for _, p := range c.Projects {
		if !validName(p) {
			return invalid("tools.projects", fmt.Sprintf("%q is not a project name", p))
		}
	}
	for _, p := range c.Pipelines {
		if !pipelineRefPattern.MatchString(p) || !validName(strings.SplitN(p, "/", 2)[0]) {
			return invalid("tools.pipelines", fmt.Sprintf("%q is not project/pipeline ID", p))
		}
	}
	if c.BranchPrefix != "" && !branchPrefixPattern.MatchString(c.BranchPrefix) {
		return invalid("tools.branch_prefix", fmt.Sprintf("%q must be lower case, at most 31 characters, and end in a slash, such as marmot/", c.BranchPrefix))
	}
	if c.MaxEdits < 0 || c.MaxEdits > maxEdits {
		return invalid("tools.max_edits", fmt.Sprintf("must be between 1 and %d", maxEdits))
	}
	if c.MaxFiles < 0 || c.MaxFiles > maxEdits {
		return invalid("tools.max_files", fmt.Sprintf("must be between 1 and %d", maxEdits))
	}
	if c.MaxFileBytes < 0 || c.MaxFileBytes > maxFileBytesCeiling {
		return invalid("tools.max_file_bytes", fmt.Sprintf("must be between 1 and %d", maxFileBytesCeiling))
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

func (c *ToolsConfig) repoWritable(project, repo string) bool {
	return slices.ContainsFunc(c.Repos, func(r string) bool { return strings.EqualFold(r, project+"/"+repo) })
}

func (c *ToolsConfig) projectWritable(project string) bool {
	return slices.ContainsFunc(c.Projects, func(p string) bool { return strings.EqualFold(p, project) })
}

func (c *ToolsConfig) pipelineWritable(project string, id int) bool {
	return slices.ContainsFunc(c.Pipelines, func(p string) bool { return strings.EqualFold(p, fmt.Sprintf("%s/%d", project, id)) })
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindPullRequest pluginsdk.TargetKind = "azuredevops/pullrequest"
	kindComment     pluginsdk.TargetKind = "azuredevops/comment"
	kindFile        pluginsdk.TargetKind = "azuredevops/file"
	kindWorkItem    pluginsdk.TargetKind = "azuredevops/workitem"
	kindPipeline    pluginsdk.TargetKind = "azuredevops/pipeline"
	kindRun         pluginsdk.TargetKind = "azuredevops/pipelinerun"
)

// Tool names.
const (
	toolOpenPullRequest       = "open_pull_request"
	toolAbandonPullRequest    = "abandon_pull_request"
	toolReactivatePullRequest = "reactivate_pull_request"
	toolComment               = "comment_on_pull_request"
	toolDeleteComment         = "delete_comment"
	toolAddTag                = "add_work_item_tag"
	toolRemoveTag             = "remove_work_item_tag"
	toolRunPipeline           = "run_pipeline"
	toolCancelRun             = "cancel_pipeline_run"
	toolReadFile              = "read_file"
	toolReadPullRequest       = "read_pull_request"
	toolReadWorkItem          = "read_work_item"
	toolGetRun                = "get_pipeline_run"
	toolListRuns              = "list_pipeline_runs"
)

const (
	// pathChars bounds a path parameter to characters that need no quoting anywhere it is shown; traversal and .git are refused in code.
	pathChars = `[A-Za-z0-9._@+/-]+`
	// refChars is the same for a branch or commit.
	refChars = `[A-Za-z0-9._/-]+`
	// nameChars bounds a project or repository name.
	nameChars = `[A-Za-z0-9 ._()\[\]{}$!+=,;'^~@-]+`
	// tagChars bounds a work item tag or pull request label: no semicolon, which separates tags.
	tagChars = `[A-Za-z0-9][A-Za-z0-9 ._:+#-]*`
)

var (
	projectParam = pluginsdk.ToolParam{Name: "project", Description: "Project name", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: nameChars}
	repoParam    = pluginsdk.ToolParam{Name: "repo", Description: "Repository name, in the project", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: nameChars}
	numberParam  = pluginsdk.ToolParam{Name: "number", Description: "Pull request ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32}
	workItemID   = pluginsdk.ToolParam{Name: "id", Description: "Work item ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32}
	pipelineID   = pluginsdk.ToolParam{Name: "pipeline_id", Description: "Pipeline ID, as the pipeline's pipeline_id metadata shows", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32}
	runID        = pluginsdk.ToolParam{Name: "run_id", Description: "Run (build) ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32}
	tagParam     = pluginsdk.ToolParam{Name: "tag", Description: "Tag", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: tagChars}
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
				Name: fmt.Sprintf("old_%d", i), Description: fmt.Sprintf("Text edit %d replaces, which must occur exactly once in the file. It may span lines", i),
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

func runParams() []pluginsdk.ToolParam {
	params := []pluginsdk.ToolParam{
		projectParam, pipelineID,
		{Name: "branch", Description: "Branch to run. Defaults to the pipeline's default branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars},
	}
	for i := 1; i <= maxRunParams; i++ {
		params = append(params,
			pluginsdk.ToolParam{Name: fmt.Sprintf("param_%d_name", i), Description: fmt.Sprintf("Name of template parameter %d, as the pipeline's YAML declares it", i), Type: pluginsdk.ParamString, MaxLength: 100, Pattern: `[A-Za-z_][A-Za-z0-9_]*`},
			pluginsdk.ToolParam{Name: fmt.Sprintf("param_%d_value", i), Description: fmt.Sprintf("Value of template parameter %d: one of its allowed values, true or false for a boolean, a number for a number", i), Type: pluginsdk.ParamString, MaxLength: 256},
		)
	}
	return params
}

// ToolSpecs is the plugin's tool manifest. The writes open, abandon and reactivate pull requests from the plugin's own branches, comment on pull requests, tag work items, run allowed pipelines and cancel their runs. None pushes to a branch the plugin did not create, completes a pull request, changes a pipeline definition or touches project settings. The reads return files, pull requests, work items and pipeline runs.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolOpenPullRequest, Version: 1,
			Title: "Open a pull request",
			Description: "Creates a branch from the base branch, with a name that starts with tools.branch_prefix, commits text edits to existing files in one push (up to tools.max_edits, 10 by default), and opens a pull request. Nothing is completed. " +
				"Changes to pipeline YAML files and templates are refused unless tools.allow_ci_changes is on. Undone by abandoning the pull request.",
			Targets: []pluginsdk.TargetKind{kindPullRequest},
			Params: append([]pluginsdk.ToolParam{
				projectParam, repoParam,
				{Name: "base", Description: "Branch to start from and merge into. Defaults to the default branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars},
				{Name: "branch", Description: "What follows tools.branch_prefix in the name of the new branch. Defaults to one made from the title", Type: pluginsdk.ParamString, MaxLength: 60, Pattern: `[a-z0-9][a-z0-9._-]*`},
				{Name: "title", Description: "Pull request title, also the commit message", Type: pluginsdk.ParamString, Required: true, MaxLength: 256},
				{Name: "body", Description: "Markdown. One short paragraph saying what this changes and why, then a short list of the changes, then links to the evidence the change rests on. Marmot adds its own footer", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "draft", Description: "Open the pull request as a draft", Type: pluginsdk.ParamBool},
				{Name: "fingerprint", Description: "Names the finding this change fixes. With it, every request for one finding uses one branch: if that branch already has an active pull request it is returned and nothing changes, and if its pull request was abandoned or completed the request is refused", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: `^[a-z0-9-]{8,64}$`},
			}, editParams()...),
			Reversibility: pluginsdk.ReversibilityReversible,
			// Nothing reaches the base branch without a person completing it, though a validation build may run on the new branch.
			Risk:    pluginsdk.RiskBounded,
			Inverse: toolAbandonPullRequest,
		},
		{
			Name: toolAbandonPullRequest, Version: 1,
			Title:         "Abandon a pull request",
			Description:   "Abandons an active pull request from one of the plugin's own branches in the same repository. The branch is kept, so the pull request can be reactivated.",
			Targets:       []pluginsdk.TargetKind{kindPullRequest},
			Params:        []pluginsdk.ToolParam{projectParam, repoParam, numberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolReactivatePullRequest,
		},
		{
			// Only here because abandon_pull_request is reversible, and a reversible tool's inverse must be in the manifest.
			Name: toolReactivatePullRequest, Version: 1,
			Title:         "Reactivate a pull request",
			Description:   "Reactivates an abandoned pull request from one of the plugin's own branches.",
			Targets:       []pluginsdk.TargetKind{kindPullRequest},
			Params:        []pluginsdk.ToolParam{projectParam, repoParam, numberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAbandonPullRequest,
		},
		{
			Name: toolComment, Version: 1,
			Title:       "Comment on a pull request",
			Description: "Starts a comment thread on an active pull request. Undone by deleting the comment, though notifications already sent stay sent.",
			Targets:     []pluginsdk.TargetKind{kindPullRequest},
			Params: []pluginsdk.ToolParam{
				projectParam, repoParam, numberParam,
				{Name: "body", Description: "Markdown. Short and specific; Marmot adds its own footer", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteComment,
		},
		{
			Name: toolDeleteComment, Version: 1,
			Title:       "Delete a comment",
			Description: "Deletes a pull request comment the plugin posted, recognised by the marker it adds to each and by its author being the plugin's own identity. Undone by posting the same text again, as a new comment.",
			Targets:     []pluginsdk.TargetKind{kindComment},
			Params: []pluginsdk.ToolParam{
				projectParam, repoParam, numberParam,
				{Name: "thread_id", Description: "Comment thread ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32},
				{Name: "comment_id", Description: "Comment ID in the thread", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolComment,
		},
		{
			Name: toolAddTag, Version: 1,
			Title:         "Tag a work item",
			Description:   "Adds a tag to a work item in a project listed in tools.projects, only if the work item is still at the revision the plan saw. Undone by removing the tag.",
			Targets:       []pluginsdk.TargetKind{kindWorkItem},
			Params:        []pluginsdk.ToolParam{projectParam, workItemID, tagParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRemoveTag,
		},
		{
			Name: toolRemoveTag, Version: 1,
			Title:         "Remove a work item tag",
			Description:   "Removes a tag from a work item in a project listed in tools.projects, only if the work item is still at the revision the plan saw. Undone by adding the tag again.",
			Targets:       []pluginsdk.TargetKind{kindWorkItem},
			Params:        []pluginsdk.ToolParam{projectParam, workItemID, tagParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddTag,
		},
		{
			Name: toolRunPipeline, Version: 1,
			Title: "Run a pipeline",
			Description: "Queues one run of a pipeline listed in tools.pipelines, on a branch, with template parameters checked against the parameters its YAML declares: only declared string, number and boolean parameters, each value of its type and among its allowed values. " +
				"Refused while the pipeline is disabled or paused, or already has a run queued or in progress.",
			Targets: []pluginsdk.TargetKind{kindPipeline},
			Params:  runParams(),
			// One run of a pipeline that runs anyway on every push, and it ends by itself; an allowed pipeline that deploys does what it does on any run.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolCancelRun, Version: 1,
			Title:         "Cancel a pipeline run",
			Description:   "Cancels a queued or in-progress run of a pipeline listed in tools.pipelines. Steps already done stay done, and a cancelled run cannot be resumed.",
			Targets:       []pluginsdk.TargetKind{kindRun},
			Params:        []pluginsdk.ToolParam{projectParam, runID},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolReadFile, Version: 1,
			Title:         "Read a file",
			Description:   "Returns a text file from a repository at a branch or commit, up to 200 KiB.",
			Targets:       []pluginsdk.TargetKind{kindFile},
			Params:        []pluginsdk.ToolParam{projectParam, repoParam, {Name: "path", Description: "Path of the file", Type: pluginsdk.ParamString, Required: true, MaxLength: 512, Pattern: pathChars}, {Name: "ref", Description: "Branch or 40-character commit to read. Defaults to the default branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars}},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolReadPullRequest, Version: 1,
			Title:         "Read a pull request",
			Description:   "Returns a pull request's state, branches, reviewers and votes, labels, description and comment threads.",
			Targets:       []pluginsdk.TargetKind{kindPullRequest},
			Params:        []pluginsdk.ToolParam{projectParam, repoParam, numberParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolReadWorkItem, Version: 1,
			Title:         "Read a work item",
			Description:   "Returns a work item's type, state, title, tags, assignee, area and iteration, and description.",
			Targets:       []pluginsdk.TargetKind{kindWorkItem},
			Params:        []pluginsdk.ToolParam{projectParam, workItemID},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolGetRun, Version: 1,
			Title:         "Read a pipeline run",
			Description:   "Returns a pipeline run's status and result, branch, commit, reason and times, and the failed steps with their errors.",
			Targets:       []pluginsdk.TargetKind{kindRun},
			Params:        []pluginsdk.ToolParam{projectParam, runID},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolListRuns, Version: 1,
			Title:       "List a pipeline's recent runs",
			Description: "Returns a pipeline's most recent runs, newest first, with how each ended.",
			Targets:     []pluginsdk.TargetKind{kindPipeline},
			Params: []pluginsdk.ToolParam{
				projectParam, pipelineID,
				{Name: "branch", Description: "Only runs of this branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars},
				{Name: "limit", Description: "How many runs to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: 50},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errStale is returned when the target changed after it was planned.
	errStale = errors.New("changed since the tool was planned; plan it again")
	// errOutOfScope is returned for a repository, project or pipeline the runner's config does not let tools touch.
	errOutOfScope = errors.New("outside the tools scope")
	// errNotOurs is returned for a pull request or comment the plugin did not make.
	errNotOurs = errors.New("not made by this plugin")
	// errCIPath refuses an edit to a pipeline definition.
	errCIPath = errors.New("a pipeline definition")
	// errBadPath refuses a path that could leave the repository's tree or reach into .git.
	errBadPath = errors.New("not a plain path inside the repository")
	// errRefused is a tool that cannot run against the target as it is, such as cancelling a run that has finished.
	errRefused = errors.New("refused")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope), errors.Is(err, errNotOurs), errors.Is(err, errCIPath):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errBadPath):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusPreconditionFailed:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// engine plans and executes the tools against one organisation.
type engine struct {
	c      *client
	config *Config
}

func (s *Source) newEngine(ctx context.Context, raw pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	if err := config.validateAuth(raw); err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-azuredevops/tools (origin %s)", origin))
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

// PlanTool previews a write without changing anything. Every call it makes is a read.
func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.newEngine(ctx, raw, req.Origin)
	if err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: jsonRaw(p.before), After: jsonRaw(p.after), Diff: p.diff,
		Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// ExecuteTool runs a read, or a write only if its target is still in the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(ctx, raw, req.Origin)
	if err != nil {
		return nil, err
	}
	if out, ok, err := e.read(ctx, req); ok {
		return out, wireError(err)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, wireError(fmt.Errorf("%w: %v", errStale, err))
		}
		return nil, wireError(err)
	}
	if p.precondition != req.Precondition {
		return nil, wireError(fmt.Errorf("%s %w", p.target, errStale))
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, wireError(err)
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: jsonRaw(p.before), After: jsonRaw(afterState), Undo: undo, Warnings: p.warnings,
	}, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolOpenPullRequest:
		return e.openPullRequest(ctx, req)
	case toolAbandonPullRequest:
		return e.setPullRequestStatus(ctx, req, "abandoned")
	case toolReactivatePullRequest:
		return e.setPullRequestStatus(ctx, req, "active")
	case toolComment:
		return e.comment(ctx, req)
	case toolDeleteComment:
		return e.deleteComment(ctx, req)
	case toolAddTag:
		return e.tag(ctx, req, true)
	case toolRemoveTag:
		return e.tag(ctx, req, false)
	case toolRunPipeline:
		return e.runPipeline(ctx, req)
	case toolCancelRun:
		return e.cancelRun(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// jsonRaw encodes a plan's state; nil stays nil.
func jsonRaw(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return data
}

func intParam(req pluginsdk.ToolRequest, name string) int {
	n, _ := req.IntParam(name)
	return int(n)
}
