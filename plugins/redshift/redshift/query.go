package redshift

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/service/redshiftdata/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Data queries run through the Data API, which takes one statement per call and has no read-only transaction to wrap it in. So a statement is accepted only when it is a single SELECT or WITH query that names no keyword that writes, checked outside string literals, quoted names and comments. The database user's own privileges remain the hard boundary: give the plugin a user that can only read.

const (
	executeChunkRows = 500
	sampleRows       = 20
)

var errReadOnly = errors.New("only a single SELECT or WITH query can run through Marmot")

// writeKeywords are words that make a statement change something, refused anywhere in a query, as in a data-modifying WITH clause. INTO catches SELECT INTO, which creates a table.
var writeKeywords = map[string]bool{
	"insert": true, "update": true, "delete": true, "merge": true, "into": true, "create": true, "drop": true, "alter": true,
	"truncate": true, "grant": true, "revoke": true, "copy": true, "unload": true, "call": true,
}

// checkReadOnly accepts a single SELECT or WITH query and refuses anything else.
func checkReadOnly(statement string) error {
	words, multiple, err := scanSQL(statement)
	if err != nil {
		return err
	}
	if len(words) == 0 || (words[0] != "select" && words[0] != "with") {
		return errReadOnly
	}
	if multiple {
		return fmt.Errorf("%w: it holds more than one statement", errReadOnly)
	}
	for _, w := range words {
		if writeKeywords[w] {
			return fmt.Errorf("%w: it uses %s", errReadOnly, strings.ToUpper(w))
		}
	}
	return nil
}

// scanSQL returns the lower-cased bare words of a statement outside comments, string literals and quoted names, and whether anything but space and comments follows a semicolon. One trailing semicolon is allowed.
func scanSQL(s string) (words []string, multiple bool, err error) {
	rs := []rune(s)
	n := len(rs)
	semicolon := false
	// seen marks something other than space or a comment, which after a semicolon is a second statement.
	seen := func() {
		if semicolon {
			multiple = true
		}
	}
	for i := 0; i < n; {
		c := rs[i]
		switch {
		case c == '-' && i+1 < n && rs[i+1] == '-':
			for i < n && rs[i] != '\n' && rs[i] != '\r' {
				i++
			}
		case c == '/' && i+1 < n && rs[i+1] == '*':
			j := i + 2
			for j+1 < n && (rs[j] != '*' || rs[j+1] != '/') {
				if rs[j] == '/' && rs[j+1] == '*' {
					return nil, false, fmt.Errorf("%w: a comment inside a comment", errReadOnly)
				}
				j++
			}
			if j+1 >= n {
				return nil, false, fmt.Errorf("%w: unterminated comment", errReadOnly)
			}
			i = j + 2
		case c == '\'' || c == '"':
			seen()
			j := i + 1
			for {
				if j >= n {
					return nil, false, fmt.Errorf("%w: unterminated quote", errReadOnly)
				}
				if rs[j] == c {
					if j+1 < n && rs[j+1] == c {
						j += 2
						continue
					}
					break
				}
				if c == '\'' && rs[j] == '\\' {
					j++
				}
				j++
			}
			i = j + 1
		case c == '$':
			// A dollar-quoted string, $tag$...$tag$, is refused rather than parsed: queries have no need of one.
			return nil, false, fmt.Errorf("%w: dollar quoting is not accepted", errReadOnly)
		case c == ';':
			seen()
			semicolon = true
			i++
		case unicode.IsSpace(c):
			i++
		case unicode.IsLetter(c) || c == '_':
			seen()
			j := i
			for j < n && (unicode.IsLetter(rs[j]) || unicode.IsDigit(rs[j]) || rs[j] == '_' || rs[j] == '$') {
				j++
			}
			words = append(words, strings.ToLower(string(rs[i:j])))
			i = j
		default:
			seen()
			i++
		}
	}
	return words, multiple, nil
}

// PlanQuery refuses a statement that is not a single read, then returns no plan: the Data API cannot say which tables a statement reads without running it, so Marmot falls back to access on the whole source.
func (s *Source) PlanQuery(_ context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	if _, err := loadConfig(raw); err != nil {
		return nil, err
	}
	if err := checkReadOnly(req.Statement); err != nil {
		return nil, err
	}
	return nil, nil
}

// ExecuteQuery runs a read on the query database through the Data API and streams its rows in chunks, the first carrying the column schema.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	config, err := loadConfig(raw)
	if err != nil {
		return err
	}
	if err := checkReadOnly(req.Statement); err != nil {
		return err
	}
	cl, err := s.clients(ctx, config)
	if err != nil {
		return err
	}
	r := s.runner(cl.data, config.target())
	id, err := r.submit(ctx, config.QueryDatabase, req.Statement, nil)
	if err != nil {
		return err
	}
	d, err := r.wait(ctx, id)
	if err != nil {
		return err
	}
	chunk := pluginsdk.QueryResultChunk{Columns: []pluginsdk.QueryColumn{}}
	if d.HasResultSet == nil || !*d.HasResultSet {
		return emit(chunk)
	}
	var sent int64
	first := true
	var emitErr error
	err = r.pages(ctx, id, func(cols []types.ColumnMetadata, rows [][]any) bool {
		if first {
			chunk.Columns = queryColumns(cols)
			first = false
		}
		for _, row := range rows {
			if req.MaxRows > 0 && sent >= req.MaxRows {
				return false
			}
			chunk.Rows = append(chunk.Rows, row)
			sent++
			if len(chunk.Rows) >= executeChunkRows {
				if emitErr = emit(chunk); emitErr != nil {
					return false
				}
				chunk = pluginsdk.QueryResultChunk{}
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	if emitErr != nil {
		return emitErr
	}
	// Always emit the final chunk, even empty, so the schema reaches the host for zero-row results.
	if len(chunk.Rows) > 0 || chunk.Columns != nil {
		return emit(chunk)
	}
	return nil
}

func queryColumns(cols []types.ColumnMetadata) []pluginsdk.QueryColumn {
	out := make([]pluginsdk.QueryColumn, len(cols))
	for i, c := range cols {
		out[i] = pluginsdk.QueryColumn{Name: str(c.Name), Type: str(c.TypeName)}
	}
	return out
}

// FetchSampleData returns the first rows of a catalogued table or view. A local table is read in its own database; a datashare table, which the Data API cannot connect to, is read from the plugin's database by its three-part name.
func (s *Source) FetchSampleData(ctx context.Context, raw pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil || a.Metadata == nil {
		return nil, nil, errors.New("asset or asset metadata is nil")
	}
	config, err := loadConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	database, _ := a.Metadata["database"].(string)
	schema, _ := a.Metadata["schema"].(string)
	table, _ := a.Metadata["table_name"].(string)
	kind, _ := a.Metadata["database_type"].(string)
	if database == "" || schema == "" || table == "" {
		return nil, nil, errors.New("the asset's metadata does not name its database, schema and table")
	}
	name := quoteIdent(schema) + "." + quoteIdent(table)
	connect := database
	if kind == "shared" {
		name = quoteIdent(database) + "." + name
		connect = config.Database
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cl, err := s.clients(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	res, err := s.runner(cl.data, config.target()).query(ctx, connect, fmt.Sprintf("/* marmot:preview */ SELECT * FROM %s LIMIT %d", name, sampleRows), nil, sampleRows)
	if err != nil {
		return nil, nil, fmt.Errorf("reading sample rows of %s.%s.%s: %w", database, schema, table, err)
	}
	cols := make([]string, len(res.columns))
	for i, c := range res.columns {
		cols[i] = str(c.Name)
	}
	return cols, res.rows, nil
}
