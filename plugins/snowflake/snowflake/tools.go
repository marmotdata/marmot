package snowflake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tools are fixed statements: every parameter is an identifier the manifest holds to a plain Snowflake name or a bounded number, quoted exactly as given, so no request can change what a statement does. A change is planned first: the plan reads the object, and its precondition is a digest of what it read, which the execution reads again and refuses on any difference.

const (
	toolTaskRunHistory      = "task_run_history"
	toolWarehouseStatus     = "warehouse_status"
	toolTableQueryHistory   = "table_query_history"
	toolSuspendWarehouse    = "suspend_warehouse"
	toolResumeWarehouse     = "resume_warehouse"
	toolSuspendTask         = "suspend_task"
	toolResumeTask          = "resume_task"
	toolExecuteTask         = "execute_task"
	toolRefreshDynamicTable = "refresh_dynamic_table"
	toolGrantSelect         = "grant_select"
	toolRevokeSelect        = "revoke_select"
)

const (
	targetWarehouse    pluginsdk.TargetKind = "snowflake/warehouse"
	targetTask         pluginsdk.TargetKind = "snowflake/task"
	targetDynamicTable pluginsdk.TargetKind = "snowflake/dynamictable"
	targetTable        pluginsdk.TargetKind = "snowflake/table"
)

// identifierPattern admits the names Snowflake stores for unquoted identifiers and lower-case or mixed-case names without spaces or punctuation. A name outside it, such as one with a space, cannot be named through a tool.
const identifierPattern = `^[A-Za-z_][A-Za-z0-9_$]{0,254}$`

var (
	// ErrStale is returned when the object changed after the tool was planned.
	ErrStale = errors.New("the object changed since the tool was planned; plan it again")
	// ErrNoChange is returned when the object is already in the state the tool would put it in.
	ErrNoChange = errors.New("there is nothing to change")
	// ErrNotFound is returned when the object does not exist or the role cannot see it.
	ErrNotFound = errors.New("not found, or the role cannot see it")
	// ErrOutOfScope is returned for a database the pipeline does not catalogue.
	ErrOutOfScope = errors.New("is outside the databases this pipeline catalogues")
)

func identParam(name, description string) pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: name, Description: description, Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: identifierPattern}
}

var (
	paramDatabase  = identParam("database", "Database name, exactly as Snowflake stores it.")
	paramSchema    = identParam("schema", "Schema name, exactly as Snowflake stores it.")
	paramTask      = identParam("task", "Task name, exactly as Snowflake stores it.")
	paramTable     = identParam("table", "Table name, exactly as Snowflake stores it.")
	paramWarehouse = identParam("warehouse", "Warehouse name, exactly as Snowflake stores it.")
	paramRole      = identParam("role", "Role name, exactly as Snowflake stores it.")
	paramLimit     = pluginsdk.ToolParam{Name: "limit", Description: "Most rows to return.", Type: pluginsdk.ParamInt, Min: 1, Max: 100}
	paramDays      = pluginsdk.ToolParam{Name: "days", Description: "How many days back to look.", Type: pluginsdk.ParamInt, Min: 1, Max: 30}
)

// Tools lists the tools.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolTaskRunHistory, Version: 1, Title: "Task run history",
			Description:   "Lists a task's recent runs with their state, times and any error, newest first.",
			Targets:       []pluginsdk.TargetKind{targetTask},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramSchema, paramTask, paramLimit},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolWarehouseStatus, Version: 1, Title: "Warehouse status",
			Description:   "Shows a warehouse's state, size and the queries running and queued on it.",
			Targets:       []pluginsdk.TargetKind{targetWarehouse},
			Params:        []pluginsdk.ToolParam{paramWarehouse},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolTableQueryHistory, Version: 1, Title: "Table query history",
			Description:   "Lists recent queries that read or wrote a table, with who ran them, on which warehouse and how long they took. Query text is left out.",
			Targets:       []pluginsdk.TargetKind{targetTable},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramSchema, paramTable, paramDays, paramLimit},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolSuspendWarehouse, Version: 1, Title: "Suspend warehouse",
			Description:   "Suspends a running warehouse, which stops its queries being served until it resumes. Undone by resuming it.",
			Targets:       []pluginsdk.TargetKind{targetWarehouse},
			Params:        []pluginsdk.ToolParam{paramWarehouse},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: toolResumeWarehouse,
		},
		{
			Name: toolResumeWarehouse, Version: 1, Title: "Resume warehouse",
			Description:   "Resumes a suspended warehouse, which starts billing for it. Undone by suspending it.",
			Targets:       []pluginsdk.TargetKind{targetWarehouse},
			Params:        []pluginsdk.ToolParam{paramWarehouse},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: toolSuspendWarehouse,
		},
		{
			Name: toolSuspendTask, Version: 1, Title: "Suspend task",
			Description:   "Suspends a started task so its schedule stops running it. Undone by resuming it.",
			Targets:       []pluginsdk.TargetKind{targetTask},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramSchema, paramTask},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolResumeTask,
		},
		{
			Name: toolResumeTask, Version: 1, Title: "Resume task",
			Description:   "Resumes a suspended task so its schedule runs it again. Undone by suspending it.",
			Targets:       []pluginsdk.TargetKind{targetTask},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramSchema, paramTask},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolSuspendTask,
		},
		{
			Name: toolExecuteTask, Version: 1, Title: "Run task now",
			Description:   "Runs a task once now, outside its schedule. What the task's statement changes cannot be undone by Marmot.",
			Targets:       []pluginsdk.TargetKind{targetTask},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramSchema, paramTask},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolRefreshDynamicTable, Version: 1, Title: "Refresh dynamic table",
			Description:   "Refreshes a dynamic table now rather than waiting for its target lag.",
			Targets:       []pluginsdk.TargetKind{targetDynamicTable},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramSchema, paramTable},
			Reversibility: pluginsdk.ReversibilitySelfHealing, Risk: pluginsdk.RiskBounded,
		},
		{
			Name: toolGrantSelect, Version: 1, Title: "Grant read on a table",
			Description:   "Grants SELECT on a table or view to a role; the role Marmot uses needs the grant option or ownership of the table. Undone by revoking it.",
			Targets:       []pluginsdk.TargetKind{targetTable},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramSchema, paramTable, paramRole},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: toolRevokeSelect,
		},
		{
			Name: toolRevokeSelect, Version: 1, Title: "Revoke read on a table",
			Description:   "Revokes SELECT on a table or view from a role; the role Marmot uses needs the grant option or ownership of the table. Undone by granting it again.",
			Targets:       []pluginsdk.TargetKind{targetTable},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramSchema, paramTable, paramRole},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: toolGrantSelect,
		},
	}
}

// observed is what a plan read about its target.
type observed struct {
	target string
	kind   pluginsdk.TargetKind
	label  string
	state  map[string]any
}

// digest is the precondition for an observed state.
func (o *observed) digest() string {
	raw, _ := json.Marshal(o.state)
	sum := sha256.Sum256(append([]byte(o.target+"\x00"), raw...))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// change is one write tool: how to read its target, what it would change and the statement that changes it.
type change struct {
	read      func(ctx context.Context, c *client, cfg *Config, req pluginsdk.ToolRequest) (*observed, error)
	plan      func(o *observed, req pluginsdk.ToolRequest) (after map[string]any, summary string, err error)
	statement func(req pluginsdk.ToolRequest) string
	warnings  func(o *observed) []string
}

func (s *Source) changes() map[string]change {
	warehouseState := func(want string, verb string, sql string) change {
		return change{
			read: readWarehouse,
			plan: func(o *observed, _ pluginsdk.ToolRequest) (map[string]any, string, error) {
				if o.state["state"] == want {
					return nil, "", fmt.Errorf("%s is already %s: %w", o.label, strings.ToLower(want), ErrNoChange)
				}
				return map[string]any{"state": want}, verb + " " + o.label, nil
			},
			statement: func(req pluginsdk.ToolRequest) string {
				return fmt.Sprintf(sql, quote(req.StringParam("warehouse")))
			},
		}
	}
	taskState := func(want, verb, sql string) change {
		return change{
			read: readTask,
			plan: func(o *observed, _ pluginsdk.ToolRequest) (map[string]any, string, error) {
				if o.state["state"] == want {
					return nil, "", fmt.Errorf("%s is already %s: %w", o.label, want, ErrNoChange)
				}
				return map[string]any{"state": want}, verb + " " + o.label, nil
			},
			statement: func(req pluginsdk.ToolRequest) string {
				return fmt.Sprintf(sql, taskName(req))
			},
		}
	}
	grant := func(granting bool) change {
		return change{
			read: readSelectGrants,
			plan: func(o *observed, req pluginsdk.ToolRequest) (map[string]any, string, error) {
				role := req.StringParam("role")
				roles, _ := o.state["select_roles"].([]string)
				has := false
				var next []string
				for _, r := range roles {
					if r == role {
						has = true
						continue
					}
					next = append(next, r)
				}
				if granting {
					if has {
						return nil, "", fmt.Errorf("role %s can already read %s: %w", role, o.label, ErrNoChange)
					}
					next = append(next, role)
					sort.Strings(next)
					return map[string]any{"select_roles": next}, fmt.Sprintf("Grant SELECT on %s to role %s", o.label, role), nil
				}
				if !has {
					return nil, "", fmt.Errorf("role %s has no SELECT grant on %s: %w", role, o.label, ErrNoChange)
				}
				if next == nil {
					next = []string{}
				}
				return map[string]any{"select_roles": next}, fmt.Sprintf("Revoke SELECT on %s from role %s", o.label, role), nil
			},
			statement: func(req pluginsdk.ToolRequest) string {
				table := qualified(req.StringParam("database"), req.StringParam("schema"), req.StringParam("table"))
				if granting {
					return "/* marmot:grant_select */ GRANT SELECT ON TABLE " + table + " TO ROLE " + quote(req.StringParam("role"))
				}
				return "/* marmot:revoke_select */ REVOKE SELECT ON TABLE " + table + " FROM ROLE " + quote(req.StringParam("role"))
			},
		}
	}
	return map[string]change{
		toolSuspendWarehouse: warehouseState("SUSPENDED", "Suspend", "/* marmot:suspend_warehouse */ ALTER WAREHOUSE %s SUSPEND"),
		toolResumeWarehouse:  warehouseState("STARTED", "Resume", "/* marmot:resume_warehouse */ ALTER WAREHOUSE %s RESUME"),
		toolSuspendTask:      taskState("suspended", "Suspend", "/* marmot:suspend_task */ ALTER TASK %s SUSPEND"),
		toolResumeTask:       taskState("started", "Resume", "/* marmot:resume_task */ ALTER TASK %s RESUME"),
		toolExecuteTask: {
			read: readTask,
			plan: func(o *observed, _ pluginsdk.ToolRequest) (map[string]any, string, error) {
				return nil, "Run " + o.label + " once now", nil
			},
			statement: func(req pluginsdk.ToolRequest) string {
				return "/* marmot:execute_task */ EXECUTE TASK " + taskName(req)
			},
			warnings: func(o *observed) []string {
				return []string{"Marmot cannot undo what the task's statement changes; read its definition in the plan before running it"}
			},
		},
		toolRefreshDynamicTable: {
			read: readDynamicTable,
			plan: func(o *observed, _ pluginsdk.ToolRequest) (map[string]any, string, error) {
				return nil, "Refresh " + o.label + " now", nil
			},
			statement: func(req pluginsdk.ToolRequest) string {
				return "/* marmot:refresh_dynamic_table */ ALTER DYNAMIC TABLE " + qualified(req.StringParam("database"), req.StringParam("schema"), req.StringParam("table")) + " REFRESH"
			},
		},
		toolGrantSelect:  grant(true),
		toolRevokeSelect: grant(false),
	}
}

func taskName(req pluginsdk.ToolRequest) string {
	return qualified(req.StringParam("database"), req.StringParam("schema"), req.StringParam("task"))
}

// toolSession loads the config and checks the request's database is in scope.
func (s *Source) toolSession(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*Config, *client, error) {
	cfg, err := loadConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	if db := req.StringParam("database"); db != "" && !cfg.wantDatabase(db) {
		return nil, nil, fmt.Errorf("database %s %w", db, ErrOutOfScope)
	}
	c, err := s.newClient(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	return cfg, c, nil
}

// PlanTool reads a write tool's target and says what running it would change.
func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	plan, err := s.planTool(ctx, raw, req)
	return plan, wireError(err)
}

func (s *Source) planTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	ch, ok := s.changes()[req.Tool]
	if !ok {
		return nil, fmt.Errorf("%s has nothing to plan", req.Tool)
	}
	cfg, c, err := s.toolSession(ctx, raw, req)
	if err != nil {
		return nil, err
	}
	o, err := ch.read(ctx, c, cfg, req)
	if err != nil {
		return nil, err
	}
	after, summary, err := ch.plan(o, req)
	if err != nil {
		return nil, err
	}
	plan := &pluginsdk.ToolPlan{Target: o.target, TargetKind: o.kind, Summary: summary, Precondition: o.digest()}
	plan.Before, _ = json.Marshal(o.state)
	if after != nil {
		plan.After, _ = json.Marshal(after)
	}
	if ch.warnings != nil {
		plan.Warnings = ch.warnings(o)
	}
	return plan, nil
}

// ExecuteTool runs a read tool, or a write tool whose target is still as planned.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	result, err := s.executeTool(ctx, raw, req)
	return result, wireError(err)
}

func (s *Source) executeTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	cfg, c, err := s.toolSession(ctx, raw, req)
	if err != nil {
		return nil, err
	}
	switch req.Tool {
	case toolTaskRunHistory:
		return taskRunHistory(ctx, c, cfg, req)
	case toolWarehouseStatus:
		return warehouseStatus(ctx, c, cfg, req)
	case toolTableQueryHistory:
		return tableQueryHistory(ctx, c, cfg, req)
	}
	ch, ok := s.changes()[req.Tool]
	if !ok {
		return nil, fmt.Errorf("tool %q is not one of this plugin's tools", req.Tool)
	}
	o, err := ch.read(ctx, c, cfg, req)
	if err != nil {
		return nil, err
	}
	if o.digest() != req.Precondition {
		return nil, fmt.Errorf("%s: %w", o.label, ErrStale)
	}
	after, summary, err := ch.plan(o, req)
	if err != nil {
		return nil, err
	}
	if _, err := c.exec(ctx, statement{SQL: ch.statement(req), QueryTag: queryTag(req)}); err != nil {
		return nil, fmt.Errorf("%s: %w", summary, err)
	}
	result := &pluginsdk.ToolResult{Target: o.target, TargetKind: o.kind, Summary: summary}
	result.Before, _ = json.Marshal(o.state)
	if after != nil {
		result.After, _ = json.Marshal(after)
	}
	if ch.warnings != nil {
		result.Warnings = ch.warnings(o)
	}
	if inverse := inverseOf(req.Tool); inverse != "" {
		result.Undo = &pluginsdk.ToolRequest{Tool: inverse, Params: req.Params}
	}
	return result, nil
}

func inverseOf(tool string) string {
	for _, spec := range (&Source{}).Tools() {
		if spec.Name == tool {
			return spec.Inverse
		}
	}
	return ""
}

// queryTag ties a change to the task run that made it in Snowflake's query history.
func queryTag(req pluginsdk.ToolRequest) string {
	return "marmot " + stampPattern.ReplaceAllString(req.Origin, "_") + " " + stampPattern.ReplaceAllString(req.Identity, "_")
}

// likeLiteral is a validated identifier as the pattern of SHOW ... LIKE. The identifier pattern admits no quote or backslash, so it cannot leave the literal; LIKE's _ wildcard is why results are then matched exactly.
func likeLiteral(name string) string {
	return "'" + name + "'"
}

func readWarehouse(ctx context.Context, c *client, cfg *Config, req pluginsdk.ToolRequest) (*observed, error) {
	name := req.StringParam("warehouse")
	r, err := showOne(ctx, c, "/* marmot:show_warehouse */ SHOW WAREHOUSES LIKE "+likeLiteral(name), name)
	if err != nil {
		return nil, fmt.Errorf("warehouse %s: %w", name, err)
	}
	return &observed{
		target: cfg.assetMRN(typeWarehouse, name),
		kind:   targetWarehouse,
		label:  "warehouse " + name,
		state:  map[string]any{"state": strings.ToUpper(r.str("state")), "size": r.str("size")},
	}, nil
}

func readTask(ctx context.Context, c *client, cfg *Config, req pluginsdk.ToolRequest) (*observed, error) {
	db, schema, name := req.StringParam("database"), req.StringParam("schema"), req.StringParam("task")
	r, err := showOne(ctx, c, "/* marmot:show_task */ SHOW TASKS LIKE "+likeLiteral(name)+" IN SCHEMA "+qualified(db, schema), name)
	if err != nil {
		return nil, fmt.Errorf("task %s.%s.%s: %w", db, schema, name, err)
	}
	return &observed{
		target: cfg.assetMRN(typeTask, db, schema, name),
		kind:   targetTask,
		label:  "task " + db + "." + schema + "." + name,
		state: map[string]any{
			"state":      strings.ToLower(r.str("state")),
			"schedule":   r.str("schedule"),
			"warehouse":  r.str("warehouse"),
			"definition": r.str("definition"),
		},
	}, nil
}

func readDynamicTable(ctx context.Context, c *client, cfg *Config, req pluginsdk.ToolRequest) (*observed, error) {
	db, schema, name := req.StringParam("database"), req.StringParam("schema"), req.StringParam("table")
	r, err := showOne(ctx, c, "/* marmot:show_dynamic_table */ SHOW DYNAMIC TABLES LIKE "+likeLiteral(name)+" IN SCHEMA "+qualified(db, schema), name)
	if err != nil {
		return nil, fmt.Errorf("dynamic table %s.%s.%s: %w", db, schema, name, err)
	}
	return &observed{
		target: cfg.assetMRN(typeTable, db, schema, name),
		kind:   targetDynamicTable,
		label:  "dynamic table " + db + "." + schema + "." + name,
		state: map[string]any{
			"scheduling_state": r.str("scheduling_state"),
			"target_lag":       r.str("target_lag"),
			"warehouse":        r.str("warehouse"),
		},
	}, nil
}

func readSelectGrants(ctx context.Context, c *client, cfg *Config, req pluginsdk.ToolRequest) (*observed, error) {
	db, schema, name := req.StringParam("database"), req.StringParam("schema"), req.StringParam("table")
	label := db + "." + schema + "." + name
	res, err := c.exec(ctx, statement{SQL: "/* marmot:show_grants */ SHOW GRANTS ON TABLE " + qualified(db, schema, name)})
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == "002003" {
			return nil, fmt.Errorf("table %s: %w", label, ErrNotFound)
		}
		return nil, fmt.Errorf("table %s: %w", label, err)
	}
	roles := []string{}
	err = res.each(func(r row) error {
		if strings.EqualFold(r.str("privilege"), "SELECT") && strings.EqualFold(r.str("granted_to"), "ROLE") {
			roles = append(roles, r.str("grantee_name"))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(roles)
	return &observed{
		target: cfg.assetMRN(typeTable, db, schema, name),
		kind:   targetTable,
		label:  label,
		state:  map[string]any{"select_roles": roles},
	}, nil
}

// showOne runs a SHOW ... LIKE statement and returns the row named exactly name.
func showOne(ctx context.Context, c *client, sql, name string) (row, error) {
	res, err := c.exec(ctx, statement{SQL: sql})
	if err != nil {
		return row{}, err
	}
	var found *row
	err = res.each(func(r row) error {
		if r.str("name") == name && found == nil {
			found = &r
		}
		return nil
	})
	if err != nil {
		return row{}, err
	}
	if found == nil {
		return row{}, ErrNotFound
	}
	return *found, nil
}

func limitParam(req pluginsdk.ToolRequest, fallback int64) int64 {
	if n, ok := req.IntParam("limit"); ok && n > 0 {
		return n
	}
	return fallback
}

func readResult(target string, kind pluginsdk.TargetKind, summary string, output any, untrusted bool) (*pluginsdk.ToolResult, error) {
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: raw, Untrusted: untrusted}, nil
}

// taskRunHistory reads INFORMATION_SCHEMA.TASK_HISTORY, which keeps a week of runs. Error messages come from the task's own statements, so the output is marked untrusted.
func taskRunHistory(ctx context.Context, c *client, cfg *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	db, schema, name := req.StringParam("database"), req.StringParam("schema"), req.StringParam("task")
	limit := limitParam(req, 20)
	res, err := c.exec(ctx, statement{
		SQL: fmt.Sprintf("/* marmot:task_history */ SELECT NAME, STATE, SCHEDULED_TIME, QUERY_START_TIME, COMPLETED_TIME, ERROR_CODE, ERROR_MESSAGE, QUERY_ID FROM TABLE(%s.INFORMATION_SCHEMA.TASK_HISTORY(TASK_NAME => %s, RESULT_LIMIT => %d)) WHERE DATABASE_NAME = ? AND SCHEMA_NAME = ? ORDER BY SCHEDULED_TIME DESC",
			quote(db), likeLiteral(name), limit),
		Bindings: []binding{text(db), text(schema)},
	})
	if err != nil {
		return nil, fmt.Errorf("task %s.%s.%s: %w", db, schema, name, err)
	}
	runs := []map[string]any{}
	err = res.each(func(r row) error {
		if r.str("NAME") != name {
			return nil
		}
		runs = append(runs, map[string]any{
			"state":            r.str("STATE"),
			"scheduled_time":   r.time("SCHEDULED_TIME"),
			"query_start_time": r.time("QUERY_START_TIME"),
			"completed_time":   r.time("COMPLETED_TIME"),
			"error_code":       r.str("ERROR_CODE"),
			"error_message":    r.str("ERROR_MESSAGE"),
			"query_id":         r.str("QUERY_ID"),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	label := db + "." + schema + "." + name
	return readResult(cfg.assetMRN(typeTask, db, schema, name), targetTask, fmt.Sprintf("%d recent runs of task %s", len(runs), label), map[string]any{"runs": runs}, true)
}

func warehouseStatus(ctx context.Context, c *client, cfg *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	name := req.StringParam("warehouse")
	r, err := showOne(ctx, c, "/* marmot:show_warehouse */ SHOW WAREHOUSES LIKE "+likeLiteral(name), name)
	if err != nil {
		return nil, fmt.Errorf("warehouse %s: %w", name, err)
	}
	out := map[string]any{
		"name":           name,
		"state":          r.str("state"),
		"type":           r.str("type"),
		"size":           r.str("size"),
		"running":        r.value("running"),
		"queued":         r.value("queued"),
		"auto_suspend":   r.value("auto_suspend"),
		"auto_resume":    r.yes("auto_resume"),
		"scaling_policy": r.str("scaling_policy"),
	}
	return readResult(cfg.assetMRN(typeWarehouse, name), targetWarehouse, fmt.Sprintf("Warehouse %s is %s", name, strings.ToLower(r.str("state"))), out, false)
}

// tableQueryHistory joins ACCOUNT_USAGE.ACCESS_HISTORY, which names the objects each query touched, with QUERY_HISTORY for who ran it and how. It leaves out query text, which can hold literals the caller should not see.
func tableQueryHistory(ctx context.Context, c *client, cfg *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	db, schema, name := req.StringParam("database"), req.StringParam("schema"), req.StringParam("table")
	days := int64(7)
	if n, ok := req.IntParam("days"); ok && n > 0 {
		days = n
	}
	limit := limitParam(req, 20)
	res, err := c.exec(ctx, statement{
		SQL: fmt.Sprintf("/* marmot:table_query_history */ WITH TOUCHED AS (SELECT DISTINCT ah.QUERY_ID, ah.QUERY_START_TIME, ah.USER_NAME FROM SNOWFLAKE.ACCOUNT_USAGE.ACCESS_HISTORY ah, LATERAL FLATTEN(input => ah.BASE_OBJECTS_ACCESSED) o WHERE o.value:\"objectName\"::VARCHAR = ? AND ah.QUERY_START_TIME >= DATEADD(day, -%d, CURRENT_TIMESTAMP())) SELECT t.QUERY_ID, t.QUERY_START_TIME, t.USER_NAME, qh.QUERY_TYPE, qh.WAREHOUSE_NAME, qh.ROLE_NAME, qh.EXECUTION_STATUS, qh.TOTAL_ELAPSED_TIME FROM TOUCHED t LEFT JOIN SNOWFLAKE.ACCOUNT_USAGE.QUERY_HISTORY qh ON qh.QUERY_ID = t.QUERY_ID ORDER BY t.QUERY_START_TIME DESC, t.QUERY_ID LIMIT %d",
			days, limit),
		Bindings: []binding{text(db + "." + schema + "." + name)},
	})
	if err != nil {
		return nil, fmt.Errorf("table %s.%s.%s: %w", db, schema, name, err)
	}
	queries := []map[string]any{}
	err = res.each(func(r row) error {
		queries = append(queries, map[string]any{
			"query_id":         r.str("QUERY_ID"),
			"start_time":       r.time("QUERY_START_TIME"),
			"user":             r.str("USER_NAME"),
			"query_type":       r.str("QUERY_TYPE"),
			"warehouse":        r.str("WAREHOUSE_NAME"),
			"role":             r.str("ROLE_NAME"),
			"execution_status": r.str("EXECUTION_STATUS"),
			"elapsed_ms":       r.value("TOTAL_ELAPSED_TIME"),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	label := db + "." + schema + "." + name
	return readResult(cfg.assetMRN(typeTable, db, schema, name), targetTable, fmt.Sprintf("%d queries touched %s in the last %d days", len(queries), label, days), map[string]any{"queries": queries}, false)
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" and "not allowed here" apart from a fault without parsing messages.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok && status.Code(err) != codes.Unknown {
		return err
	}
	var apiErr *APIError
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNoChange):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden || apiErr.Code == "003001"):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}
