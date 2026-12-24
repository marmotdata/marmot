package databricks

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// errReadOnly refuses a statement that is not a single read.
var errReadOnly = errors.New("only a single read statement (SELECT, WITH, VALUES or TABLE) can run through Marmot")

// errNoWarehouse is returned when a query, preview or system table read is asked for without a warehouse.
var errNoWarehouse = errors.New("no SQL warehouse is configured: set warehouse_id to run queries and data previews")

// previewRows is how many rows a data preview shows.
const previewRows = 20

// pollInterval is how long the plugin waits between checks on a statement still running.
const pollInterval = time.Second

// The Statement Execution API's objects, as far as the plugin reads them.

type statementResponse struct {
	StatementID string             `json:"statement_id"`
	Status      statementStatus    `json:"status"`
	Manifest    *statementManifest `json:"manifest"`
	Result      *resultData        `json:"result"`
}

type statementStatus struct {
	State string `json:"state"`
	Error *struct {
		ErrorCode string `json:"error_code"`
		Message   string `json:"message"`
	} `json:"error"`
}

type statementManifest struct {
	Format string `json:"format"`
	Schema struct {
		Columns []struct {
			Name     string `json:"name"`
			TypeText string `json:"type_text"`
			TypeName string `json:"type_name"`
			Position int    `json:"position"`
		} `json:"columns"`
	} `json:"schema"`
	TotalChunkCount int  `json:"total_chunk_count"`
	Truncated       bool `json:"truncated"`
}

type resultData struct {
	ChunkIndex     int     `json:"chunk_index"`
	DataArray      [][]any `json:"data_array"`
	NextChunkIndex *int    `json:"next_chunk_index"`
}

// statementRunner runs statements on one warehouse.
type statementRunner struct {
	client      *client
	warehouseID string
}

// run executes a statement and calls rows with each chunk of rows, the columns first. It waits for the statement to finish, cancels it if ctx ends first, and stops after maxRows when that is set.
func (r *statementRunner) run(ctx context.Context, statement string, maxRows int64, columns func([]pluginsdk.QueryColumn) error, rows func([][]any) error) error {
	if r.warehouseID == "" {
		return errNoWarehouse
	}
	body := map[string]any{
		"warehouse_id":    r.warehouseID,
		"statement":       statement,
		"wait_timeout":    "30s",
		"on_wait_timeout": "CONTINUE",
		"disposition":     "INLINE",
		"format":          "JSON_ARRAY",
	}
	if maxRows > 0 {
		body["row_limit"] = maxRows
	}
	var resp statementResponse
	if err := r.client.post(ctx, "/api/2.0/sql/statements", body, &resp); err != nil {
		return fmt.Errorf("submitting statement: %w", err)
	}

	for resp.Status.State == "PENDING" || resp.Status.State == "RUNNING" {
		if err := r.client.sleep(ctx, pollInterval); err != nil {
			r.cancel(resp.StatementID)
			return err
		}
		next := statementResponse{}
		if err := r.client.get(ctx, "/api/2.0/sql/statements/"+url.PathEscape(resp.StatementID), nil, &next); err != nil {
			r.cancel(resp.StatementID)
			return fmt.Errorf("checking statement: %w", err)
		}
		resp = next
	}
	switch resp.Status.State {
	case "SUCCEEDED":
	case "FAILED":
		if resp.Status.Error != nil {
			return fmt.Errorf("statement failed (%s): %s", resp.Status.Error.ErrorCode, resp.Status.Error.Message)
		}
		return errors.New("statement failed")
	default:
		return fmt.Errorf("statement ended %s", resp.Status.State)
	}
	if resp.Manifest == nil {
		return errors.New("statement succeeded without a result manifest")
	}

	cols := make([]pluginsdk.QueryColumn, len(resp.Manifest.Schema.Columns))
	for i, c := range resp.Manifest.Schema.Columns {
		cols[i] = pluginsdk.QueryColumn{Name: c.Name, Type: strings.ToLower(c.TypeText)}
	}
	if err := columns(cols); err != nil {
		return err
	}

	var sent int64
	result := resp.Result
	for result != nil {
		batch := result.DataArray
		if maxRows > 0 && sent+int64(len(batch)) > maxRows {
			batch = batch[:maxRows-sent]
		}
		if len(batch) > 0 {
			if err := rows(batch); err != nil {
				return err
			}
			sent += int64(len(batch))
		}
		if result.NextChunkIndex == nil || (maxRows > 0 && sent >= maxRows) {
			return nil
		}
		next := resultData{}
		path := "/api/2.0/sql/statements/" + url.PathEscape(resp.StatementID) + "/result/chunks/" + strconv.Itoa(*result.NextChunkIndex)
		if err := r.client.get(ctx, path, nil, &next); err != nil {
			return fmt.Errorf("reading result chunk %d: %w", *result.NextChunkIndex, err)
		}
		result = &next
	}
	return nil
}

// all runs a statement and returns every row as strings, nulls as "". It is for the plugin's own fixed queries, such as the lineage system tables.
func (r *statementRunner) all(ctx context.Context, statement string) ([][]string, error) {
	var out [][]string
	err := r.run(ctx, statement, 0, func([]pluginsdk.QueryColumn) error { return nil }, func(rows [][]any) error {
		for _, row := range rows {
			values := make([]string, len(row))
			for i, v := range row {
				if v != nil {
					values[i] = fmt.Sprint(v)
				}
			}
			out = append(out, values)
		}
		return nil
	})
	return out, err
}

// cancel asks the warehouse to stop a statement the plugin no longer waits for. It runs on its own short context, since the caller's has usually ended.
func (r *statementRunner) cancel(statementID string) {
	if statementID == "" {
		return
	}
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	if err := r.client.post(ctx, "/api/2.0/sql/statements/"+url.PathEscape(statementID)+"/cancel", nil, nil); err != nil {
		log.Warn().Err(err).Str("statement_id", statementID).Msg("Failed to cancel a Databricks statement")
	}
}

// queryRunner builds a runner from a raw config. The query path never reads the Source's config, which another call may be rewriting.
func (s *Source) queryRunner(ctx context.Context, rawConfig pluginsdk.RawConfig) (*statementRunner, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if config.WarehouseID == "" {
		return nil, errNoWarehouse
	}
	c, err := s.newClient(ctx, config, rawConfig, "")
	if err != nil {
		return nil, err
	}
	return &statementRunner{client: c, warehouseID: config.WarehouseID}, nil
}

// PlanQuery refuses anything but a single read and otherwise returns no plan, without calling the workspace. Databricks has no side-effect-free way to list what a statement reads, so Marmot checks the caller's access to the whole source.
func (s *Source) PlanQuery(_ context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	if !isReadStatement(req.Statement) {
		return nil, errReadOnly
	}
	if _, err := parseConfig(rawConfig); err != nil {
		return nil, err
	}
	return nil, nil
}

// ExecuteQuery runs a read on the configured warehouse and streams its rows back, the first chunk carrying the columns. The warehouse runs as the plugin's principal, so grant it SELECT and nothing that writes.
func (s *Source) ExecuteQuery(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	if !isReadStatement(req.Statement) {
		return errReadOnly
	}
	runner, err := s.queryRunner(ctx, rawConfig)
	if err != nil {
		return err
	}
	first := true
	var columns []pluginsdk.QueryColumn
	err = runner.run(ctx, req.Statement, req.MaxRows,
		func(cols []pluginsdk.QueryColumn) error { columns = cols; return nil },
		func(rows [][]any) error {
			chunk := pluginsdk.QueryResultChunk{Rows: rows}
			if first {
				chunk.Columns, first = columns, false
			}
			return emit(chunk)
		})
	if err != nil {
		return err
	}
	if first {
		// No rows: the columns still reach the host.
		return emit(pluginsdk.QueryResultChunk{Columns: columns})
	}
	return nil
}

// FetchSampleData returns the first rows of a table or view for its preview.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil || a.Metadata == nil {
		return nil, nil, errors.New("asset or asset metadata is nil")
	}
	if a.Type != "Table" && a.Type != "View" {
		return nil, nil, fmt.Errorf("only tables and views have a data preview, not %s assets", a.Type)
	}
	catalog, _ := a.Metadata["catalog"].(string)
	schema, _ := a.Metadata["schema"].(string)
	table, _ := a.Metadata["table_name"].(string)
	if catalog == "" || schema == "" || table == "" {
		return nil, nil, errors.New("could not determine the table's catalog, schema and name from its metadata")
	}
	runner, err := s.queryRunner(ctx, rawConfig)
	if err != nil {
		return nil, nil, err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	statement := fmt.Sprintf("SELECT * FROM %s.%s.%s LIMIT %d", quoteIdentifier(catalog), quoteIdentifier(schema), quoteIdentifier(table), previewRows)
	var names []string
	var rows [][]any
	err = runner.run(fetchCtx, statement, previewRows,
		func(cols []pluginsdk.QueryColumn) error {
			for _, c := range cols {
				names = append(names, c.Name)
			}
			return nil
		},
		func(batch [][]any) error { rows = append(rows, batch...); return nil })
	if err != nil {
		return nil, nil, fmt.Errorf("previewing %s.%s.%s: %w", catalog, schema, table, err)
	}
	return names, rows, nil
}

// quoteIdentifier quotes a Databricks SQL identifier in backticks, doubling any backtick inside it.
func quoteIdentifier(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// readKeywords are the statements that only read.
var readKeywords = map[string]bool{"select": true, "with": true, "values": true, "table": true}

// writeKeywords start a statement that changes something. A read may not name one outside literals and comments, since Databricks lets a WITH clause lead into an INSERT; an identifier spelt the same must be quoted in backticks.
var writeKeywords = map[string]bool{
	"insert": true, "update": true, "delete": true, "merge": true, "create": true, "drop": true, "alter": true,
	"truncate": true, "grant": true, "revoke": true, "optimize": true, "vacuum": true, "copy": true, "msck": true,
	"call": true, "restore": true, "repair": true,
}

// isReadStatement reports whether a statement is a single read: its first word, after comments and opening parentheses, is a read keyword, and no word outside literals, quoted identifiers and comments is a write keyword. A second statement after a semicolon is refused, so a read cannot carry a write with it.
func isReadStatement(statement string) bool {
	words, ok := scanStatement(statement)
	if !ok || len(words) == 0 || !readKeywords[words[0]] {
		return false
	}
	for _, w := range words {
		if writeKeywords[w] {
			return false
		}
	}
	return true
}

// loneReturn finds a carriage return that is not part of a line's end. Engines differ in whether one ends a comment, so a comment that has one cannot be read for certain.
var loneReturn = regexp.MustCompile(`\r[^\n]`)

// rawString is what stands before the quote of a string whose backslashes are plain characters.
var rawString = regexp.MustCompile(`(?:^|\W)[rR]$`)

// scanStatement returns the lower-cased words of a statement outside string literals, quoted identifiers and comments, and false when it holds a semicolon other than trailing ones or cannot be read, such as one with an unterminated literal.
func scanStatement(statement string) ([]string, bool) {
	s := strings.TrimRight(statement, " \t\r\n;")
	var words []string
	isLetter := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' }
	for i := 0; i < len(s); i++ {
		switch {
		case strings.HasPrefix(s[i:], "--"):
			end := strings.IndexByte(s[i:], '\n')
			if end < 0 {
				end = len(s) - i
			}
			if comment := s[i : i+end]; loneReturn.MatchString(s[i:min(i+end+1, len(s))]) || strings.HasSuffix(strings.TrimSuffix(comment, "\r"), `\`) {
				// A backslash at the end of a line takes the comment on to the next
				return nil, false
			}
			i += end
		case strings.HasPrefix(s[i:], "/*"):
			end := strings.Index(s[i+2:], "*/")
			if end < 0 || strings.Contains(s[i+2:i+2+end], "/*") {
				// Comments nest
				return nil, false
			}
			i += end + 3
		case s[i] == '\'' || s[i] == '"' || s[i] == '`':
			quote := s[i]
			raw := rawString.MatchString(s[max(i-2, 0):i])
			closed := false
			for i++; i < len(s); i++ {
				if raw && s[i] == '\\' && i+1 < len(s) && s[i+1] == quote {
					// It is no escape there, and whether it can stand before a quote depends on the runtime
					return nil, false
				}
				if s[i] == '\\' && quote != '`' {
					i++
					continue
				}
				if s[i] == quote {
					closed = true
					break
				}
			}
			if !closed {
				return nil, false
			}
		case s[i] == ';':
			return nil, false
		case isLetter(s[i]):
			j := i
			for j < len(s) && (isLetter(s[j]) || s[j] >= '0' && s[j] <= '9') {
				j++
			}
			words = append(words, strings.ToLower(s[i:j]))
			i = j - 1
		}
	}
	return words, true
}
