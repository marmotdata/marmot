package mssql

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	mssqldb "github.com/microsoft/go-mssqldb"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tools are fixed statements. Every name a request gives is looked up in the catalog with bind parameters before anything acts on it, and the comment and names reach the extended property procedures as bind parameters, so no request can change what a statement does. The reads take only catalog views and usage counters; the writes set and clear the MS_Description extended property on a table, view or column, which is where SQL Server keeps descriptions and how one written in Marmot goes back to the source.

// ToolsConfig limits what tools may change. Reads need no entry.
type ToolsConfig struct {
	CommentTables []string `json:"comment_tables,omitempty" label:"Tables whose descriptions tools may set" description:"Tables and views whose MS_Description and column descriptions tools may set, as database.schema.table patterns where each part may use * and ? wildcards, such as shop.sales.* for every table in shop's sales schema. Empty allows none."`
}

func (c *ToolsConfig) validate() error {
	for _, p := range c.CommentTables {
		parts := strings.Split(p, ".")
		if len(parts) != 3 || slices.Contains(parts, "") {
			return fmt.Errorf("tools.comment_tables: %q is not database.schema.table", p)
		}
		for _, part := range parts {
			if _, err := path.Match(part, ""); err != nil {
				return fmt.Errorf("tools.comment_tables: %q has a malformed pattern", p)
			}
		}
	}
	return nil
}

// allowsComment reports whether tools may set the descriptions of a table. Each part of a pattern is matched against one name, case-insensitively as SQL Server compares names under its usual collations, so a wildcard never spans a dot between names.
func (c *ToolsConfig) allowsComment(database, schema, table string) bool {
	names := []string{strings.ToLower(database), strings.ToLower(schema), strings.ToLower(table)}
	for _, p := range c.CommentTables {
		parts := strings.Split(strings.ToLower(p), ".")
		if len(parts) != 3 {
			continue
		}
		ok := true
		for i, part := range parts {
			if m, err := path.Match(part, names[i]); err != nil || !m {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// kindTable is the target kind of every tool and trigger, for policy to scope them by what they touch.
const kindTable pluginsdk.TargetKind = "mssql/table"

// Tool names, the same as the PostgreSQL plugin's so one task works against either.
const (
	toolTableStats       = "table_stats"
	toolIndexUsage       = "index_usage"
	toolSetTableComment  = "set_table_comment"
	toolSetColumnComment = "set_column_comment"
)

// maxCommentBytes bounds a description a tool writes. SQL Server holds an extended property value in at most 7,500 bytes of UTF-16, which any string of this many UTF-8 bytes fits.
const maxCommentBytes = 3750

// maxNameBytes bounds a name. A SQL Server name is at most 128 UTF-16 characters, at most 512 bytes of UTF-8.
const maxNameBytes = 512

// toolTimeout caps a tool call, and lockTimeoutMillis how long a write waits for a lock before giving up.
const (
	toolTimeout       = 30 * time.Second
	lockTimeoutMillis = 5000
)

var (
	databaseParam = pluginsdk.ToolParam{Name: "database", Description: "Database the table is in, as its database metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameBytes}
	schemaParam   = pluginsdk.ToolParam{Name: "schema", Description: "Schema the table is in, as its schema metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameBytes}
	tableParam    = pluginsdk.ToolParam{Name: "table", Description: "Table or view name, as its table_name metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameBytes}
	columnParam   = pluginsdk.ToolParam{Name: "column", Description: "Column name, exactly as the table's schema shows it", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameBytes}
	commentParam  = pluginsdk.ToolParam{Name: "comment", Description: "The description to set. Leave it out or empty to remove the description", Type: pluginsdk.ParamString, MaxLength: maxCommentBytes, Multiline: true}
)

// ToolSpecs is the plugin's tool manifest. The reads return a table's size and activity and its indexes' usage. The writes set a table's or a column's description, each its own inverse; none creates, drops or alters anything else or runs free-form SQL.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolTableStats, Version: 1,
			Title:         "Read a table's size and activity",
			Description:   "Returns a SQL Server table's row count and size, how often its indexes were sought, scanned, looked up and updated and when it was last read and written since the server last started, and when its statistics were last updated with how many rows changed since. The activity counters need VIEW SERVER STATE and restart with the server.",
			Targets:       []pluginsdk.TargetKind{kindTable},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, tableParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolIndexUsage, Version: 1,
			Title:         "Read how a table's indexes are used",
			Description:   "Returns each index on a SQL Server table with its type, key and included columns, size, whether it is unique, primary or disabled, and how many seeks, scans, lookups and updates have used it since the server last started, so unused indexes stand out. The usage counters need VIEW SERVER STATE.",
			Targets:       []pluginsdk.TargetKind{kindTable},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, tableParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSetTableComment, Version: 1,
			Title:         "Set a table's description",
			Description:   "Sets or removes the MS_Description extended property on a SQL Server table or view, for example to write a description from Marmot back to the source. The login needs ALTER on the table. Undone by setting the description it replaced.",
			Targets:       []pluginsdk.TargetKind{kindTable},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, tableParam, commentParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetTableComment,
		},
		{
			Name: toolSetColumnComment, Version: 1,
			Title:         "Set a column's description",
			Description:   "Sets or removes the MS_Description extended property on one column of a SQL Server table or view, for example to write a column description from Marmot back to the source. The login needs ALTER on the table. Undone by setting the description it replaced.",
			Targets:       []pluginsdk.TargetKind{kindTable},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, tableParam, columnParam, commentParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetColumnComment,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// errStale is returned when the description changed after the tool was planned.
	errStale = errors.New("the description changed since the tool was planned; plan it again")
	// errNoChange is returned when the description already reads as the tool would set it.
	errNoChange = errors.New("the description already reads that way, so there is nothing to change")
	// errNotFound is returned when the table or column does not exist or the login cannot see it.
	errNotFound = errors.New("not found, or the login cannot see it")
	// errOutOfScope is returned for a table outside tools.comment_tables.
	errOutOfScope = errors.New("is not in tools.comment_tables, so tools may not change its descriptions")
	// errNoPermission is returned when SQL Server refuses a change or a read for want of permission.
	errNoPermission = errors.New("SQL Server refused it for want of permission: setting a description needs ALTER on the table, and reading activity counters needs VIEW SERVER STATE")
	// errNotRestorable is returned when an undo could not carry the description being replaced.
	errNotRestorable = errors.New("the description it would replace cannot be carried by an undo, so the tool will not replace it")
)

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" and "not allowed here" apart from a fault without parsing messages.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok && status.Code(err) != codes.Unknown {
		return err
	}
	switch {
	case errors.Is(err, errStale), errors.Is(err, errNoChange), errors.Is(err, errNotRestorable):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope), errors.Is(err, errNoPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}

// permissionErrors are the SQL Server error numbers that mean the login lacks a permission: 229 and 230 deny an object or column, 297 and 300 a server or database permission, 1088 an object a statement names, and 15247 an extended property procedure.
var permissionErrors = map[int32]bool{229: true, 230: true, 297: true, 300: true, 1088: true, 15247: true}

// permissionError marks SQL Server's refusal for want of permission, so Marmot reports it as a missing permission rather than a fault.
func permissionError(err error) error {
	var sqlErr mssqldb.Error
	if errors.As(err, &sqlErr) && permissionErrors[sqlErr.Number] {
		return fmt.Errorf("%w (%v)", errNoPermission, err)
	}
	return err
}

// PlanTool previews a description change without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if !isCommentTool(req.Tool) {
		return nil, fmt.Errorf("tool %q only reads, so it has no plan", req.Tool)
	}
	if err := checkScope(config, req); err != nil {
		return nil, wireError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	db, err := openToolDB(ctx, config, req)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	c, err := readComment(ctx, db, req)
	if err != nil {
		return nil, wireError(err)
	}
	p, err := commentPlan(config, req, c)
	if err != nil {
		return nil, wireError(err)
	}
	return p, nil
}

// ExecuteTool runs a read, or a description change against the description its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if isCommentTool(req.Tool) {
		if err := checkScope(config, req); err != nil {
			return nil, wireError(err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	db, err := openToolDB(ctx, config, req)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	var result *pluginsdk.ToolResult
	switch req.Tool {
	case toolTableStats:
		result, err = tableStatsTool(ctx, db, config, req)
	case toolIndexUsage:
		result, err = indexUsageTool(ctx, db, config, req)
	case toolSetTableComment, toolSetColumnComment:
		result, err = setComment(ctx, db, config, req)
	default:
		err = fmt.Errorf("unknown tool %q", req.Tool)
	}
	return result, wireError(err)
}

func isCommentTool(tool string) bool {
	return tool == toolSetTableComment || tool == toolSetColumnComment
}

func checkScope(config *Config, req pluginsdk.ToolRequest) error {
	db, schema, table := req.StringParam("database"), req.StringParam("schema"), req.StringParam("table")
	if !config.Tools.allowsComment(db, schema, table) {
		return fmt.Errorf("table %s.%s in database %s %w", schema, table, db, errOutOfScope)
	}
	return nil
}

// openToolDB opens a one-connection pool on the database a request names, closed when the call ends. The task run that asked goes into the application name, so sys.dm_exec_sessions and audits show which run each change came from.
func openToolDB(ctx context.Context, config *Config, req pluginsdk.ToolRequest) (*sql.DB, error) {
	return openDBAs(ctx, config, req.StringParam("database"), applicationName(req.Origin))
}

// applicationName is "marmot" and the task run, within SQL Server's 128 characters. Serve has already held the origin to printable ASCII.
func applicationName(origin string) string {
	name := "marmot"
	if origin != "" {
		name += " " + origin
	}
	if len(name) > 128 {
		name = name[:128]
	}
	return name
}

// tableRef is a table or view a tool names, as the catalog holds it.
type tableRef struct {
	ObjectID int32
	// Type is U for a table and V for a view.
	Type string
}

// assetType is the asset type discovery gives the object.
func (r tableRef) assetType() string {
	if r.Type == "V" {
		return "View"
	}
	return "Table"
}

const objectQuery = `
	SELECT o.object_id, RTRIM(o.type)
	FROM sys.objects o
	JOIN sys.schemas s ON s.schema_id = o.schema_id
	WHERE s.name = @p1 AND o.name = @p2 AND o.type IN ('U', 'V')`

// lookupTable finds the table a request names, so a tool reports one that does not exist rather than an empty answer.
func lookupTable(ctx context.Context, q queryer, req pluginsdk.ToolRequest) (tableRef, error) {
	schema, table := req.StringParam("schema"), req.StringParam("table")
	var ref tableRef
	err := q.QueryRowContext(ctx, objectQuery, schema, table).Scan(&ref.ObjectID, &ref.Type)
	if errors.Is(err, sql.ErrNoRows) {
		return ref, fmt.Errorf("table %s.%s: %w", schema, table, errNotFound)
	}
	if err != nil {
		return ref, fmt.Errorf("looking up %s.%s: %w", schema, table, err)
	}
	return ref, nil
}

// queryer is a pool or a transaction.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// comment is a table's or column's description as the catalog holds it, with the ids that pin it to one object.
type comment struct {
	ObjectID int32   `json:"object_id"`
	Type     string  `json:"type"`
	ColumnID int32   `json:"column_id,omitempty"`
	Text     *string `json:"text"`
}

// readComment reads the description a request would replace, looking the table and column up by name so only an object that exists is ever named.
func readComment(ctx context.Context, q queryer, req pluginsdk.ToolRequest) (*comment, error) {
	ref, err := lookupTable(ctx, q, req)
	if err != nil {
		return nil, err
	}
	c := comment{ObjectID: ref.ObjectID, Type: ref.Type}
	if req.Tool == toolSetColumnComment {
		col := req.StringParam("column")
		err := q.QueryRowContext(ctx, `SELECT column_id FROM sys.columns WHERE object_id = @p1 AND name = @p2`, c.ObjectID, col).Scan(&c.ColumnID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("column %s of %s.%s: %w", col, req.StringParam("schema"), req.StringParam("table"), errNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("looking up column %s: %w", col, err)
		}
	}
	var value any
	err = q.QueryRowContext(ctx, `
		SELECT value FROM sys.extended_properties
		WHERE class = 1 AND major_id = @p1 AND minor_id = @p2 AND name = N'MS_Description'`, c.ObjectID, c.ColumnID).Scan(&value)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, fmt.Errorf("reading the description of %s: %w", label(req), err)
	default:
		if value != nil {
			text := sqlVariantString(value)
			c.Text = &text
		}
	}
	return &c, nil
}

// precondition binds an execution to the description a plan saw, as a digest of it and the ids of the object it is on, so a table dropped and created again under the same name does not match either.
func precondition(c *comment) string {
	data, err := json.Marshal(c)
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

// commentState is the Before or After of a description change; a missing description is null.
func commentState(text *string) json.RawMessage {
	return raw(map[string]any{"comment": text})
}

func label(req pluginsdk.ToolRequest) string {
	l := fmt.Sprintf("%s.%s in database %s", req.StringParam("schema"), req.StringParam("table"), req.StringParam("database"))
	if req.Tool == toolSetColumnComment {
		l = "column " + req.StringParam("column") + " of " + l
	}
	return l
}

func target(config *Config, req pluginsdk.ToolRequest, c *comment) string {
	return assetMRN(config, tableRef{Type: c.Type}.assetType(), req.StringParam("database"), req.StringParam("schema"), req.StringParam("table"))
}

// newComment is the description a request sets, nil to remove it.
func newComment(req pluginsdk.ToolRequest) *string {
	if s := req.StringParam("comment"); s != "" {
		return &s
	}
	return nil
}

func sameComment(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// undoRequest is the request that puts back the description c holds, or errNotRestorable when the manifest's bounds could not carry it, such as one with a carriage return or longer than maxCommentBytes.
func undoRequest(req pluginsdk.ToolRequest, c *comment) (*pluginsdk.ToolRequest, error) {
	params := map[string]any{}
	for _, k := range []string{"database", "schema", "table", "column"} {
		if v, ok := req.Params[k]; ok {
			params[k] = v
		}
	}
	if c.Text != nil {
		params["comment"] = *c.Text
	}
	i := slices.IndexFunc(ToolSpecs(), func(s pluginsdk.ToolSpec) bool { return s.Name == req.Tool })
	if err := pluginsdk.ValidateParams(ToolSpecs()[i], params); err != nil {
		return nil, errNotRestorable
	}
	return &pluginsdk.ToolRequest{Tool: req.Tool, Params: params}, nil
}

// propertyProcedure is the extended property procedure that turns one description into another: add where there was none, drop to remove one, update otherwise.
func propertyProcedure(from, to *string) string {
	switch {
	case from == nil:
		return "sys.sp_addextendedproperty"
	case to == nil:
		return "sys.sp_dropextendedproperty"
	}
	return "sys.sp_updateextendedproperty"
}

// commentCall is the procedure call a change makes, written out with its bind parameters for the plan's diff, and the arguments it binds.
func commentCall(req pluginsdk.ToolRequest, c *comment, to *string) (string, []any) {
	level1 := "TABLE"
	if c.Type == "V" {
		level1 = "VIEW"
	}
	proc := propertyProcedure(c.Text, to)
	stmt := "EXEC " + proc + " @name = N'MS_Description'"
	args := []any{}
	if to != nil {
		stmt += ", @value = @value"
		args = append(args, sql.Named("value", *to))
	}
	stmt += ", @level0type = N'SCHEMA', @level0name = @schema, @level1type = N'" + level1 + "', @level1name = @table"
	args = append(args, sql.Named("schema", req.StringParam("schema")), sql.Named("table", req.StringParam("table")))
	if req.Tool == toolSetColumnComment {
		stmt += ", @level2type = N'COLUMN', @level2name = @column"
		args = append(args, sql.Named("column", req.StringParam("column")))
	}
	return stmt, args
}

func commentPlan(config *Config, req pluginsdk.ToolRequest, c *comment) (*pluginsdk.ToolPlan, error) {
	to := newComment(req)
	if sameComment(c.Text, to) {
		return nil, errNoChange
	}
	if _, err := undoRequest(req, c); err != nil {
		return nil, err
	}
	stmt, _ := commentCall(req, c, to)
	summary := "Set the description on " + label(req)
	if to == nil {
		summary = "Remove the description on " + label(req)
	}
	return &pluginsdk.ToolPlan{
		Target: target(config, req, c), TargetKind: kindTable, Summary: summary,
		Before:       commentState(c.Text),
		After:        commentState(to),
		Diff:         stmt,
		Precondition: precondition(c),
	}, nil
}

// setComment re-reads the description and writes the new one in a single serializable transaction, so the description the precondition was checked against is the one replaced.
func setComment(ctx context.Context, db *sql.DB, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := db.ExecContext(ctx, fmt.Sprintf("SET LOCK_TIMEOUT %d", lockTimeoutMillis)); err != nil {
		return nil, fmt.Errorf("setting the lock timeout: %w", err)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, fmt.Errorf("starting a transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	c, err := readComment(ctx, tx, req)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if precondition(c) != req.Precondition {
		return nil, errStale
	}
	p, err := commentPlan(config, req, c)
	if err != nil {
		if errors.Is(err, errNoChange) || errors.Is(err, errNotRestorable) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	undo, err := undoRequest(req, c)
	if err != nil {
		return nil, err
	}
	stmt, args := commentCall(req, c, newComment(req))
	if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
		return nil, permissionError(fmt.Errorf("setting the description on %s: %w", label(req), err))
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing the description on %s: %w", label(req), err)
	}
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Set a SQL Server description")
	return &pluginsdk.ToolResult{
		Target: p.Target, TargetKind: kindTable, Summary: p.Summary,
		Before: p.Before, After: p.After, Undo: undo,
	}, nil
}

// tableStatsQuery reads a table's size from the allocation metadata, its activity from the index usage counters and its statistics' age, in one row. Views have no allocation or statistics of their own unless indexed, so their counts come back null.
const tableStatsQuery = `
	SELECT
	    (SELECT SUM(p.rows) FROM sys.partitions p WHERE p.object_id = @p1 AND p.index_id IN (0, 1)),
	    (SELECT SUM(a.total_pages) * 8192 FROM sys.partitions p JOIN sys.allocation_units a ON a.container_id = p.partition_id WHERE p.object_id = @p1),
	    (SELECT SUM(a.used_pages) * 8192 FROM sys.partitions p JOIN sys.allocation_units a ON a.container_id = p.partition_id WHERE p.object_id = @p1),
	    u.seeks, u.scans, u.lookups, u.updates, u.last_read, u.last_update,
	    st.last_updated, st.modified
	FROM (SELECT 1 AS one) x
	OUTER APPLY (
	    SELECT SUM(user_seeks) AS seeks, SUM(user_scans) AS scans, SUM(user_lookups) AS lookups, SUM(user_updates) AS updates,
	           MAX(r.last_read) AS last_read, MAX(last_user_update) AS last_update
	    FROM sys.dm_db_index_usage_stats us
	    CROSS APPLY (SELECT MAX(v) AS last_read FROM (VALUES (us.last_user_seek), (us.last_user_scan), (us.last_user_lookup)) AS t(v)) r
	    WHERE us.database_id = DB_ID() AND us.object_id = @p1
	) u
	OUTER APPLY (
	    SELECT MAX(sp.last_updated) AS last_updated, MAX(sp.modification_counter) AS modified
	    FROM sys.stats s
	    CROSS APPLY sys.dm_db_stats_properties(s.object_id, s.stats_id) sp
	    WHERE s.object_id = @p1
	) st`

func tableStatsTool(ctx context.Context, db *sql.DB, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ref, err := lookupTable(ctx, db, req)
	if err != nil {
		return nil, err
	}
	var (
		rows, reserved, used, seeks, scans, lookups, updates, modified sql.NullInt64
		lastRead, lastUpdate, statsUpdated                             sql.NullTime
	)
	err = db.QueryRowContext(ctx, tableStatsQuery, ref.ObjectID).Scan(
		&rows, &reserved, &used, &seeks, &scans, &lookups, &updates, &lastRead, &lastUpdate, &statsUpdated, &modified)
	if err != nil {
		return nil, permissionError(fmt.Errorf("reading statistics: %w", err))
	}
	out := map[string]any{
		"live_rows": nullInt(rows), "reserved_bytes": nullInt(reserved), "used_bytes": nullInt(used),
		"index_seeks": nullInt(seeks), "index_scans": nullInt(scans), "index_lookups": nullInt(lookups), "index_updates": nullInt(updates),
		"last_read": nullTime(lastRead), "last_write": nullTime(lastUpdate),
		"last_statistics_update": nullTime(statsUpdated), "rows_modified_since_statistics": nullInt(modified),
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: assetMRN(config, ref.assetType(), req.StringParam("database"), req.StringParam("schema"), req.StringParam("table")), TargetKind: kindTable,
		Summary: fmt.Sprintf("Size and activity of %s.%s", req.StringParam("schema"), req.StringParam("table")),
		Output:  data,
		// The counters restart with the server and the row counts are the allocation metadata's, not an exact count.
		Untrusted: true,
	}, nil
}

func nullInt(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

func nullTime(v sql.NullTime) any {
	if !v.Valid {
		return nil
	}
	return v.Time.UTC().Format(time.RFC3339)
}

type indexStat struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Keys     []string `json:"key_columns"`
	Included []string `json:"included_columns,omitempty"`
	Filter   string   `json:"filter,omitempty"`
	Unique   bool     `json:"unique"`
	Primary  bool     `json:"primary"`
	Disabled bool     `json:"disabled"`
	Size     int64    `json:"size_bytes"`
	Seeks    int64    `json:"seeks"`
	Scans    int64    `json:"scans"`
	Lookups  int64    `json:"lookups"`
	Updates  int64    `json:"updates"`
}

// maxIndexes caps how many indexes index_usage returns, well within the read output limit.
const maxIndexes = 200

const indexUsageQuery = `
	SELECT TOP (@p2) i.name, i.type_desc, i.is_unique, i.is_primary_key, i.is_disabled, i.filter_definition,
	       (SELECT STRING_AGG(CAST(c.name AS NVARCHAR(MAX)), NCHAR(31)) WITHIN GROUP (ORDER BY ic.key_ordinal)
	          FROM sys.index_columns ic JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
	         WHERE ic.object_id = i.object_id AND ic.index_id = i.index_id AND ic.is_included_column = 0 AND ic.key_ordinal > 0),
	       (SELECT STRING_AGG(CAST(c.name AS NVARCHAR(MAX)), NCHAR(31)) WITHIN GROUP (ORDER BY ic.index_column_id)
	          FROM sys.index_columns ic JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
	         WHERE ic.object_id = i.object_id AND ic.index_id = i.index_id AND ic.is_included_column = 1),
	       COALESCE((SELECT SUM(a.total_pages) * 8192 FROM sys.partitions p JOIN sys.allocation_units a ON a.container_id = p.partition_id
	                  WHERE p.object_id = i.object_id AND p.index_id = i.index_id), 0),
	       COALESCE(us.user_seeks, 0), COALESCE(us.user_scans, 0), COALESCE(us.user_lookups, 0), COALESCE(us.user_updates, 0)
	FROM sys.indexes i
	LEFT JOIN sys.dm_db_index_usage_stats us
	       ON us.database_id = DB_ID() AND us.object_id = i.object_id AND us.index_id = i.index_id
	WHERE i.object_id = @p1 AND i.type > 0
	ORDER BY i.name`

func indexUsageTool(ctx context.Context, db *sql.DB, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ref, err := lookupTable(ctx, db, req)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, indexUsageQuery, ref.ObjectID, maxIndexes+1)
	if err != nil {
		return nil, permissionError(fmt.Errorf("reading index usage: %w", err))
	}
	defer rows.Close()
	indexes := []indexStat{}
	for rows.Next() {
		var ix indexStat
		var name, filter, keys, included sql.NullString
		if err := rows.Scan(&name, &ix.Type, &ix.Unique, &ix.Primary, &ix.Disabled, &filter, &keys, &included,
			&ix.Size, &ix.Seeks, &ix.Scans, &ix.Lookups, &ix.Updates); err != nil {
			return nil, fmt.Errorf("reading index usage: %w", err)
		}
		ix.Name, ix.Filter = name.String, filter.String
		ix.Type = strings.ToLower(ix.Type)
		ix.Keys = splitList(keys.String)
		ix.Included = splitList(included.String)
		indexes = append(indexes, ix)
	}
	if err := rows.Err(); err != nil {
		return nil, permissionError(fmt.Errorf("reading index usage: %w", err))
	}
	out := map[string]any{"indexes": indexes}
	if len(indexes) > maxIndexes {
		out["indexes"], out["truncated"] = indexes[:maxIndexes], true
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: assetMRN(config, ref.assetType(), req.StringParam("database"), req.StringParam("schema"), req.StringParam("table")), TargetKind: kindTable,
		Summary: fmt.Sprintf("Usage of %d indexes on %s.%s", min(len(indexes), maxIndexes), req.StringParam("schema"), req.StringParam("table")),
		Output:  data,
		// Index names and filters are text people write.
		Untrusted: true,
	}, nil
}

// splitList splits a list STRING_AGG joined with the ASCII unit separator, a control character no ordinary name holds.
func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\x1f")
}
