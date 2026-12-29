package risingwave

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig limits what tools may change. Reads need no entry.
type ToolsConfig struct {
	Sources    []string `json:"sources,omitempty" label:"Sources" description:"Sources that may be paused and resumed, as database.schema.source. Empty allows none."`
	JobSchemas []string `json:"job_schemas,omitempty" label:"Job schemas" description:"Schemas whose materialized views, sinks and indexes still being created may be cancelled, as database.schema. Empty allows none."`
}

func (c *ToolsConfig) validate() error {
	for _, s := range c.Sources {
		if parts := strings.Split(s, "."); len(parts) != 3 || slices.Contains(parts, "") {
			return fmt.Errorf("tools.sources: %q is not database.schema.source", s)
		}
	}
	for _, s := range c.JobSchemas {
		if parts := strings.Split(s, "."); len(parts) != 2 || slices.Contains(parts, "") {
			return fmt.Errorf("tools.job_schemas: %q is not database.schema", s)
		}
	}
	return nil
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindJob    pluginsdk.TargetKind = "risingwave/job"
	kindSource pluginsdk.TargetKind = "risingwave/source"
	kindSink   pluginsdk.TargetKind = "risingwave/sink"
)

// Tool names.
const (
	toolDescribeJob  = "describe_streaming_job"
	toolSinkFailures = "list_sink_failures"
	toolPauseSource  = "pause_source"
	toolResumeSource = "resume_source"
	toolCancelJob    = "cancel_job"
)

const (
	defaultFailureLimit = 10
	maxFailureLimit     = 50
	maxRateLimit        = 1_000_000_000
)

var (
	databaseParam = pluginsdk.ToolParam{Name: "database", Description: "Database the object is in, as its database metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 63}
	schemaParam   = pluginsdk.ToolParam{Name: "schema", Description: "Schema the object is in, as its schema metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 63}
	nameParam     = pluginsdk.ToolParam{Name: "name", Description: "Object name, as its table_name metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 63}
)

// ToolSpecs is the plugin's tool manifest. The reads return a streaming job's state and a sink's recent failures. The writes are a pause and resume of one source through its rate limit, a reversible pair, and the cancelling of a materialized view, sink or index still being created; none creates, drops or alters a finished object or runs free-form SQL.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolDescribeJob, Version: 1,
			Title:         "Describe a streaming job",
			Description:   "Returns a table's, materialized view's, sink's, index's or source's streaming job: its status and parallelism, its fragments, the rate limits set on them and, while it is being created, its backfill progress.",
			Targets:       []pluginsdk.TargetKind{kindJob},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, nameParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSinkFailures, Version: 1,
			Title:         "Read a sink's recent failures",
			Description:   "Returns the failures RisingWave recorded for a sink in its event log, newest first. The event log keeps only the most recent events.",
			Targets:       []pluginsdk.TargetKind{kindSink},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, nameParam, {Name: "limit", Description: "How many failures to return. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxFailureLimit}},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolPauseSource, Version: 1,
			Title:         "Pause a source",
			Description:   "Sets a source's rate limit to 0 so the streaming jobs reading it take no new data until it is resumed. Undone by resuming it.",
			Targets:       []pluginsdk.TargetKind{kindSource},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, nameParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolResumeSource,
		},
		{
			Name: toolResumeSource, Version: 1,
			Title:       "Resume a source",
			Description: "Lifts a paused source's rate limit, or sets it to rate_limit rows per second, so the streaming jobs reading it take data again. Undone by pausing it.",
			Targets:     []pluginsdk.TargetKind{kindSource},
			Params: []pluginsdk.ToolParam{databaseParam, schemaParam, nameParam,
				{Name: "rate_limit", Description: "Rows per second to allow once resumed. Defaults to no limit", Type: pluginsdk.ParamInt, Min: 1, Max: maxRateLimit}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolPauseSource,
		},
		{
			Name: toolCancelJob, Version: 1,
			Title:       "Cancel a streaming job being created",
			Description: "Cancels a materialized view, sink or index that is still backfilling, which drops it. Refused once the job has finished being created.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params:      []pluginsdk.ToolParam{databaseParam, schemaParam, nameParam},
			// The backfill done so far is lost, and the object has to be created again from scratch.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	errRefused = errors.New("refused")
	errStale   = errors.New("the object changed since the plan; plan the tool again")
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
	if errors.Is(err, errStale) || errors.Is(err, errRefused) {
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	conn, err := toolConn(ctx, config, req)
	if err != nil {
		return nil, wireError(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	p, err := plan(ctx, conn, config, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	conn, err := toolConn(ctx, config, req)
	if err != nil {
		return nil, wireError(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	result, err := execute(ctx, conn, config, req)
	return result, wireError(err)
}

func toolConn(ctx context.Context, config *Config, req pluginsdk.ToolRequest) (*pgx.Conn, error) {
	return connect(ctx, config, req.StringParam("database"))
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

func qualified(req pluginsdk.ToolRequest) string {
	return req.StringParam("database") + "." + req.StringParam("schema") + "." + req.StringParam("name")
}

// lookup finds a user relation of the given types by schema and name in the connected database.
func lookup(ctx context.Context, conn *pgx.Conn, schema, name string, types ...string) (int32, string, error) {
	var id int32
	var relType string
	err := conn.QueryRow(ctx, `
		SELECT r.id, r.relation_type FROM rw_catalog.rw_relations r
		JOIN rw_catalog.rw_schemas s ON s.id = r.schema_id
		WHERE s.name = $1 AND r.name = $2 AND r.relation_type = ANY($3)`, schema, name, types).Scan(&id, &relType)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", refuse("there is no %s named %s.%s", strings.Join(types, " or "), schema, name)
	}
	if err != nil {
		return 0, "", fmt.Errorf("looking up %s.%s: %w", schema, name, err)
	}
	return id, relType, nil
}

// sourceLimits returns the rate limits on the source fragments that read a source: its own, when it is shared, and those of the streaming jobs built on it.
func sourceLimits(ctx context.Context, conn *pgx.Conn, id int32) ([]int64, error) {
	jobs := map[int32]bool{id: true}
	drows, err := conn.Query(ctx, `SELECT objid FROM rw_catalog.rw_depend WHERE refobjid = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("reading dependent jobs: %w", err)
	}
	for drows.Next() {
		var job int32
		if err := drows.Scan(&job); err != nil {
			drows.Close()
			return nil, fmt.Errorf("reading dependent jobs: %w", err)
		}
		jobs[job] = true
	}
	drows.Close()
	if err := drows.Err(); err != nil {
		return nil, fmt.Errorf("reading dependent jobs: %w", err)
	}

	rows, err := conn.Query(ctx, `
		SELECT table_id, rate_limit::bigint FROM rw_catalog.rw_rate_limit
		WHERE node_name LIKE '%SOURCE%' ORDER BY fragment_id`)
	if err != nil {
		return nil, fmt.Errorf("reading rate limits: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var job int32
		var v int64
		if err := rows.Scan(&job, &v); err != nil {
			return nil, fmt.Errorf("reading rate limits: %w", err)
		}
		if jobs[job] {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

// pausedState says whether every fragment reading a source is held at 0, and the one earlier limit the fragments shared, if any.
func pausedState(limits []int64) (paused bool, earlier int64) {
	if len(limits) == 0 {
		return false, 0
	}
	paused = true
	for _, l := range limits {
		if l != 0 {
			paused = false
		}
	}
	if !paused {
		earlier = limits[0]
		for _, l := range limits {
			if l != earlier {
				return false, 0
			}
		}
	}
	return paused, earlier
}

func limitWord(limits []int64) any {
	if len(limits) == 0 {
		return "none"
	}
	return limits
}

func plan(ctx context.Context, conn *pgx.Conn, config *Config, req pluginsdk.ToolRequest) (*toolPlan, error) {
	db, schema, name := req.StringParam("database"), req.StringParam("schema"), req.StringParam("name")
	label := fmt.Sprintf("%s.%s in database %s", schema, name, db)

	switch req.Tool {
	case toolPauseSource, toolResumeSource:
		if !slices.Contains(config.Tools.Sources, qualified(req)) {
			return nil, refuse("source %s is not in tools.sources, so tools may not change it", label)
		}
		id, _, err := lookup(ctx, conn, schema, name, "source")
		if err != nil {
			return nil, err
		}
		limits, err := sourceLimits(ctx, conn, id)
		if err != nil {
			return nil, err
		}
		paused, earlier := pausedState(limits)
		pause := req.Tool == toolPauseSource
		target := "source/" + qualified(req)
		state := map[string]any{"id": id, "limits": limits}

		if pause {
			if paused {
				return nil, refuse("source %s is already paused", label)
			}
			undoParams := map[string]any{"database": db, "schema": schema, "name": name}
			var warnings []string
			if earlier > 0 {
				undoParams["rate_limit"] = earlier
			} else if len(limits) > 0 && limits[0] != 0 {
				warnings = append(warnings, "the jobs reading this source had different rate limits; resuming sets one limit for all of them")
			}
			stmt := fmt.Sprintf("ALTER SOURCE %s SET SOURCE_RATE_LIMIT TO 0", pgx.Identifier{schema, name}.Sanitize())
			summary := fmt.Sprintf("Pause source %s by setting its rate limit to 0", label)
			return &toolPlan{
				ToolPlan: pluginsdk.ToolPlan{
					Target: target, TargetKind: kindSource, Summary: summary,
					Before:       raw(map[string]any{"rate_limits": limitWord(limits)}),
					After:        raw(map[string]any{"rate_limit": 0}),
					Precondition: precondition(state),
					Warnings:     warnings,
				},
				apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
					if _, err := conn.Exec(ctx, stmt); err != nil {
						return nil, fmt.Errorf("pausing source %s: %w", label, err)
					}
					return &pluginsdk.ToolResult{
						Target: target, TargetKind: kindSource, Summary: summary,
						Before: raw(map[string]any{"rate_limits": limitWord(limits)}),
						After:  raw(map[string]any{"rate_limit": 0}),
						Undo:   &pluginsdk.ToolRequest{Tool: toolResumeSource, Params: undoParams},
					}, nil
				},
			}, nil
		}

		if !paused {
			return nil, refuse("source %s is not paused", label)
		}
		to, after := "DEFAULT", any("none")
		if n, ok := req.IntParam("rate_limit"); ok {
			to, after = strconv.FormatInt(n, 10), n
		}
		stmt := fmt.Sprintf("ALTER SOURCE %s SET SOURCE_RATE_LIMIT TO %s", pgx.Identifier{schema, name}.Sanitize(), to)
		summary := fmt.Sprintf("Resume source %s", label)
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindSource, Summary: summary,
				Before:       raw(map[string]any{"rate_limit": 0}),
				After:        raw(map[string]any{"rate_limit": after}),
				Precondition: precondition(state),
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				if _, err := conn.Exec(ctx, stmt); err != nil {
					return nil, fmt.Errorf("resuming source %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{
					Target: target, TargetKind: kindSource, Summary: summary,
					Before: raw(map[string]any{"rate_limit": 0}),
					After:  raw(map[string]any{"rate_limit": after}),
					Undo:   &pluginsdk.ToolRequest{Tool: toolPauseSource, Params: map[string]any{"database": db, "schema": schema, "name": name}},
				}, nil
			},
		}, nil

	case toolCancelJob:
		if !slices.Contains(config.Tools.JobSchemas, db+"."+schema) {
			return nil, refuse("schema %s.%s is not in tools.job_schemas, so tools may not cancel its jobs", db, schema)
		}
		id, relType, err := lookup(ctx, conn, schema, name, "materialized view", "sink", "index")
		if err != nil {
			return nil, err
		}
		var jobStatus string
		err = conn.QueryRow(ctx, `SELECT status FROM rw_catalog.rw_streaming_jobs WHERE id = $1`, id).Scan(&jobStatus)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("reading the job of %s: %w", label, err)
		}
		if jobStatus != "CREATING" {
			return nil, refuse("%s %s is not being created, so there is no job to cancel", relType, label)
		}
		var progress string
		if err := conn.QueryRow(ctx, `SELECT COALESCE(progress, '') FROM rw_catalog.rw_ddl_progress WHERE ddl_id = $1`, id).Scan(&progress); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("reading the progress of %s: %w", label, err)
		}
		target := "job/" + qualified(req)
		summary := fmt.Sprintf("Cancel the creation of %s %s, dropping it", relType, label)
		before := map[string]any{"job_id": id, "status": jobStatus}
		if progress != "" {
			before["progress"] = progress
		}
		warnings := []string{"the backfill done so far is lost, and the object must be created again"}
		return &toolPlan{
			ToolPlan: pluginsdk.ToolPlan{
				Target: target, TargetKind: kindJob, Summary: summary,
				Before:       raw(before),
				After:        raw(map[string]any{"status": "cancelled"}),
				Precondition: precondition(map[string]any{"id": id, "type": relType, "status": jobStatus}),
				Warnings:     warnings,
			},
			apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
				if _, err := conn.Exec(ctx, fmt.Sprintf("CANCEL JOBS %d", id)); err != nil {
					return nil, fmt.Errorf("cancelling the job of %s: %w", label, err)
				}
				return &pluginsdk.ToolResult{
					Target: target, TargetKind: kindJob, Summary: summary,
					Before: raw(before), After: raw(map[string]any{"status": "cancelled"}), Warnings: warnings,
				}, nil
			},
		}, nil
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func execute(ctx context.Context, conn *pgx.Conn, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolDescribeJob:
		return describeJob(ctx, conn, req)
	case toolSinkFailures:
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultFailureLimit
		}
		return sinkFailures(ctx, conn, req, int(limit))
	}

	// A write: plan again against the object as it is now, and refuse if that is not the state the caller approved.
	p, err := plan(ctx, conn, config, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// RisingWave has nowhere to record who made a change, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running RisingWave tool")
	return p.apply(ctx)
}

type fragment struct {
	FragmentID   int32    `json:"fragment_id"`
	Kinds        []string `json:"kinds"`
	Distribution string   `json:"distribution"`
	Parallelism  int32    `json:"parallelism"`
	Upstream     []int32  `json:"upstream_fragment_ids"`
	RateLimit    *int64   `json:"rate_limit,omitempty"`
}

func describeJob(ctx context.Context, conn *pgx.Conn, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	schema, name := req.StringParam("schema"), req.StringParam("name")
	id, relType, err := lookup(ctx, conn, schema, name, "table", "materialized view", "sink", "index", "source")
	if err != nil {
		return nil, err
	}
	out := map[string]any{"database": req.StringParam("database"), "schema": schema, "name": name, "type": relType, "job_id": id}

	var jobStatus, parallelism string
	err = conn.QueryRow(ctx, `SELECT status, parallelism FROM rw_catalog.rw_streaming_jobs WHERE id = $1`, id).Scan(&jobStatus, &parallelism)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		out["status"] = "none"
	case err != nil:
		return nil, fmt.Errorf("reading the job of %s.%s: %w", schema, name, err)
	default:
		out["status"], out["parallelism"] = jobStatus, parallelism
	}

	limits := map[int32]int64{}
	lrows, err := conn.Query(ctx, `SELECT fragment_id, rate_limit::bigint FROM rw_catalog.rw_rate_limit WHERE table_id = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("reading rate limits: %w", err)
	}
	for lrows.Next() {
		var f int32
		var l int64
		if err := lrows.Scan(&f, &l); err != nil {
			lrows.Close()
			return nil, fmt.Errorf("reading rate limits: %w", err)
		}
		limits[f] = l
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, fmt.Errorf("reading rate limits: %w", err)
	}

	rows, err := conn.Query(ctx, `
		SELECT fragment_id, pg_catalog.array_to_string(flags, ','), distribution_type, parallelism, pg_catalog.array_to_string(upstream_fragment_ids, ',')
		FROM rw_catalog.rw_fragments WHERE table_id = $1 ORDER BY fragment_id`, id)
	if err != nil {
		return nil, fmt.Errorf("reading fragments: %w", err)
	}
	fragments := []fragment{}
	for rows.Next() {
		var f fragment
		var flags, upstream string
		if err := rows.Scan(&f.FragmentID, &flags, &f.Distribution, &f.Parallelism, &upstream); err != nil {
			rows.Close()
			return nil, fmt.Errorf("reading fragments: %w", err)
		}
		f.Kinds = splitList(flags)
		f.Upstream = []int32{}
		for _, u := range splitList(upstream) {
			n, err := strconv.ParseInt(u, 10, 32)
			if err != nil {
				rows.Close()
				return nil, fmt.Errorf("reading fragments: %w", err)
			}
			f.Upstream = append(f.Upstream, int32(n))
		}
		if l, ok := limits[f.FragmentID]; ok {
			f.RateLimit = &l
		}
		fragments = append(fragments, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading fragments: %w", err)
	}
	out["fragments"] = fragments

	var progress string
	err = conn.QueryRow(ctx, `SELECT COALESCE(progress, '') FROM rw_catalog.rw_ddl_progress WHERE ddl_id = $1`, id).Scan(&progress)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("reading backfill progress: %w", err)
	}
	if progress != "" {
		out["backfill_progress"] = progress
	}

	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "job/" + qualified(req), TargetKind: kindJob,
		Summary: fmt.Sprintf("Streaming job of %s %s.%s", relType, schema, name),
		Output:  data,
	}, nil
}

func splitList(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, ",")
}

// sinkFailure is one SINK_FAIL event from RisingWave's event log.
type sinkFailure struct {
	At        time.Time `json:"at"`
	Connector string    `json:"connector"`
	Error     string    `json:"error"`
}

func sinkFailures(ctx context.Context, conn *pgx.Conn, req pluginsdk.ToolRequest, limit int) (*pluginsdk.ToolResult, error) {
	schema, name := req.StringParam("schema"), req.StringParam("name")
	id, _, err := lookup(ctx, conn, schema, name, "sink")
	if err != nil {
		return nil, err
	}
	failures, err := readSinkFailures(ctx, conn, &id, time.Time{}, limit)
	if err != nil {
		return nil, err
	}
	out := []sinkFailure{}
	for _, f := range failures {
		out = append(out, f.sinkFailure)
	}
	data, err := json.Marshal(map[string]any{"sink": qualified(req), "failures": out})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "sink/" + qualified(req), TargetKind: kindSink,
		Summary: fmt.Sprintf("%d recent failures of sink %s.%s", len(out), schema, name),
		Output:  data,
		// Error messages carry text from the systems the sink writes to.
		Untrusted: true,
	}, nil
}

type sinkFailureEvent struct {
	sinkFailure
	SinkID   int32
	SinkName string
}

// readSinkFailures reads SINK_FAIL events newest first, for one sink when sinkID is set, and only those after since when it is set.
func readSinkFailures(ctx context.Context, conn *pgx.Conn, sinkID *int32, since time.Time, limit int) ([]sinkFailureEvent, error) {
	rows, err := conn.Query(ctx, `
		SELECT "timestamp", (info -> 'sinkFail' ->> 'sinkId')::int, COALESCE(info -> 'sinkFail' ->> 'sinkName', ''),
		       COALESCE(info -> 'sinkFail' ->> 'connector', ''), COALESCE(info -> 'sinkFail' ->> 'error', '')
		FROM rw_catalog.rw_event_logs
		WHERE event_type = 'SINK_FAIL'
		ORDER BY "timestamp" DESC`)
	if err != nil {
		return nil, fmt.Errorf("reading the event log: %w", err)
	}
	defer rows.Close()
	var out []sinkFailureEvent
	for rows.Next() {
		var e sinkFailureEvent
		if err := rows.Scan(&e.At, &e.SinkID, &e.SinkName, &e.Connector, &e.Error); err != nil {
			return nil, fmt.Errorf("reading the event log: %w", err)
		}
		if sinkID != nil && e.SinkID != *sinkID {
			continue
		}
		if !since.IsZero() && !e.At.After(since) {
			continue
		}
		if limit > 0 && len(out) >= limit {
			continue
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the event log: %w", err)
	}
	return out, nil
}
