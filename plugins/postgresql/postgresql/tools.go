package postgresql

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tools are fixed statements. Every name a request gives is looked up in the catalog with bind parameters and quoted before it reaches a statement, and a comment travels as a bind parameter, so no request can change what a statement does. The reads take only statistics views; the writes set and clear table and column comments, which is how a description written in Marmot goes back to the source.

// ToolsConfig limits what tools may change. Reads need no entry.
type ToolsConfig struct {
	CommentTables []string `json:"comment_tables,omitempty" label:"Tables whose comments tools may set" description:"Tables and views whose comment and column comments tools may set, as database.schema.table patterns where each part may use * and ? wildcards, such as shop.public.* for every table in shop's public schema. Empty allows none."`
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

// allowsComment reports whether tools may set the comments of a table. Each part of a pattern is matched against one name, so a wildcard never spans a dot between names.
func (c *ToolsConfig) allowsComment(database, schema, table string) bool {
	names := []string{database, schema, table}
	for _, p := range c.CommentTables {
		parts := strings.Split(p, ".")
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
const kindTable pluginsdk.TargetKind = "postgresql/table"

// Tool names.
const (
	toolTableStats       = "table_stats"
	toolIndexUsage       = "index_usage"
	toolSetTableComment  = "set_table_comment"
	toolSetColumnComment = "set_column_comment"
)

// maxCommentBytes bounds a comment a tool writes, and so the comment an undo can put back.
const maxCommentBytes = 8192

var (
	databaseParam = pluginsdk.ToolParam{Name: "database", Description: "Database the table is in, as its database metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 63}
	schemaParam   = pluginsdk.ToolParam{Name: "schema", Description: "Schema the table is in, as its schema metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 63}
	tableParam    = pluginsdk.ToolParam{Name: "table", Description: "Table or view name, as its table_name metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: 63}
	columnParam   = pluginsdk.ToolParam{Name: "column", Description: "Column name, exactly as the table's schema shows it", Type: pluginsdk.ParamString, Required: true, MaxLength: 63}
	commentParam  = pluginsdk.ToolParam{Name: "comment", Description: "The comment to set. Leave it out or empty to remove the comment", Type: pluginsdk.ParamString, MaxLength: maxCommentBytes, Multiline: true}
)

// ToolSpecs is the plugin's tool manifest. The reads return a table's row estimate, changes and vacuum times and its indexes' usage. The writes set a table's or a column's comment, each its own inverse; none creates, drops or alters anything else or runs free-form SQL.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolTableStats, Version: 1,
			Title:         "Read a table's row estimate, changes and last vacuum",
			Description:   "Returns PostgreSQL's cumulative statistics for a table: estimated live and dead rows, rows changed since the last analyze, sequential and index scans, rows inserted, updated and deleted, and when it was last vacuumed and analyzed. The counters are estimates and restart when statistics are reset.",
			Targets:       []pluginsdk.TargetKind{kindTable},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, tableParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolIndexUsage, Version: 1,
			Title:         "Read how a table's indexes are used",
			Description:   "Returns each index on a table with its definition, size, whether it is unique, primary or invalid, and how many scans have used it since statistics were last reset, so unused indexes stand out.",
			Targets:       []pluginsdk.TargetKind{kindTable},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, tableParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolSetTableComment, Version: 1,
			Title:         "Set a table's comment",
			Description:   "Sets or removes the comment on a table, view or materialized view in PostgreSQL, for example to write a description from Marmot back to the source. The database user must own the table. Undone by setting the comment it replaced.",
			Targets:       []pluginsdk.TargetKind{kindTable},
			Params:        []pluginsdk.ToolParam{databaseParam, schemaParam, tableParam, commentParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetTableComment,
		},
		{
			Name: toolSetColumnComment, Version: 1,
			Title:         "Set a column's comment",
			Description:   "Sets or removes the comment on one column of a table, view or materialized view in PostgreSQL, for example to write a column description from Marmot back to the source. The database user must own the table. Undone by setting the comment it replaced.",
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
	// errStale is returned when the comment changed after the tool was planned.
	errStale = errors.New("the comment changed since the tool was planned; plan it again")
	// errNoChange is returned when the comment already reads as the tool would set it.
	errNoChange = errors.New("the comment already reads that way, so there is nothing to change")
	// errNotFound is returned when the table or column does not exist or the user cannot see it.
	errNotFound = errors.New("not found, or the database user cannot see it")
	// errOutOfScope is returned for a table outside tools.comment_tables.
	errOutOfScope = errors.New("is not in tools.comment_tables, so tools may not change its comments")
	// errNotOwner is returned when PostgreSQL refuses the change for want of privilege.
	errNotOwner = errors.New("PostgreSQL refused it: the database user must own the table, or belong to the role that does, to set its comments")
	// errNotRestorable is returned when an undo could not carry the comment being replaced.
	errNotRestorable = errors.New("the comment it would replace cannot be carried by an undo, so the tool will not replace it")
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
	case errors.Is(err, errOutOfScope), errors.Is(err, errNotOwner):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}

// PlanTool previews a comment change without making it.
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
	pool, err := openToolPool(ctx, config, req)
	if err != nil {
		return nil, err
	}
	defer pool.Close()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("starting a transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := useOwnNames(ctx, tx); err != nil {
		return nil, err
	}
	c, err := readComment(ctx, tx, req)
	if err != nil {
		return nil, wireError(err)
	}
	p, _, err := commentPlan(ctx, tx, config, req, c)
	if err != nil {
		return nil, wireError(err)
	}
	return p, nil
}

// ExecuteTool runs a read, or a comment change against the comment its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if !isCommentTool(req.Tool) {
		pool, err := openToolPool(ctx, config, req)
		if err != nil {
			return nil, err
		}
		defer pool.Close()
		var result *pluginsdk.ToolResult
		err = readOnly(ctx, pool, func(tx pgx.Tx) error {
			err := useOwnNames(ctx, tx)
			if err != nil {
				return err
			}
			switch req.Tool {
			case toolTableStats:
				result, err = tableStats(ctx, tx, config, req)
			case toolIndexUsage:
				result, err = indexUsage(ctx, tx, config, req)
			default:
				err = fmt.Errorf("unknown tool %q", req.Tool)
			}
			return err
		})
		return result, wireError(err)
	}

	if err := checkScope(config, req); err != nil {
		return nil, wireError(err)
	}
	pool, err := openToolPool(ctx, config, req)
	if err != nil {
		return nil, err
	}
	defer pool.Close()
	result, err := setComment(ctx, pool, config, req)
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

// openToolPool opens a one-connection pool to the database a request names, closed when the call ends. The task run that asked goes into application_name, so pg_stat_activity and the server log show which run each change came from.
func openToolPool(ctx context.Context, config *Config, req pluginsdk.ToolRequest) (*pgxpool.Pool, error) {
	connURL := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(config.User, config.Password),
		Host:     config.Host + ":" + strconv.Itoa(config.Port),
		Path:     "/" + req.StringParam("database"),
		RawQuery: url.Values{"sslmode": {config.SSLMode}}.Encode(),
	}
	poolConfig, err := pgxpool.ParseConfig(connURL.String())
	if err != nil {
		return nil, fmt.Errorf("parsing connection string: %w", err)
	}
	poolConfig.MaxConns = 1
	poolConfig.ConnConfig.RuntimeParams["application_name"] = applicationName(req.Origin)
	poolConfig.ConnConfig.RuntimeParams["statement_timeout"] = "30000"
	poolConfig.ConnConfig.RuntimeParams["lock_timeout"] = "5000"
	config.signIn(ctx, poolConfig)

	timeoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(timeoutCtx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("creating connection pool: %w", err)
	}
	if err := pool.Ping(timeoutCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connecting to PostgreSQL: %w", err)
	}
	return pool, nil
}

// applicationName is "marmot" and the task run, within PostgreSQL's 63 bytes. Serve has already held the origin to printable ASCII.
func applicationName(origin string) string {
	name := "marmot"
	if origin != "" {
		name += " " + origin
	}
	if len(name) > 63 {
		name = name[:63]
	}
	return name
}

// comment is a table's or column's comment as the catalog holds it, with the ids that pin it to one object.
type comment struct {
	OID     uint32  `json:"oid"`
	RelKind string  `json:"relkind"`
	AttNum  int16   `json:"attnum,omitempty"`
	Text    *string `json:"text"`
}

const relationQuery = `
	SELECT c.oid, c.relkind::text
	FROM pg_catalog.pg_class c
	JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
	WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind IN ('r', 'p', 'v', 'm', 'f')`

// readComment reads the comment a request would replace, looking the table and column up by name so only an object that exists is ever named in a statement.
func readComment(ctx context.Context, q pgx.Tx, req pluginsdk.ToolRequest) (*comment, error) {
	schema, table := req.StringParam("schema"), req.StringParam("table")
	var c comment
	err := q.QueryRow(ctx, relationQuery, schema, table).Scan(&c.OID, &c.RelKind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("table %s.%s: %w", schema, table, errNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("looking up %s.%s: %w", schema, table, err)
	}
	if req.Tool == toolSetColumnComment {
		col := req.StringParam("column")
		err := q.QueryRow(ctx, `
			SELECT attnum FROM pg_catalog.pg_attribute
			WHERE attrelid = $1 AND attname = $2 AND attnum > 0 AND NOT attisdropped`, c.OID, col).Scan(&c.AttNum)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("column %s of %s.%s: %w", col, schema, table, errNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("looking up column %s of %s.%s: %w", col, schema, table, err)
		}
	}
	if err := q.QueryRow(ctx, `SELECT pg_catalog.col_description($1, $2)`, c.OID, int32(c.AttNum)).Scan(&c.Text); err != nil {
		return nil, fmt.Errorf("reading the comment of %s.%s: %w", schema, table, err)
	}
	return &c, nil
}

// precondition binds an execution to the comment a plan saw, as a digest of it and the ids of the object it is on, so a table dropped and created again under the same name does not match either.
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

// commentState is the Before or After of a comment change; a missing comment is null.
func commentState(text *string) json.RawMessage {
	return raw(map[string]any{"comment": text})
}

// commentKeyword is the object word COMMENT needs for each relation kind; COMMENT ON TABLE refuses a view.
var commentKeyword = map[string]string{"r": "TABLE", "p": "TABLE", "v": "VIEW", "m": "MATERIALIZED VIEW", "f": "FOREIGN TABLE"}

// commentStatement has PostgreSQL write the COMMENT statement for a request: format's %I quotes each name and %L the comment, so the server's own quoting applies, and COMMENT, which takes no bind parameters, still never runs text a request supplied unquoted.
func commentStatement(ctx context.Context, q pgx.Tx, req pluginsdk.ToolRequest, c *comment, text *string) (string, error) {
	var stmt string
	var err error
	if req.Tool == toolSetColumnComment {
		err = q.QueryRow(ctx, `SELECT pg_catalog.format('COMMENT ON COLUMN %I.%I.%I IS %L', $1::text, $2::text, $3::text, $4::text)`,
			req.StringParam("schema"), req.StringParam("table"), req.StringParam("column"), text).Scan(&stmt)
	} else {
		keyword, ok := commentKeyword[c.RelKind]
		if !ok {
			return "", fmt.Errorf("%s has relation kind %q, which takes no comment through a tool", label(req), c.RelKind)
		}
		err = q.QueryRow(ctx, `SELECT pg_catalog.format('COMMENT ON `+keyword+` %I.%I IS %L', $1::text, $2::text, $3::text)`,
			req.StringParam("schema"), req.StringParam("table"), text).Scan(&stmt)
	}
	if err != nil {
		return "", fmt.Errorf("writing the COMMENT statement for %s: %w", label(req), err)
	}
	return stmt, nil
}

func label(req pluginsdk.ToolRequest) string {
	l := fmt.Sprintf("%s.%s in database %s", req.StringParam("schema"), req.StringParam("table"), req.StringParam("database"))
	if req.Tool == toolSetColumnComment {
		l = "column " + req.StringParam("column") + " of " + l
	}
	return l
}

// assetTypeFor is the asset type discovery gives a relation kind, so a tool targets the asset the catalog holds.
func assetTypeFor(relkind string) string {
	switch relkind {
	case "v", "m":
		return "View"
	}
	return "Table"
}

func target(config *Config, req pluginsdk.ToolRequest, c *comment) string {
	return assetMRN(config, assetTypeFor(c.RelKind), req.StringParam("database"), req.StringParam("schema"), req.StringParam("table"))
}

// newComment is the comment a request sets, nil to remove it. PostgreSQL treats an empty comment as none.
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

// undoRequest is the request that puts back the comment c holds, or errNotRestorable when the manifest's bounds could not carry it, such as a comment with a carriage return or longer than maxCommentBytes.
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

func commentPlan(ctx context.Context, q pgx.Tx, config *Config, req pluginsdk.ToolRequest, c *comment) (*pluginsdk.ToolPlan, string, error) {
	to := newComment(req)
	if sameComment(c.Text, to) {
		return nil, "", errNoChange
	}
	if _, err := undoRequest(req, c); err != nil {
		return nil, "", err
	}
	stmt, err := commentStatement(ctx, q, req, c, to)
	if err != nil {
		return nil, "", err
	}
	summary := "Set the comment on " + label(req)
	if to == nil {
		summary = "Remove the comment on " + label(req)
	}
	return &pluginsdk.ToolPlan{
		Target: target(config, req, c), TargetKind: kindTable, Summary: summary,
		Before:       commentState(c.Text),
		After:        commentState(to),
		Diff:         stmt,
		Precondition: precondition(c),
	}, stmt, nil
}

// setComment re-reads the comment and writes the new one in a single transaction. On a table it first takes the SHARE UPDATE EXCLUSIVE lock COMMENT itself takes, which the owner may always take, so no other comment can land between the check and the write. LOCK TABLE refuses materialized views and would also lock a view's base tables, so on views and materialized views the check runs immediately before the write in the same transaction.
func setComment(ctx context.Context, pool *pgxpool.Pool, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("starting a transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := useOwnNames(ctx, tx); err != nil {
		return nil, err
	}
	c, err := readComment(ctx, tx, req)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if c.RelKind == "r" || c.RelKind == "p" {
		rel := pgx.Identifier{req.StringParam("schema"), req.StringParam("table")}.Sanitize()
		if _, err := tx.Exec(ctx, "LOCK TABLE ONLY "+rel+" IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
			return nil, privilegeError(fmt.Errorf("locking %s: %w", label(req), err))
		}
		if c, err = readComment(ctx, tx, req); err != nil {
			return nil, err
		}
	}
	if precondition(c) != req.Precondition {
		return nil, errStale
	}
	p, stmt, err := commentPlan(ctx, tx, config, req, c)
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
	// The database's event triggers run with it and find their names as they do for anyone else
	if _, err := tx.Exec(ctx, "SET LOCAL search_path TO DEFAULT"); err != nil {
		return nil, fmt.Errorf("setting the search path: %w", err)
	}
	if _, err := tx.Exec(ctx, stmt); err != nil {
		return nil, privilegeError(fmt.Errorf("setting the comment on %s: %w", label(req), err))
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing the comment on %s: %w", label(req), err)
	}
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Set a PostgreSQL comment")
	return &pluginsdk.ToolResult{
		Target: p.Target, TargetKind: kindTable, Summary: p.Summary,
		Before: p.Before, After: p.After, Undo: undo,
	}, nil
}

// privilegeError marks PostgreSQL's insufficient_privilege refusal, so Marmot reports it as a missing permission rather than a fault.
func privilegeError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42501" {
		return fmt.Errorf("%w (%v)", errNotOwner, err)
	}
	return err
}

// lookupTable finds a table for a read tool, so a read reports a table that does not exist rather than an empty answer.
func lookupTable(ctx context.Context, tx pgx.Tx, config *Config, req pluginsdk.ToolRequest) (uint32, string, error) {
	schema, table := req.StringParam("schema"), req.StringParam("table")
	var oid uint32
	var relkind string
	err := tx.QueryRow(ctx, relationQuery, schema, table).Scan(&oid, &relkind)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", fmt.Errorf("table %s.%s: %w", schema, table, errNotFound)
	}
	if err != nil {
		return 0, "", fmt.Errorf("looking up %s.%s: %w", schema, table, err)
	}
	return oid, assetMRN(config, assetTypeFor(relkind), req.StringParam("database"), schema, table), nil
}

func tableStats(ctx context.Context, tx pgx.Tx, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	oid, mrn, err := lookupTable(ctx, tx, config, req)
	if err != nil {
		return nil, err
	}
	var (
		live, dead, modified, seqScans, inserted, updated, deleted int64
		idxScans                                                   *int64
		vacuumed, autovacuumed, analyzed, autoanalyzed             *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT n_live_tup, n_dead_tup, n_mod_since_analyze, seq_scan, idx_scan,
		       n_tup_ins, n_tup_upd, n_tup_del,
		       last_vacuum, last_autovacuum, last_analyze, last_autoanalyze
		FROM pg_catalog.pg_stat_user_tables WHERE relid = $1`, oid).Scan(
		&live, &dead, &modified, &seqScans, &idxScans, &inserted, &updated, &deleted,
		&vacuumed, &autovacuumed, &analyzed, &autoanalyzed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%s.%s has no table statistics, as views do not: %w", req.StringParam("schema"), req.StringParam("table"), errNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading statistics: %w", err)
	}
	out := map[string]any{
		"live_rows": live, "dead_rows": dead, "rows_modified_since_analyze": modified,
		"sequential_scans": seqScans, "index_scans": idxScans,
		"rows_inserted": inserted, "rows_updated": updated, "rows_deleted": deleted,
		"last_vacuum": vacuumed, "last_autovacuum": autovacuumed, "last_analyze": analyzed, "last_autoanalyze": autoanalyzed,
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: mrn, TargetKind: kindTable,
		Summary: fmt.Sprintf("Row estimate, changes and last vacuum of %s.%s", req.StringParam("schema"), req.StringParam("table")),
		Output:  data,
		// The counters are estimates PostgreSQL keeps, not exact counts.
		Untrusted: true,
	}, nil
}

type indexStat struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
	Unique     bool   `json:"unique"`
	Primary    bool   `json:"primary"`
	Valid      bool   `json:"valid"`
	SizeBytes  int64  `json:"size_bytes"`
	Scans      int64  `json:"scans"`
	TuplesRead int64  `json:"tuples_read"`
	Fetched    int64  `json:"tuples_fetched"`
}

// maxIndexes caps how many indexes index_usage returns, well within the read output limit.
const maxIndexes = 200

func indexUsage(ctx context.Context, tx pgx.Tx, config *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	oid, mrn, err := lookupTable(ctx, tx, config, req)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		SELECT s.indexrelname, `+shown(`pg_catalog.pg_get_indexdef(i.indexrelid)`)+`, i.indisunique, i.indisprimary, i.indisvalid,
		       pg_catalog.pg_relation_size(i.indexrelid), s.idx_scan, s.idx_tup_read, s.idx_tup_fetch
		FROM pg_catalog.pg_index i
		JOIN pg_catalog.pg_stat_user_indexes s ON s.indexrelid = i.indexrelid
		WHERE i.indrelid = $1
		ORDER BY s.indexrelname
		LIMIT $2`, oid, maxIndexes+1)
	if err != nil {
		return nil, fmt.Errorf("reading index statistics: %w", err)
	}
	defer rows.Close()
	indexes := []indexStat{}
	for rows.Next() {
		var ix indexStat
		if err := rows.Scan(&ix.Name, &ix.Definition, &ix.Unique, &ix.Primary, &ix.Valid, &ix.SizeBytes, &ix.Scans, &ix.TuplesRead, &ix.Fetched); err != nil {
			return nil, fmt.Errorf("reading index statistics: %w", err)
		}
		indexes = append(indexes, ix)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading index statistics: %w", err)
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
		Target: mrn, TargetKind: kindTable,
		Summary: fmt.Sprintf("Usage of %d indexes on %s.%s", min(len(indexes), maxIndexes), req.StringParam("schema"), req.StringParam("table")),
		Output:  data,
		// Index definitions carry expressions and names people write.
		Untrusted: true,
	}, nil
}
