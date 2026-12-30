package gitlab

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what
// the token itself may do. It is the runner's own config, so a caller
// choosing a tool cannot widen it.
type ToolsConfig struct {
	Projects []string `json:"projects,omitempty" description:"Projects, by full path such as acme/data/pipelines, that tools may change. Empty allows none; reads need no entry here"`
	// PipelineRefs bounds the pipeline tools on top of projects, since a
	// pipeline can deploy with the project's CI/CD variables.
	PipelineRefs []string `json:"pipeline_refs,omitempty" label:"Pipeline branches and tags" description:"Branches or tags, such as main, on which trigger_pipeline may start a pipeline and whose pipelines cancel_pipeline may cancel, in the projects listed. Empty allows none"`
	// PipelineVariables bounds the variables trigger_pipeline may set,
	// since a pipeline variable overrides the CI/CD variable of that name.
	PipelineVariables []string `json:"pipeline_variables,omitempty" label:"Pipeline variables" description:"Names of the CI/CD variables trigger_pipeline may set, such as DEPLOY_ENV. Empty allows none"`

	BranchPrefix   string `json:"branch_prefix,omitempty" description:"Prefix of every branch the plugin creates, ending in a slash. Only merge requests from such a branch can be undone" default:"marmot/"`
	MaxEdits       int    `json:"max_edits,omitempty" label:"Most edits" description:"Most edits one open_merge_request may make, from 1 to 10" default:"10"`
	MaxFiles       int    `json:"max_files,omitempty" label:"Most files" description:"Most files one open_merge_request may change, from 1 to 10. The same as the most edits when empty"`
	MaxFileBytes   int    `json:"max_file_bytes,omitempty" label:"Largest file, in bytes" description:"Size of the largest file a merge request may edit, up to 1 MiB" default:"524288"`
	AllowCIChanges bool   `json:"allow_ci_changes,omitempty" label:"Allow CI changes" description:"Allow merge requests that change .gitlab-ci.yml, the files it includes or files under .gitlab. A pipeline on the new branch runs such a change before anyone reviews it, with the project's CI/CD variables"`
}

var refPattern = regexp.MustCompile(`^` + refChars + `$`)

var variableNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,254}$`)

func (c *ToolsConfig) validate() error {
	for _, p := range c.Projects {
		if !validPath(p) {
			return fmt.Errorf("tools.projects: %q is not a GitLab project path", p)
		}
	}
	for _, r := range c.PipelineRefs {
		if err := checkRef(r); err != nil {
			return fmt.Errorf("tools.pipeline_refs: %w", err)
		}
	}
	for _, v := range c.PipelineVariables {
		if !variableNamePattern.MatchString(v) {
			return fmt.Errorf("tools.pipeline_variables: %q is not a CI/CD variable name", v)
		}
	}
	if c.BranchPrefix != "" && (!branchPrefixPattern.MatchString(c.BranchPrefix) || checkRef(c.BranchPrefix+"x") != nil) {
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
func (c *ToolsConfig) branchPrefix() string { return cmp.Or(c.BranchPrefix, defaultBranchPrefix) }

func (c *ToolsConfig) maxEdits() int { return cmp.Or(c.MaxEdits, maxEdits) }

func (c *ToolsConfig) maxFiles() int { return cmp.Or(c.MaxFiles, c.maxEdits()) }

func (c *ToolsConfig) maxFileBytes() int64 { return int64(cmp.Or(c.MaxFileBytes, defaultMaxFileBytes)) }

func (c *ToolsConfig) writable(project string) bool {
	return slices.ContainsFunc(c.Projects, func(p string) bool { return strings.EqualFold(p, project) })
}

// validPath reports whether p is a GitLab group or project path that
// cannot climb out of the API path it is put in.
func validPath(p string) bool {
	return len(p) <= 255 && pathPattern.MatchString(p) && !slices.Contains(strings.Split(p, "/"), "..")
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindIssue        pluginsdk.TargetKind = "gitlab/issue"
	kindMergeRequest pluginsdk.TargetKind = "gitlab/mergerequest"
	kindPipeline     pluginsdk.TargetKind = "gitlab/pipeline"
	kindFile         pluginsdk.TargetKind = "gitlab/file"
	kindProject      pluginsdk.TargetKind = "gitlab/project"
)

// Tool names, as the GitHub plugin names the same tools.
const (
	toolOpenIssue      = "open_issue"
	toolCloseIssue     = "close_issue"
	toolReopenIssue    = "reopen_issue"
	toolCommentIssue   = "comment_on_issue"
	toolCommentMR      = "comment_on_merge_request"
	toolTriggerPipe    = "trigger_pipeline"
	toolCancelPipeline = "cancel_pipeline"
	toolGetPipeline    = "get_pipeline"
	toolReadFile       = "read_file"
	toolListFiles      = "list_files"
	toolOpenMR         = "open_merge_request"
	toolReadMR         = "read_merge_request"
	toolUndoMR         = "undo_merge_request"
)

const (
	// refChars bounds a branch or tag to characters that need no quoting
	// anywhere it is shown; checkRef refuses the rest of what git does.
	refChars = `[A-Za-z0-9._/-]+`
	// pathChars is the same for a file path; traversal and .git are refused in code.
	pathChars = `[A-Za-z0-9._@+/-]+`
	// receiptHexLen is the length of an issue receipt.
	receiptHexLen = 32
	// maxTitle caps a name read from GitLab in a tool's output.
	maxTitle = 256
)

var (
	projectParam = pluginsdk.ToolParam{
		Name: "project", Description: "Full path of the project, such as acme/data/pipelines", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 255, Pattern: `[A-Za-z0-9_.][A-Za-z0-9_./-]*`,
	}
	issueIIDParam = pluginsdk.ToolParam{
		Name: "iid", Description: "Issue number within the project, the number after /-/issues/ in its URL", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32,
	}
	mrIIDParam = pluginsdk.ToolParam{
		Name: "iid", Description: "Merge request number within the project, the number after /-/merge_requests/ in its URL", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32,
	}
	pipelineIDParam = pluginsdk.ToolParam{
		Name: "pipeline_id", Description: "ID of the pipeline, the number after /-/pipelines/ in its URL", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<53 - 1,
	}
	receiptParam = pluginsdk.ToolParam{
		Name: "receipt", Description: "The receipt open_issue returned with the issue in its undo. Only issues the tools opened have one", Type: pluginsdk.ParamString,
		Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`,
	}
	bodyParam = pluginsdk.ToolParam{
		Name: "body", Description: "Markdown. Short and specific. @-mentions in it never notify anyone, and Marmot adds a footer naming the task run", Type: pluginsdk.ParamString,
		Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes open issues and
// close or reopen only the ones they opened, comment on issues and merge
// requests, and start and cancel pipelines on the refs the runner allows.
// None touches settings or anyone else's issue, and code changes only on
// branches the merge request tools create and never merge.
func ToolSpecs() []pluginsdk.ToolSpec {
	return slices.Concat(issueAndPipelineSpecs(), mergeRequestWriteSpecs(), repositoryReadSpecs())
}

func issueAndPipelineSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolOpenIssue,
			Version: 1,
			Title:   "Open an issue",
			Description: "Opens an issue, with a footer naming the task run. @-mentions in the title and description never notify anyone. Each request is opened once: with a fingerprint, every request for that finding names one issue, so an open one is returned and nothing changes, and a closed one refuses the request. " +
				"Undone by closing the issue, which only an issue the tools opened can be.",
			Targets: []pluginsdk.TargetKind{kindIssue},
			Params: []pluginsdk.ToolParam{
				projectParam,
				{Name: "title", Description: "Issue title", Type: pluginsdk.ParamString, Required: true, MaxLength: 255},
				{Name: "description", Description: "Markdown. One short paragraph saying what is wrong and why it matters, then links to the evidence (assets, lineage, runs). No raw query rows. Marmot adds its own footer", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "fingerprint", Description: "Names the finding this issue reports. With it, every request for one finding uses one issue: if it is open it is returned and nothing changes, and if it was closed the request is refused", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: `^[a-z0-9-]{8,64}$`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCloseIssue,
		},
		{
			Name:          toolCloseIssue,
			Version:       1,
			Title:         "Close an issue",
			Description:   "Closes an open issue the tools opened, proven by the receipt open_issue returned. Undone by reopening it.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{projectParam, issueIIDParam, receiptParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolReopenIssue,
		},
		{
			// Only here because close_issue is reversible.
			Name:          toolReopenIssue,
			Version:       1,
			Title:         "Reopen an issue",
			Description:   "Reopens a closed issue the tools opened, proven by the receipt open_issue returned. Undone by closing it.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{projectParam, issueIIDParam, receiptParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolCloseIssue,
		},
		{
			Name:          toolCommentIssue,
			Version:       1,
			Title:         "Comment on an issue",
			Description:   "Adds a comment to an open issue whose discussion is not locked, with a footer naming the task run. @-mentions in it never notify anyone. Cannot be undone by the plugin: everyone following the issue may be notified.",
			Targets:       []pluginsdk.TargetKind{kindIssue},
			Params:        []pluginsdk.ToolParam{projectParam, issueIIDParam, bodyParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolCommentMR,
			Version:       1,
			Title:         "Comment on a merge request",
			Description:   "Adds a comment to an open merge request whose discussion is not locked, with a footer naming the task run. @-mentions in it never notify anyone. Cannot be undone by the plugin: everyone following the merge request may be notified.",
			Targets:       []pluginsdk.TargetKind{kindMergeRequest},
			Params:        []pluginsdk.ToolParam{projectParam, mrIIDParam, bodyParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:    toolTriggerPipe,
			Version: 1,
			Title:   "Start a pipeline",
			Description: "Starts a pipeline on a branch or tag tools.pipeline_refs lists, setting only the CI/CD variables tools.pipeline_variables lists. " +
				"The pipeline runs with the project's CI/CD variables, so whatever it deploys cannot be undone.",
			Targets: []pluginsdk.TargetKind{kindPipeline},
			Params: []pluginsdk.ToolParam{
				projectParam,
				{Name: "ref", Description: "Branch or tag to run the pipeline on, such as main", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: refChars},
				{Name: "variables", Description: `Variables as a JSON object of strings, numbers and booleans, such as {"DEPLOY_ENV": "staging"}. Defaults to none`, Type: pluginsdk.ParamString, MaxLength: maxVariablesJSON},
			},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:    toolCancelPipeline,
			Version: 1,
			Title:   "Cancel a pipeline",
			Description: "Cancels a pipeline that has not finished, on a branch or tag tools.pipeline_refs lists. " +
				"A cancelled pipeline cannot be resumed, and jobs already done stay done; retrying it runs its jobs again.",
			Targets:       []pluginsdk.TargetKind{kindPipeline},
			Params:        []pluginsdk.ToolParam{projectParam, pipelineIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolGetPipeline,
			Version:     1,
			Title:       "Read a pipeline",
			Description: "Returns one pipeline with its jobs, at most 50, each with its stage, status and failure reason. Logs are not read. Pipeline and job names come from the CI file and commit messages, so they are marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindPipeline},
			Params:      []pluginsdk.ToolParam{projectParam, pipelineIDParam},
			// Read only: it never retries or cancels anything.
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
	// ErrOutOfScope is returned for a project, ref or variable the
	// runner's config does not let tools touch.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for an issue the tools did not open.
	ErrNotOurs = errors.New("not opened by this plugin")
	// ErrNotFound is returned for an issue or project GitLab does not return and for one that only some may see alike.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in GitLab, the connection may lack a permission: it needs a token with api, or read_api to read, and in a private project a role that may read it. Marmot also leaves out what only some people may see")
	// ErrCIPath refuses an edit to the project's CI definitions.
	ErrCIPath = errors.New("a CI definition")
	// ErrBadPath refuses a path that could leave the repository's tree or
	// reach into .git.
	ErrBadPath = errors.New("not a plain path inside the repository")
)

// wireError gives a refusal the gRPC code that says what to do about it,
// so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs), errors.Is(err, ErrCIPath):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, ErrBadPath):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == http.StatusForbidden && strings.Contains(ae.Message, "insufficient_scope") {
		return status.Error(codes.PermissionDenied, err.Error()+": changes need a token with the api scope")
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusUnprocessableEntity, http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// engine plans and executes the plugin's tools against one instance.
type engine struct {
	client *client
	config *Config
	host   string
	// receiptKey signs the receipts open_issue returns: the connection when
	// there is one, which outlives the access tokens GitLab rotates, else
	// the token.
	receiptKey string
}

func newEngine(rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, instance, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(instance, token)
	// The SDK has already refused an origin that is not printable ASCII
	// without spaces, so it cannot split the header.
	c.userAgent = fmt.Sprintf("marmot-plugin-gitlab/tools (origin %s)", origin)
	key := config.Connection
	if key == "" {
		key = token
	}
	return &engine{client: c, config: config, host: instance.Host, receiptKey: key}, nil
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
		Target: p.target, TargetKind: p.kind, Summary: p.summary, Before: before, After: after,
		Diff: p.diff, Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the
// state its plan saw. GitLab has no conditional write for these calls, so
// the check is a fresh read just before the write.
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
		Target: p.target, TargetKind: p.kind, Summary: p.summary, Before: before, After: after, Undo: undo, Warnings: p.warnings,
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

// inDiscovery reports whether discovery would include the project: any
// project when no groups or projects are configured, else one it names or
// one under a group it names.
func (c *Config) inDiscovery(path string) bool {
	if len(c.Groups) == 0 && len(c.Projects) == 0 {
		return true
	}
	if slices.ContainsFunc(c.Projects, func(p string) bool { return strings.EqualFold(p, path) }) {
		return true
	}
	lower := strings.ToLower(path)
	return slices.ContainsFunc(c.Groups, func(g string) bool {
		rest, ok := strings.CutPrefix(lower, strings.ToLower(g)+"/")
		return ok && rest != "" && (c.IncludeSubgroups || !strings.Contains(rest, "/"))
	})
}

// toolProject reads the project a tool names, after checking it is one
// discovery includes and, for a write, one tools.projects allows. Both are
// refused before anything is read.
func (e *engine) toolProject(ctx context.Context, path string, write bool) (*project, error) {
	if !validPath(path) {
		return nil, fmt.Errorf("%q is not a GitLab project path", path)
	}
	if write && !e.config.Tools.writable(path) {
		return nil, fmt.Errorf("project %s is %w: allow it in tools.projects", path, ErrOutOfScope)
	}
	if !e.config.inDiscovery(path) {
		return nil, fmt.Errorf("project %s is %w: discovery does not include it", path, ErrOutOfScope)
	}
	var p project
	if err := e.client.do(ctx, http.MethodGet, "/projects/"+escapeID(path), nil, nil, &p); err != nil {
		return nil, fmt.Errorf("reading project %s: %w", path, err)
	}
	// GitLab follows a moved project's old path, and takes a number as an ID.
	if !strings.EqualFold(p.PathWithNamespace, path) {
		return nil, fmt.Errorf("project %s is %w: GitLab answers with another project", path, ErrOutOfScope)
	}
	if write && p.Archived {
		return nil, fmt.Errorf("project %s is archived and read-only", p.PathWithNamespace)
	}
	return &p, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	p, err := e.toolProject(ctx, req.StringParam("project"), true)
	if err != nil {
		return nil, err
	}
	switch req.Tool {
	case toolOpenIssue:
		return e.openIssue(ctx, p, req)
	case toolCloseIssue:
		return e.setIssueState(ctx, p, req, "closed")
	case toolReopenIssue:
		return e.setIssueState(ctx, p, req, "opened")
	case toolCommentIssue:
		return e.commentOnIssue(ctx, p, req)
	case toolCommentMR:
		return e.commentOnMergeRequest(ctx, p, req)
	case toolTriggerPipe:
		return e.triggerPipeline(ctx, p, req)
	case toolCancelPipeline:
		return e.cancelPipeline(ctx, p, req)
	case toolOpenMR:
		return e.openMergeRequest(ctx, p, req)
	case toolUndoMR:
		return e.undoMergeRequest(ctx, p, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	p, err := e.toolProject(ctx, req.StringParam("project"), false)
	if refused(err) {
		return nil, fmt.Errorf("project %s: %w", req.StringParam("project"), ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	if err := e.readable(ctx, p, req.Tool); err != nil {
		return nil, err
	}
	var (
		target  string
		kind    pluginsdk.TargetKind
		summary string
		out     any
	)
	switch req.Tool {
	case toolGetPipeline:
		var d *pipelineDetail
		if d, err = e.getPipelineDetail(ctx, p, req); err == nil {
			target, kind, out = fmt.Sprintf("%s pipeline %d", p.PathWithNamespace, d.ID), kindPipeline, d
			summary = fmt.Sprintf("Pipeline %d of %s: %s", d.ID, p.PathWithNamespace, d.Status)
		}
	case toolReadFile:
		var f *fileRead
		if f, err = e.readFile(ctx, p, req); err == nil {
			target, kind, out = p.PathWithNamespace+"/"+f.Path+"@"+f.Ref, kindFile, f
			summary = fmt.Sprintf("%d of %d bytes of %s", len(f.Content), f.Size, target)
			if f.Binary {
				summary = fmt.Sprintf("%s is binary; its %d bytes are not returned", target, f.Size)
			}
		}
	case toolListFiles:
		var l *fileList
		if l, err = e.listFiles(ctx, p, req); err == nil {
			target, kind, out = p.PathWithNamespace+"@"+l.Ref, kindProject, l
			summary = fmt.Sprintf("%d files under %q in %s", len(l.Files), l.Path, target)
		}
	case toolReadMR:
		var d *mergeRequestDetail
		if d, err = e.readMergeRequest(ctx, p, req); err == nil {
			target, kind, out = fmt.Sprintf("%s!%d", p.PathWithNamespace, d.IID), kindMergeRequest, d
			summary = fmt.Sprintf("%s, %s, %d files, pipeline %s", target, d.State, len(d.Files), d.PipelineStatus)
		}
	default:
		err = fmt.Errorf("unknown tool %q", req.Tool)
	}
	if err != nil {
		return nil, err
	}
	data, err := encode(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: data, Untrusted: true}, nil
}

// receipt proves an issue was opened by open_issue with this connection or
// token: an HMAC keyed by it, over the instance, project ID and issue
// number. Nothing without the key can make one, so close_issue cannot be
// pointed at anyone else's issue. A changed key makes older receipts
// unusable, which only means an old issue must be closed by hand.
func receipt(key, host string, projectID, iid int64) string {
	k := hmac.New(sha256.New, []byte(key))
	k.Write([]byte("marmot-plugin-gitlab issue receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	fmt.Fprintf(m, "%s\x00%d\x00%d", host, projectID, iid)
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

const (
	// commentMarker is appended, hidden, to everything the plugin posts.
	commentMarker = "<!-- created-by: marmot -->"
	// footerRule starts the footer the plugin appends to what it writes.
	footerRule = "\n\n---\n"
)

// runIDPattern is the part of a task run origin the footer shows: nothing
// that could end a markdown link or start another.
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// footer is appended to everything the plugin writes for people to read.
// It names the task run the request came from and links it when Marmot's
// root is known. It never shows the identity or anything else a person or
// the agent chose, so none of it can reach the markdown.
func footer(root, origin string) string {
	text := "Posted by Marmot"
	if root != "" {
		text = "Posted by [Marmot](" + root + ")"
	}
	if run := strings.TrimPrefix(origin, pluginsdk.TaskRunOrigin); runIDPattern.MatchString(run) {
		if root != "" {
			text += " for [task run " + run + "](" + root + "/tasks/runs/" + run + ")"
		} else {
			text += " for task run " + run
		}
	}
	return footerRule + "<sub>" + text + "</sub>\n" + commentMarker
}

var (
	// quickAction is a line GitLab could read as a command, such as /merge in a comment or /tag in a commit message.
	quickAction = regexp.MustCompile(`(?m)^([\s>*+-]*/)`)
	// skipCI is what makes GitLab skip the pipelines of a commit.
	skipCI = regexp.MustCompile(`(?i)\[(ci[ _-]skip|skip[ _-]ci)`)
	// closing is a word that closes the issue named after it once the text is merged, in GitLab or in a linked Jira.
	closing = regexp.MustCompile(`(?i)\b((?:clos(?:e[sd]?|ing)|fix(?:e[sd]|ing)?|resolv(?:e[sd]?|ing)|implement(?:s|ed|ing)?):?\s+)((?:issues?\s+)?(?:\S*#[0-9]|https?://|\[|(?-i:[A-Z][A-Z0-9_]+-[0-9])))`)
)

// inert keeps what the plugin posts from doing anything: a word joiner,
// which cannot be seen, breaks every @-mention, so nobody is notified,
// every quick action, so /merge does not merge, every request to skip CI
// and every "Closes #1", so merging closes no issue.
func inert(s string) string {
	s = strings.ReplaceAll(s, "@", "@\u2060")
	s = quickAction.ReplaceAllString(s, "${1}\u2060")
	s = closing.ReplaceAllString(s, "${1}\u2060${2}")
	return skipCI.ReplaceAllString(s, "[\u2060$1")
}

// hostPattern is a DNS name or address, with an optional port: nothing
// that could end a markdown link or start another.
var hostPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?(?::[0-9]{1,5})?$`)

// publicRoot returns raw as https://<host> when it is an https URL with a
// host and nothing else. Anything else returns "", so a bad value is never
// shown.
func publicRoot(raw string) string {
	if strings.ContainsAny(raw, "?#@\\ \t\r\n") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || !hostPattern.MatchString(u.Host) {
		return ""
	}
	return "https://" + u.Host
}

func (c *Config) marmotRoot() string {
	return publicRoot(c.MarmotURL)
}

// checkRef refuses a branch or tag name git would refuse, or one that
// could be read as an option or climb a path.
func checkRef(ref string) error {
	if ref == "" || len(ref) > 255 || !refPattern.MatchString(ref) ||
		strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") ||
		strings.HasSuffix(ref, ".lock") || strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") || strings.Contains(ref, "//") {
		return fmt.Errorf("%q is not a branch or tag name", ref)
	}
	return nil
}
