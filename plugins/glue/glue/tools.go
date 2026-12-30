package glue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/service/glue"
	"github.com/aws/aws-sdk-go-v2/service/glue/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools start and stop runs of Glue jobs and crawls of Glue crawlers, and read one job run. Writes reach only the jobs and crawlers the runner's tools config names, through one fixed Glue call each: none creates, edits or deletes a job, crawler or table, and none reads a connection, so no connection password is ever fetched.

// ToolsConfig bounds what the write tools may change, on top of what the AWS principal may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Jobs     []string `json:"jobs,omitempty" label:"Jobs" description:"Glue jobs whose runs tools may start and stop, by name or glob pattern such as load_*. Empty allows none; reads need no entry here"`
	Crawlers []string `json:"crawlers,omitempty" label:"Crawlers" description:"Glue crawlers tools may start and stop, by name or glob pattern. Empty allows none"`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for key, list := range map[string][]string{"tools.jobs": c.Jobs, "tools.crawlers": c.Crawlers} {
		for _, e := range list {
			if strings.TrimSpace(e) == "" {
				return fmt.Errorf("%s: an entry is empty", key)
			}
			if _, err := path.Match(e, ""); err != nil {
				return fmt.Errorf("%s: %q is not a name or glob pattern: %w", key, e, err)
			}
		}
	}
	return nil
}

// allowed reports whether a name matches an entry of the allow-list.
func allowed(list []string, name string) bool {
	for _, e := range list {
		if ok, _ := path.Match(e, name); ok {
			return true
		}
	}
	return false
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindJob     pluginsdk.TargetKind = "glue/job"
	kindJobRun  pluginsdk.TargetKind = "glue/jobrun"
	kindCrawler pluginsdk.TargetKind = "glue/crawler"
)

// Tool names.
const (
	toolGetJobRun    = "get_job_run"
	toolStartJobRun  = "start_job_run"
	toolStopJobRun   = "stop_job_run"
	toolStartCrawler = "start_crawler"
	toolStopCrawler  = "stop_crawler"
)

const (
	// maxArgumentsLength bounds the arguments a run is started with.
	maxArgumentsLength = 16 << 10
	// maxArgumentValue bounds one argument's value.
	maxArgumentValue = 4096
	// maxErrorMessage caps the error message a read returns, which carries text from the job's script and the systems it reached.
	maxErrorMessage = 2048
	// runsPerCheck is how many of a job's newest runs a plan reads to count the ones still going.
	runsPerCheck = 200
)

var (
	// A Glue name is a single line; the SDK refuses control characters, and these keep surrounding spaces out.
	jobNameParam = pluginsdk.ToolParam{
		Name: "job_name", Description: "Name of the Glue job, as the Job asset's name shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 255, Pattern: `\S(?:.*\S)?`,
	}
	runIDParam = pluginsdk.ToolParam{
		Name: "run_id", Description: "ID of the job run, such as jr_ followed by 64 hex digits, as start_job_run or the Glue console shows it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 80, Pattern: `jr_[0-9a-f]{64}(?:_attempt_[0-9]{1,3})?`,
	}
	crawlerNameParam = pluginsdk.ToolParam{
		Name: "crawler_name", Description: "Name of the Glue crawler, as the Crawler asset's name shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 255, Pattern: `\S(?:.*\S)?`,
	}

	argumentKey = regexp.MustCompile(`^--[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

	// codeArguments are the Glue special parameters that change which code a run loads or how its engine is set up. Overriding one would let a caller run code the job's owner never chose, so start_job_run refuses them even when the job sets them by default.
	codeArguments = []string{
		"--scriptlocation", "--extra-py-files", "--extra-jars", "--extra-files", "--additional-python-modules",
		"--python-modules-installer-option", "--user-jars-first", "--conf", "--job-language", "--class-name",
		"--customer-driver-env-vars", "--customer-executor-env-vars", "--s3-py-modules", "--pip-install",
		"--datalake-formats",
	}

	activeRunStates = []types.JobRunState{types.JobRunStateStarting, types.JobRunStateRunning, types.JobRunStateStopping, types.JobRunStateWaiting}
	stoppableStates = []types.JobRunState{types.JobRunStateStarting, types.JobRunStateRunning, types.JobRunStateWaiting}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolStartJobRun, Version: 1,
			Title:       "Start a job run",
			Description: "Starts a run of a Glue job with the job's own settings. Arguments override only the arguments the job declares by default, and never those that change which code the run loads. Refused while the job already has as many runs going as it allows, or if the job changed after the plan.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{
				jobNameParam,
				{Name: "arguments", Description: "Arguments for this run as a JSON object of argument name to string value, such as {\"--run_date\": \"2026-12-01\"}. Each name must be one the job declares in its default arguments. Leave it out to use the job's defaults", Type: pluginsdk.ParamString, MaxLength: maxArgumentsLength},
			},
			// A run reads and writes whatever the job's script touches and is billed by the DPU hour. Stopping it halts it but takes back neither its writes nor its cost.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolStopJobRun, Version: 1,
			Title:       "Stop a job run",
			Description: "Stops a Glue job run that is starting, running or waiting. What the run already wrote stays, and a stopped run cannot be resumed, only started again from the beginning.",
			Targets:     []pluginsdk.TargetKind{kindJobRun},
			Params:      []pluginsdk.ToolParam{jobNameParam, runIDParam},
			// The run's partial work is lost and starting again costs a whole run.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolStartCrawler, Version: 1,
			Title:       "Start a crawler",
			Description: "Starts a crawl of a Glue crawler that is ready, with the targets and schema change policy it already has. The crawl adds, changes or, under a delete policy, removes tables in the crawler's database. The plan names the policy.",
			Targets:     []pluginsdk.TargetKind{kindCrawler},
			Params:      []pluginsdk.ToolParam{crawlerNameParam},
			// Stopping a crawl does not put back the tables it already changed.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name: toolStopCrawler, Version: 1,
			Title:       "Stop a crawler",
			Description: "Stops the crawl a Glue crawler is running. Tables the crawl already wrote stay, and the crawler returns to ready and crawls again on its schedule.",
			Targets:     []pluginsdk.TargetKind{kindCrawler},
			Params:      []pluginsdk.ToolParam{crawlerNameParam},
			// The crawler goes back to ready by itself and its next crawl covers what this one missed.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolGetJobRun, Version: 1,
			Title:         "Read a job run",
			Description:   "Returns one Glue job run: its state, attempt, start and end times, duration, capacity, what triggered it and, for a run that failed, the error message Glue recorded. Only the names of the run's arguments are returned, never their values.",
			Targets:       []pluginsdk.TargetKind{kindJobRun},
			Params:        []pluginsdk.ToolParam{jobNameParam, runIDParam},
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
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

var (
	// errRefused is a tool that cannot run against the target as it is, such as stopping a run that already ended.
	errRefused = errors.New("refused")
	// errStale is returned when the target moved on since its tool was planned.
	errStale = errors.New("the target changed since the plan; plan the tool again")
	// errOutOfScope is a job or crawler the runner's tools config does not allow.
	errOutOfScope = errors.New("outside the tools scope")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

// toolEnv is what a tool call needs: a client stamped with the run that asked, and the config for naming and the allow-lists.
type toolEnv struct {
	c      *glue.Client
	config *Config
}

func (s *Source) toolEnv(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*toolEnv, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	c, err := newClient(ctx, config, stampOrigin(origin))
	if err != nil {
		return nil, err
	}
	return &toolEnv{c: c, config: config}, nil
}

var stampUnsafe = regexp.MustCompile(`[^A-Za-z0-9_.:-]+`)

// stampOrigin adds the task run that asked to the user agent of every call, which CloudTrail records, so a run started or stopped from Marmot can be traced back to it.
func stampOrigin(origin string) func(*glue.Options) {
	value := stampUnsafe.ReplaceAllString(origin, "-")
	return func(o *glue.Options) {
		if value != "" {
			o.APIOptions = append(o.APIOptions, awsmiddleware.AddUserAgentKeyValue("marmot-origin", value))
		}
	}
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	env, err := s.toolEnv(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	p, err := env.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	env, err := s.toolEnv(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	result, err := env.execute(ctx, req)
	return result, wireError(err)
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
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "EntityNotFoundException":
			return status.Error(codes.NotFound, err.Error())
		case "AccessDeniedException", "AccessDenied", "UnauthorizedOperation":
			return status.Error(codes.PermissionDenied, err.Error())
		case "ConcurrentRunsExceededException", "CrawlerRunningException", "CrawlerNotRunningException", "CrawlerStoppingException", "IllegalWorkflowStateException":
			return status.Error(codes.FailedPrecondition, err.Error())
		case "InvalidInputException":
			return status.Error(codes.InvalidArgument, err.Error())
		}
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw, as a digest of the fields the tool depends on.
func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

func (e *toolEnv) jobTarget(job string) string { return e.config.AssetMRN("Job", "Glue", job) }

func (e *toolEnv) crawlerTarget(crawler string) string {
	return e.config.AssetMRN("Crawler", "Glue", crawler)
}

func runTarget(job, runID string) string { return "jobrun/" + job + "/" + runID }

func (e *toolEnv) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolStartJobRun:
		return e.planStartJobRun(ctx, req)
	case toolStopJobRun:
		return e.planStopJobRun(ctx, req)
	case toolStartCrawler, toolStopCrawler:
		return e.planCrawler(ctx, req)
	}
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

func (e *toolEnv) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolGetJobRun {
		return e.readJobRun(ctx, req.StringParam("job_name"), req.StringParam("run_id"))
	}
	// A write: plan again against the target as it is now, and refuse if that is not the state the caller approved.
	p, err := e.plan(ctx, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Glue tool")
	return p.apply(ctx)
}

// parseArguments reads a run's arguments and checks them against the job: every name must be one the job declares in its default arguments, may not be one the job marks as not overridable, and may not change which code the run loads. The values are the caller's own and are never compared with the job's defaults, which may hold secrets.
func parseArguments(text string, job *types.Job) (map[string]string, error) {
	args := map[string]string{}
	if strings.TrimSpace(text) == "" {
		return args, nil
	}
	dec := json.NewDecoder(strings.NewReader(text))
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, refuse("arguments must be a JSON object of argument name to string value")
	}
	if dec.More() {
		return nil, refuse("arguments must be one JSON object")
	}
	declared := make([]string, 0, len(job.DefaultArguments))
	for name := range job.DefaultArguments {
		declared = append(declared, name)
	}
	sort.Strings(declared)
	names := make([]string, 0, len(obj))
	for name := range obj {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !argumentKey.MatchString(name) {
			return nil, refuse("argument %q must be -- followed by letters, digits, dots, hyphens or underscores", name)
		}
		if slices.Contains(codeArguments, strings.ToLower(name)) {
			return nil, refuse("argument %s changes which code the run loads, so tools may not set it", name)
		}
		if _, ok := job.NonOverridableArguments[name]; ok {
			return nil, refuse("argument %s is one the job does not let a run override", name)
		}
		if _, ok := job.DefaultArguments[name]; !ok {
			if len(declared) == 0 {
				return nil, refuse("argument %s is not one the job declares, and the job declares no default arguments", name)
			}
			return nil, refuse("argument %s is not one the job declares (%s)", name, strings.Join(declared, ", "))
		}
		value, ok := obj[name].(string)
		if !ok {
			return nil, refuse("argument %s must be a string", name)
		}
		if len(value) > maxArgumentValue {
			return nil, refuse("argument %s is longer than %d bytes", name, maxArgumentValue)
		}
		args[name] = value
	}
	return args, nil
}

func (e *toolEnv) planStartJobRun(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name := req.StringParam("job_name")
	if !allowed(e.config.Tools.Jobs, name) {
		return nil, fmt.Errorf("Glue job %s is %w: add it to tools.jobs", name, errOutOfScope)
	}
	out, err := e.c.GetJob(ctx, &glue.GetJobInput{JobName: aws.String(name)})
	if err != nil {
		return nil, fmt.Errorf("reading Glue job %s: %w", name, err)
	}
	job := out.Job
	if job == nil {
		return nil, refuse("Glue job %s returned no definition", name)
	}
	args, err := parseArguments(req.StringParam("arguments"), job)
	if err != nil {
		return nil, err
	}
	active, err := e.activeRuns(ctx, name)
	if err != nil {
		return nil, err
	}
	limit := int32(1)
	if job.ExecutionProperty != nil && job.ExecutionProperty.MaxConcurrentRuns > 0 {
		limit = job.ExecutionProperty.MaxConcurrentRuns
	}
	queued := aws.ToBool(job.JobRunQueuingEnabled)
	var warnings []string
	if len(active) >= int(limit) {
		if !queued {
			return nil, refuse("Glue job %s already has %d of its %d concurrent runs going (%s)", name, len(active), limit, strings.Join(active, ", "))
		}
		warnings = append(warnings, fmt.Sprintf("the job already has %d of its %d concurrent runs going, so Glue queues this run until one ends", len(active), limit))
	}
	warnings = append(warnings, "A run does whatever the job's script does and is billed by the DPU hour. Stopping it does not undo its writes.")
	state := map[string]any{
		"last_modified_on": formatTime(job.LastModifiedOn),
		"max_concurrent":   limit,
		"queuing":          queued,
		"active_runs":      active,
		"arguments":        args,
	}
	target := e.jobTarget(name)
	summary := fmt.Sprintf("Start a run of Glue job %s", name)
	if len(args) > 0 {
		summary += fmt.Sprintf(" with %d arguments overridden", len(args))
	}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindJob,
			Summary: summary,
			// Only the arguments the caller passed, never the job's defaults.
			After:        raw(map[string]any{"run": "requested", "arguments": args}),
			Precondition: precondition(state),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			in := &glue.StartJobRunInput{JobName: aws.String(name)}
			if len(args) > 0 {
				in.Arguments = args
			}
			res, err := e.c.StartJobRun(ctx, in)
			if err != nil {
				return nil, fmt.Errorf("starting a run of Glue job %s: %w", name, err)
			}
			id := aws.ToString(res.JobRunId)
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindJob,
				Summary:  fmt.Sprintf("Started run %s of Glue job %s", id, name),
				After:    raw(map[string]any{"job_name": name, "run_id": id}),
				Warnings: warnings,
			}, nil
		},
	}, nil
}

// activeRuns returns the IDs of a job's runs that are still going, sorted, from its newest runs.
func (e *toolEnv) activeRuns(ctx context.Context, job string) ([]string, error) {
	out, err := e.c.GetJobRuns(ctx, &glue.GetJobRunsInput{JobName: aws.String(job), MaxResults: aws.Int32(runsPerCheck)})
	if err != nil {
		return nil, fmt.Errorf("reading the runs of Glue job %s: %w", job, err)
	}
	active := []string{}
	for _, r := range out.JobRuns {
		if slices.Contains(activeRunStates, r.JobRunState) {
			active = append(active, aws.ToString(r.Id))
		}
	}
	sort.Strings(active)
	return active, nil
}

func (e *toolEnv) planStopJobRun(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name, id := req.StringParam("job_name"), req.StringParam("run_id")
	if !allowed(e.config.Tools.Jobs, name) {
		return nil, fmt.Errorf("Glue job %s is %w: add it to tools.jobs", name, errOutOfScope)
	}
	label := fmt.Sprintf("run %s of Glue job %s", id, name)
	out, err := e.c.GetJobRun(ctx, &glue.GetJobRunInput{JobName: aws.String(name), RunId: aws.String(id)})
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", label, err)
	}
	if out.JobRun == nil {
		return nil, refuse("%s returned nothing", label)
	}
	state := out.JobRun.JobRunState
	if !slices.Contains(stoppableStates, state) {
		return nil, refuse("%s is %s, not starting, running or waiting", label, state)
	}
	target := runTarget(name, id)
	summary := "Stop " + label
	before, after := raw(map[string]any{"state": state}), raw(map[string]any{"state": types.JobRunStateStopping})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindJobRun,
			Summary: summary, Before: before, After: after,
			Diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", state, types.JobRunStateStopping),
			Precondition: precondition(map[string]any{"run_id": id, "state": state, "started_on": formatTime(out.JobRun.StartedOn)}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			res, err := e.c.BatchStopJobRun(ctx, &glue.BatchStopJobRunInput{JobName: aws.String(name), JobRunIds: []string{id}})
			if err != nil {
				return nil, fmt.Errorf("stopping %s: %w", label, err)
			}
			for _, f := range res.Errors {
				msg := "Glue gave no reason"
				if f.ErrorDetail != nil {
					msg = aws.ToString(f.ErrorDetail.ErrorCode) + ": " + capText(aws.ToString(f.ErrorDetail.ErrorMessage), maxErrorMessage)
				}
				return nil, refuse("Glue did not stop %s: %s", label, msg)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindJobRun,
				Summary: "Stopped " + label, Before: before, After: after,
			}, nil
		},
	}, nil
}

func (e *toolEnv) planCrawler(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name := req.StringParam("crawler_name")
	if !allowed(e.config.Tools.Crawlers, name) {
		return nil, fmt.Errorf("Glue crawler %s is %w: add it to tools.crawlers", name, errOutOfScope)
	}
	out, err := e.c.GetCrawler(ctx, &glue.GetCrawlerInput{Name: aws.String(name)})
	if err != nil {
		return nil, fmt.Errorf("reading Glue crawler %s: %w", name, err)
	}
	cr := out.Crawler
	if cr == nil {
		return nil, refuse("Glue crawler %s returned nothing", name)
	}
	start := req.Tool == toolStartCrawler
	from, to := types.CrawlerStateReady, types.CrawlerStateRunning
	verb := "Start"
	if !start {
		from, to, verb = types.CrawlerStateRunning, types.CrawlerStateStopping, "Stop"
	}
	label := "Glue crawler " + name
	if cr.State != from {
		return nil, refuse("%s is %s, not %s", label, cr.State, from)
	}
	var warnings []string
	if start {
		update, del := "", ""
		if cr.SchemaChangePolicy != nil {
			update, del = string(cr.SchemaChangePolicy.UpdateBehavior), string(cr.SchemaChangePolicy.DeleteBehavior)
		}
		db := aws.ToString(cr.DatabaseName)
		warnings = append(warnings, fmt.Sprintf("The crawl writes tables in database %s with update behavior %s and delete behavior %s. Stopping it does not undo what it wrote.", orNone(db), orNone(update), orNone(del)))
	}
	lastCrawl := ""
	if cr.LastCrawl != nil {
		lastCrawl = formatTime(cr.LastCrawl.StartTime)
	}
	target := e.crawlerTarget(name)
	summary := verb + " " + label
	before, after := raw(map[string]any{"state": from}), raw(map[string]any{"state": to})
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindCrawler,
			Summary: summary, Before: before, After: after,
			Diff:         fmt.Sprintf("- state: %s\n+ state: %s\n", from, to),
			Precondition: precondition(map[string]any{"state": cr.State, "version": cr.Version, "last_updated": formatTime(cr.LastUpdated), "last_crawl": lastCrawl}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			var err error
			if start {
				_, err = e.c.StartCrawler(ctx, &glue.StartCrawlerInput{Name: aws.String(name)})
			} else {
				_, err = e.c.StopCrawler(ctx, &glue.StopCrawlerInput{Name: aws.String(name)})
			}
			if err != nil {
				return nil, fmt.Errorf("changing %s: %w", label, err)
			}
			done := "Started "
			if !start {
				done = "Stopped the crawl of "
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindCrawler,
				Summary: done + label, Before: before, After: after,
				Warnings: warnings,
			}, nil
		},
	}, nil
}

func (e *toolEnv) readJobRun(ctx context.Context, name, id string) (*pluginsdk.ToolResult, error) {
	label := fmt.Sprintf("run %s of Glue job %s", id, name)
	out, err := e.c.GetJobRun(ctx, &glue.GetJobRunInput{JobName: aws.String(name), RunId: aws.String(id)})
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", label, err)
	}
	if out.JobRun == nil {
		return nil, status.Error(codes.NotFound, label+" returned nothing")
	}
	r := out.JobRun
	view := jobRunView(r)
	data, err := json.Marshal(view)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{
		Target: runTarget(name, id), TargetKind: kindJobRun,
		Summary: fmt.Sprintf("Run %s of Glue job %s is %s", id, name, r.JobRunState),
		Output:  data,
		// The error message carries text from the job's script and the systems it reached.
		Untrusted: true,
	}, nil
}

// jobRunView is what get_job_run returns of a run: argument names only, because their values can hold secrets the job's owner set.
func jobRunView(r *types.JobRun) map[string]any {
	names := make([]string, 0, len(r.Arguments))
	for k := range r.Arguments {
		names = append(names, k)
	}
	sort.Strings(names)
	view := map[string]any{
		"job_name":               aws.ToString(r.JobName),
		"run_id":                 aws.ToString(r.Id),
		"state":                  string(r.JobRunState),
		"attempt":                r.Attempt,
		"execution_time_seconds": r.ExecutionTime,
		"argument_names":         names,
	}
	for k, v := range map[string]*time.Time{"started_on": r.StartedOn, "completed_on": r.CompletedOn, "last_modified_on": r.LastModifiedOn} {
		if v != nil {
			view[k] = formatTime(v)
		}
	}
	for k, v := range map[string]*string{"trigger_name": r.TriggerName, "previous_run_id": r.PreviousRunId, "glue_version": r.GlueVersion, "state_detail": r.StateDetail} {
		if aws.ToString(v) != "" {
			view[k] = capText(*v, maxErrorMessage)
		}
	}
	if msg := aws.ToString(r.ErrorMessage); msg != "" {
		view["error_message"] = capText(msg, maxErrorMessage)
	}
	if r.WorkerType != "" {
		view["worker_type"] = string(r.WorkerType)
	}
	if r.NumberOfWorkers != nil {
		view["number_of_workers"] = *r.NumberOfWorkers
	}
	if r.MaxCapacity != nil {
		view["max_capacity"] = *r.MaxCapacity
	}
	if r.DPUSeconds != nil {
		view["dpu_seconds"] = *r.DPUSeconds
	}
	if r.Timeout != nil {
		view["timeout_minutes"] = *r.Timeout
	}
	return view
}

func formatTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// capText cuts s to n bytes on a character boundary, dropping invalid UTF-8.
func capText(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
