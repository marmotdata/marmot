package spanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the credentials may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	BackupDatabases []string `json:"backup_databases,omitempty" label:"Databases tools may back up" description:"Databases the create backup tool may back up, as <instance>/<database>. Empty allows none."`
}

var allowEntryRegexp = regexp.MustCompile(`^` + idPattern + `/` + idPattern + `$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, e := range c.BackupDatabases {
		if !allowEntryRegexp.MatchString(e) {
			return invalid("tools.backup_databases", fmt.Sprintf("%q is not <instance>/<database>", e))
		}
	}
	return nil
}

func (c *ToolsConfig) allowsBackup(instanceID, databaseID string) bool {
	return slices.Contains(c.BackupDatabases, instanceID+"/"+databaseID)
}

const targetDatabase pluginsdk.TargetKind = "spanner/database"

// Tool names.
const (
	toolDatabaseDDL    = "get_database_ddl"
	toolListOperations = "list_database_operations"
	toolListBackups    = "list_backups"
	toolCreateBackup   = "create_backup"
)

const (
	defaultListLimit    = 10
	maxListLimit        = 50
	defaultBackupDays   = 7
	maxBackupDays       = 30
	backupIDTimeFormat  = "20060102-150405"
	backupIDPrefix      = "marmot-"
	backupStateCreating = "CREATING"
)

var (
	// errStale is returned when the database changed after the tool was planned.
	errStale = errors.New("the database changed since the tool was planned; plan it again")
	// errOutOfScope is returned for a database outside the pipeline or the tools config.
	errOutOfScope = errors.New("outside the tools scope")
	// errWrongState is returned when the database is not in a state the tool acts on.
	errWrongState = errors.New("not in a state this tool acts on")
	// errNotFound is returned when the database does not exist or the credentials cannot see it.
	errNotFound = errors.New("not found, or the credentials cannot see it")
)

var (
	instanceParam = pluginsdk.ToolParam{Name: "instance", Description: "The Spanner instance ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: `^` + idPattern + `$`}
	databaseParam = pluginsdk.ToolParam{Name: "database", Description: "The database ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: `^` + idPattern + `$`}
	limitParam    = pluginsdk.ToolParam{Name: "limit", Description: "Most entries to return, from 1 to 50. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: maxListLimit}
	daysParam     = pluginsdk.ToolParam{Name: "expire_days", Description: "Days until Spanner deletes the backup, from 1 to 30. Defaults to 7", Type: pluginsdk.ParamInt, Min: 1, Max: maxBackupDays}
)

// ToolSpecs is the plugin's tool manifest. The reads return a database's schema as DDL, its recent long-running operations and its backups. The one write starts a backup of a database the runner's tools config names, which expires on its own after a bounded number of days: it never changes the database, its data or its schema.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolDatabaseDDL, Version: 1, Title: "Get a database's DDL",
			Description: "Returns the DDL statements that define a Spanner database's tables, indexes, views, change streams and other schema objects.",
			Targets:     []pluginsdk.TargetKind{targetDatabase}, Params: []pluginsdk.ToolParam{instanceParam, databaseParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolListOperations, Version: 1, Title: "List a database's recent operations",
			Description: "Returns a database's most recent long-running operations, such as schema changes, backups and restores, newest first, with their progress and any error.",
			Targets:     []pluginsdk.TargetKind{targetDatabase}, Params: []pluginsdk.ToolParam{instanceParam, databaseParam, limitParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolListBackups, Version: 1, Title: "List a database's backups",
			Description: "Returns a database's backups, newest first, with their state, size and when they expire.",
			Targets:     []pluginsdk.TargetKind{targetDatabase}, Params: []pluginsdk.ToolParam{instanceParam, databaseParam, limitParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolCreateBackup, Version: 1, Title: "Back up a database",
			Description: "Starts a backup of a database that expires, and is deleted by Spanner, after a set number of days. Refused while another backup of the database is being created.",
			Targets:     []pluginsdk.TargetKind{targetDatabase}, Params: []pluginsdk.ToolParam{instanceParam, databaseParam, daysParam},
			// The backup leaves the database untouched and Spanner deletes it at its expiry, so the instance returns to where it was by itself; until then it costs backup storage.
			Reversibility: pluginsdk.ReversibilitySelfHealing, Risk: pluginsdk.RiskBounded,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

func isReadTool(name string) bool {
	specs := ToolSpecs()
	i := slices.IndexFunc(specs, func(s pluginsdk.ToolSpec) bool { return s.Name == name })
	return i >= 0 && specs[i].ReadOnly()
}

// PlanTool previews a write: it reads the database, checks the tool applies to it and returns a precondition naming the state it saw.
func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	if req.Tool != toolCreateBackup {
		return nil, fmt.Errorf("%s is not a tool that changes anything", req.Tool)
	}
	instanceID, databaseID := req.StringParam("instance"), req.StringParam("database")
	if !config.Tools.allowsBackup(instanceID, databaseID) {
		return nil, wireError(fmt.Errorf("%w: %s/%s is not in tools.backup_databases", errOutOfScope, instanceID, databaseID))
	}
	b, err := s.backendFor(ctx, config)
	if err != nil {
		return nil, err
	}
	defer b.Close()
	p, err := s.planBackup(ctx, b, config, req)
	if err != nil {
		return nil, wireError(err)
	}
	return p, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	instanceID, databaseID := req.StringParam("instance"), req.StringParam("database")
	if !config.wantInstance(instanceID) || !config.wantDatabase(databaseID) {
		return nil, wireError(fmt.Errorf("%w: %s/%s is outside the databases this pipeline catalogs", errOutOfScope, instanceID, databaseID))
	}
	if !isReadTool(req.Tool) && !config.Tools.allowsBackup(instanceID, databaseID) {
		return nil, wireError(fmt.Errorf("%w: %s/%s is not in tools.backup_databases", errOutOfScope, instanceID, databaseID))
	}
	b, err := s.backendFor(ctx, config)
	if err != nil {
		return nil, err
	}
	defer b.Close()
	var result *pluginsdk.ToolResult
	if isReadTool(req.Tool) {
		result, err = s.read(ctx, b, config, req)
	} else {
		result, err = s.executeBackup(ctx, b, config, req)
	}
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
	case errors.Is(err, errStale), errors.Is(err, errWrongState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}

func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

func expireDays(req pluginsdk.ToolRequest) int64 {
	if days, ok := req.IntParam("expire_days"); ok {
		return days
	}
	return defaultBackupDays
}

// planBackup reads the database and its backups: it must be ready, and no backup of it may be in progress, which keeps the tool to one backup at a time.
func (s *Source) planBackup(ctx context.Context, b backend, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	instanceID, databaseID := req.StringParam("instance"), req.StringParam("database")
	databases, err := b.Databases(ctx, instanceID)
	if err != nil {
		return nil, fmt.Errorf("reading database %s/%s: %w", instanceID, databaseID, err)
	}
	i := slices.IndexFunc(databases, func(d databaseInfo) bool { return d.ID == databaseID })
	if i < 0 {
		return nil, fmt.Errorf("database %s/%s: %w", instanceID, databaseID, errNotFound)
	}
	db := databases[i]
	if db.State != "READY" {
		return nil, fmt.Errorf("%w: database %s/%s is %s, not ready", errWrongState, instanceID, databaseID, strings.ToLower(db.State))
	}
	backups, err := b.Backups(ctx, instanceID, databaseID)
	if err != nil {
		return nil, fmt.Errorf("listing the backups of %s/%s: %w", instanceID, databaseID, err)
	}
	for _, bk := range backups {
		if bk.State == backupStateCreating {
			return nil, fmt.Errorf("%w: backup %s of %s/%s is still being created", errWrongState, bk.ID, instanceID, databaseID)
		}
	}
	days := expireDays(req)
	return &pluginsdk.ToolPlan{
		Target:       config.assetMRN(typeDatabase, instanceID, databaseID),
		TargetKind:   targetDatabase,
		Summary:      fmt.Sprintf("Back up database %s of instance %s, kept for %d days", databaseID, instanceID, days),
		After:        mustJSON(map[string]any{"backup": "CREATING", "expire_days": days}),
		Precondition: precondition(map[string]any{"database": instanceID + "/" + databaseID, "state": db.State, "creating": false}),
		Warnings:     []string{fmt.Sprintf("the backup is billed as backup storage until Spanner deletes it after %d days", days)},
	}, nil
}

func (s *Source) executeBackup(ctx context.Context, b backend, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool != toolCreateBackup {
		return nil, fmt.Errorf("unknown tool %q", req.Tool)
	}
	// Plan again against the database as it is now, and refuse if that is not the state the caller approved.
	p, err := s.planBackup(ctx, b, config, req)
	if err != nil {
		if errors.Is(err, errWrongState) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	instanceID, databaseID := req.StringParam("instance"), req.StringParam("database")
	now := s.clock().UTC()
	backupID := backupIDPrefix + now.Format(backupIDTimeFormat)
	expire := now.Add(time.Duration(expireDays(req)) * 24 * time.Hour)
	// Spanner has nowhere to record who asked for a backup, so the task run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Spanner tool")
	op, err := b.CreateBackup(ctx, instanceID, databaseID, backupID, expire)
	if err != nil {
		return nil, fmt.Errorf("creating backup %s of %s/%s: %w", backupID, instanceID, databaseID, err)
	}
	out := map[string]any{"backup": backupID, "operation": lastSegment(op), "expire_time": expire.Format(time.RFC3339)}
	return &pluginsdk.ToolResult{
		Target: p.Target, TargetKind: p.TargetKind,
		Summary:  fmt.Sprintf("Started backup %s of database %s, which expires at %s", backupID, databaseID, expire.Format(time.RFC3339)),
		After:    mustJSON(map[string]any{"backup": backupID, "state": backupStateCreating, "expire_time": expire.Format(time.RFC3339)}),
		Output:   mustJSON(out),
		Warnings: p.Warnings,
	}, nil
}

func (s *Source) read(ctx context.Context, b backend, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	instanceID, databaseID := req.StringParam("instance"), req.StringParam("database")
	target := config.assetMRN(typeDatabase, instanceID, databaseID)
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultListLimit
	}
	switch req.Tool {
	case toolDatabaseDDL:
		statements, err := b.DDL(ctx, instanceID, databaseID)
		if err != nil {
			return nil, fmt.Errorf("reading the DDL of %s/%s: %w", instanceID, databaseID, err)
		}
		return &pluginsdk.ToolResult{
			Target: target, TargetKind: targetDatabase,
			Summary: fmt.Sprintf("%d DDL statements define database %s", len(statements), databaseID),
			Output:  mustJSON(map[string]any{"database": databaseID, "statements": statements}),
			// DDL carries names, defaults and view SQL that anyone with schema rights wrote.
			Untrusted: true,
		}, nil

	case toolListOperations:
		ops, err := b.Operations(ctx, instanceID, databaseID)
		if err != nil {
			return nil, fmt.Errorf("listing the operations of %s/%s: %w", instanceID, databaseID, err)
		}
		sort.SliceStable(ops, func(i, j int) bool { return ops[i].StartTime.After(ops[j].StartTime) })
		if len(ops) > int(limit) {
			ops = ops[:limit]
		}
		items := make([]map[string]any, 0, len(ops))
		for _, op := range ops {
			m := map[string]any{"operation": op.ID, "type": op.Type, "done": op.Done}
			setTime(m, "start_time", op.StartTime)
			setTime(m, "end_time", op.EndTime)
			if op.Progress > 0 {
				m["progress_percent"] = op.Progress
			}
			if op.Error != "" {
				m["error"] = op.Error
			}
			if len(op.Statements) > 0 {
				m["statements"] = op.Statements
			}
			if op.Backup != "" {
				m["backup"] = op.Backup
			}
			items = append(items, m)
		}
		return &pluginsdk.ToolResult{
			Target: target, TargetKind: targetDatabase,
			Summary: fmt.Sprintf("Last %d operations on database %s", len(items), databaseID),
			Output:  mustJSON(map[string]any{"database": databaseID, "operations": items}),
			// Schema change operations quote the DDL someone submitted, and errors can quote it back.
			Untrusted: true,
		}, nil

	case toolListBackups:
		backups, err := b.Backups(ctx, instanceID, databaseID)
		if err != nil {
			return nil, fmt.Errorf("listing the backups of %s/%s: %w", instanceID, databaseID, err)
		}
		sort.SliceStable(backups, func(i, j int) bool { return backups[i].CreateTime.After(backups[j].CreateTime) })
		if len(backups) > int(limit) {
			backups = backups[:limit]
		}
		items := make([]map[string]any, 0, len(backups))
		for _, bk := range backups {
			m := map[string]any{"backup": bk.ID, "state": bk.State, "size_bytes": bk.SizeBytes}
			setTime(m, "create_time", bk.CreateTime)
			setTime(m, "expire_time", bk.ExpireTime)
			setTime(m, "version_time", bk.VersionTime)
			items = append(items, m)
		}
		return &pluginsdk.ToolResult{
			Target: target, TargetKind: targetDatabase,
			Summary: fmt.Sprintf("%d backups of database %s", len(items), databaseID),
			Output:  mustJSON(map[string]any{"database": databaseID, "backups": items}),
		}, nil
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func setTime(m map[string]any, key string, t time.Time) {
	if !t.IsZero() {
		m[key] = t.Format(time.RFC3339)
	}
}
