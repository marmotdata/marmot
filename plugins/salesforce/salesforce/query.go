package salesforce

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Data queries run one SOQL statement through the REST query resource. SOQL has no statement that changes records, but a few SELECT clauses change state: FOR UPDATE locks the records it returns, FOR VIEW and FOR REFERENCE update their last viewed and referenced dates, and UPDATE TRACKING and UPDATE VIEWSTAT record article views. Those are refused, on the statement's text with its string literals removed. The user the source signs in as is the hard boundary: field-level security and sharing decide what it reads.

const (
	// previewRows is how many records a preview shows.
	previewRows = 10
	// previewFields is how many of an object's fields a preview selects.
	previewFields = 20
	// queryChunkRows is the most rows one result chunk carries.
	queryChunkRows = 500
)

var errReadOnly = errors.New("only a single SOQL SELECT query can run through Marmot")

var (
	leadingSelect = regexp.MustCompile(`(?i)^\s*SELECT\b`)
	// stateClause finds the SELECT clauses that change state, also right behind a number.
	stateClause = regexp.MustCompile(`(?i)FOR\s+(UPDATE|VIEW|REFERENCE)\b|UPDATE\s+(TRACKING|VIEWSTAT)\b`)
	// otherText is what SOQL has no use for outside a string, such as a blank beyond ASCII.
	otherText = regexp.MustCompile(`[^\t\n\r -~]`)
	// traversal finds a relationship path such as Account.Name, which reads another object: any dot that is not inside a number.
	traversal  = regexp.MustCompile(`[^0-9]\.|\.[^0-9]`)
	fromObject = regexp.MustCompile(`(?i)\bFROM\s+([A-Za-z][A-Za-z0-9_]*)`)
	countOnly  = regexp.MustCompile(`(?i)^\s*SELECT\s+COUNT\(\s*\)\s+FROM\b`)
)

// soqlString quotes a value as a SOQL string literal, escaping what the SOQL reference says must be escaped.
func soqlString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`, "\t", `\t`, "\b", `\b`, "\f", `\f`, `"`, `\"`)
	return "'" + r.Replace(s) + "'"
}

// codeOf returns a statement with its string literals overwritten by a run of one word character, byte for byte the same length, so what is left is keywords, names and punctuation.
func codeOf(soql string) (string, error) {
	out := []byte(soql)
	for i := 0; i < len(soql); i++ {
		if soql[i] != '\'' {
			continue
		}
		j := i + 1
		for ; j < len(soql); j++ {
			if soql[j] == '\\' {
				j++
				continue
			}
			if soql[j] == '\'' {
				break
			}
		}
		if j >= len(soql) {
			return "", fmt.Errorf("%w: a string is not closed", errReadOnly)
		}
		for k := i; k <= j; k++ {
			out[k] = '0'
		}
		i = j
	}
	return string(out), nil
}

// readOnlyQuery checks that a statement is one SOQL SELECT with no clause that changes state, and returns its code with literals blanked.
func readOnlyQuery(soql string) (string, error) {
	code, err := codeOf(soql)
	if err != nil {
		return "", err
	}
	if c := otherText.FindString(code); c != "" {
		return "", fmt.Errorf("%w: it has the character %+q outside a string", errReadOnly, c)
	}
	if strings.Contains(code, ";") {
		return "", fmt.Errorf("%w: SOQL takes no semicolons", errReadOnly)
	}
	if !leadingSelect.MatchString(code) {
		return "", errReadOnly
	}
	if m := stateClause.FindString(code); m != "" {
		return "", fmt.Errorf("%w: %s changes records", errReadOnly, strings.ToUpper(strings.Join(strings.Fields(m), " ")))
	}
	return code, nil
}

// mainObject returns the object the outermost FROM names, skipping subqueries in parentheses.
func mainObject(code string) string {
	var top strings.Builder
	depth := 0
	for _, r := range code {
		switch r {
		case '(':
			depth++
			top.WriteRune(' ')
		case ')':
			depth--
			top.WriteRune(' ')
		default:
			if depth == 0 {
				top.WriteRune(r)
			} else {
				top.WriteRune(' ')
			}
		}
	}
	if m := fromObject.FindStringSubmatch(top.String()); m != nil {
		return m[1]
	}
	return ""
}

// PlanQuery names the object a statement reads, from its text, without calling Salesforce. A statement that also reads through a relationship path, a subquery or TYPEOF reads objects the text does not name plainly, so the plan is marked incomplete.
func (s *Source) PlanQuery(_ context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	code, err := readOnlyQuery(req.Statement)
	if err != nil {
		return nil, err
	}
	st, err := s.loadConfig(raw)
	if err != nil {
		return nil, err
	}
	object := mainObject(code)
	if object == "" {
		return nil, fmt.Errorf("%w: the query names no object", errReadOnly)
	}
	plan := &pluginsdk.QueryPlan{ReferencedMRNs: []string{st.objectMRN(object)}}
	upper := strings.ToUpper(code)
	if strings.Count(upper, "SELECT") > 1 || strings.Contains(upper, "TYPEOF") || traversal.MatchString(code) {
		plan.Incomplete = true
	}
	return plan, nil
}

// ExecuteQuery runs the statement and streams its records back in chunks, the first carrying the columns. Parent fields are flattened to columns such as Account.Name, and a subquery's records arrive as one JSON value.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	if _, err := readOnlyQuery(req.Statement); err != nil {
		return err
	}
	st, err := s.loadConfig(raw)
	if err != nil {
		return err
	}
	c, err := s.newAPIClient(ctx, st, "marmot-plugin-salesforce/query")
	if err != nil {
		return err
	}
	columns, rows, err := runQuery(ctx, c, req.Statement, req.MaxRows)
	if err != nil {
		return err
	}
	cols := make([]pluginsdk.QueryColumn, len(columns))
	for i, name := range columns {
		cols[i] = pluginsdk.QueryColumn{Name: name}
	}
	if len(rows) == 0 {
		return emit(pluginsdk.QueryResultChunk{Columns: cols})
	}
	for start := 0; start < len(rows); start += queryChunkRows {
		chunk := pluginsdk.QueryResultChunk{Rows: rows[start:min(start+queryChunkRows, len(rows))]}
		if start == 0 {
			chunk.Columns = cols
		}
		if err := emit(chunk); err != nil {
			return err
		}
	}
	return nil
}

// runQuery runs a query and returns its columns, in the order the records carry them, and its rows, at most maxRows when that is set. A COUNT() query has no records, so its count is returned as one row.
func runQuery(ctx context.Context, c *client, soql string, maxRows int64) ([]string, [][]any, error) {
	records, total, err := fetchRecords(ctx, c, soql, maxRows)
	if err != nil {
		return nil, nil, err
	}
	if len(records) == 0 && countOnly.MatchString(soql) {
		return []string{"count"}, [][]any{{total}}, nil
	}
	var columns []string
	index := map[string]bool{}
	for _, r := range records {
		for _, f := range r {
			if !index[f.key] {
				index[f.key] = true
				columns = append(columns, f.key)
			}
		}
	}
	// A parent that is null in one record arrives as a bare column, such as Account, beside the Account.Name of others; the bare one is dropped.
	kept := columns[:0]
	for _, col := range columns {
		nested := false
		for _, other := range columns {
			if strings.HasPrefix(other, col+".") {
				nested = true
				break
			}
		}
		if !nested {
			kept = append(kept, col)
		}
	}
	return kept, alignTo(records, kept), nil
}

// fetchRecords runs a query and flattens up to maxRows records, every record when maxRows is not set, returning them with the query's totalSize.
func fetchRecords(ctx context.Context, c *client, soql string, maxRows int64) ([][]field, int, error) {
	var records [][]field
	total, err := c.query(ctx, soql, func(page []json.RawMessage) (bool, error) {
		for _, raw := range page {
			if maxRows > 0 && int64(len(records)) >= maxRows {
				return false, nil
			}
			fields, err := flatten(raw)
			if err != nil {
				return false, err
			}
			records = append(records, fields)
		}
		return maxRows <= 0 || int64(len(records)) < maxRows, nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("running query: %w", err)
	}
	return records, total, nil
}

// alignTo lays records out as rows of the given columns, with nil where a record has no value.
func alignTo(records [][]field, columns []string) [][]any {
	rows := make([][]any, len(records))
	for i, r := range records {
		values := make(map[string]any, len(r))
		for _, f := range r {
			values[f.key] = f.value
		}
		row := make([]any, len(columns))
		for j, col := range columns {
			row[j] = values[col]
		}
		rows[i] = row
	}
	return rows
}

// field is one value of a flattened record.
type field struct {
	key   string
	value any
}

// flatten turns a record into its fields in the order Salesforce sent them, leaving out attributes and flattening parent records into dotted names.
func flatten(raw json.RawMessage) ([]field, error) {
	var out []field
	if err := flattenInto(raw, "", &out); err != nil {
		return nil, fmt.Errorf("decoding a record: %w", err)
	}
	return out, nil
}

func flattenInto(raw json.RawMessage, prefix string, out *[]field) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return errors.New("a record is not an object")
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := t.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		if key == "attributes" {
			continue
		}
		name := prefix + key
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			var probe map[string]json.RawMessage
			if err := json.Unmarshal(trimmed, &probe); err != nil {
				return err
			}
			if _, isQuery := probe["records"]; !isQuery {
				if err := flattenInto(trimmed, name+".", out); err != nil {
					return err
				}
				continue
			}
		}
		var v any
		d := json.NewDecoder(bytes.NewReader(trimmed))
		d.UseNumber()
		if err := d.Decode(&v); err != nil {
			return err
		}
		if n, ok := v.(json.Number); ok {
			if i, err := n.Int64(); err == nil {
				v = i
			} else if f, err := n.Float64(); err == nil {
				v = f
			}
		}
		*out = append(*out, field{key: name, value: v})
	}
	return nil
}

// previewTypes are the field types a preview leaves out: compound fields that repeat their parts, and binary content.
var previewTypes = []string{"address", "location", "base64"}

// FetchSampleData previews an object: the first previewRows records of its first previewFields fields, in describe order.
func (s *Source) FetchSampleData(ctx context.Context, raw pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil || a.Type != objectType {
		return nil, nil, errors.New("only Salesforce objects can be previewed")
	}
	name, _ := a.Metadata["object_name"].(string)
	if !apiNamePattern.MatchString(name) {
		return nil, nil, errors.New("the asset names no Salesforce object")
	}
	st, err := s.loadConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.newAPIClient(ctx, st, "marmot-plugin-salesforce/preview")
	if err != nil {
		return nil, nil, err
	}
	d, err := c.describe(ctx, name)
	if err != nil {
		return nil, nil, fmt.Errorf("describing %s: %w", name, err)
	}
	var fields []string
	for _, f := range d.Fields {
		if len(fields) == previewFields {
			break
		}
		if !slices.Contains(previewTypes, f.Type) && apiNamePattern.MatchString(f.Name) {
			fields = append(fields, f.Name)
		}
	}
	if len(fields) == 0 {
		return nil, nil, fmt.Errorf("%s has no field to preview", name)
	}
	soql := "SELECT " + strings.Join(fields, ", ") + " FROM " + d.Name + fmt.Sprintf(" LIMIT %d", previewRows)
	records, _, err := fetchRecords(ctx, c, soql, previewRows)
	if err != nil {
		return nil, nil, err
	}
	// The columns are the fields asked for, whatever the records carry, so an empty object still shows them.
	return fields, alignTo(records, fields), nil
}
