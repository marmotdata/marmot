package redshift

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/redshiftdata"
	"github.com/aws/aws-sdk-go-v2/service/redshiftdata/types"
)

// dataAPI is the part of the Redshift Data API the plugin calls.
type dataAPI interface {
	ExecuteStatement(ctx context.Context, in *redshiftdata.ExecuteStatementInput, opts ...func(*redshiftdata.Options)) (*redshiftdata.ExecuteStatementOutput, error)
	DescribeStatement(ctx context.Context, in *redshiftdata.DescribeStatementInput, opts ...func(*redshiftdata.Options)) (*redshiftdata.DescribeStatementOutput, error)
	GetStatementResult(ctx context.Context, in *redshiftdata.GetStatementResultInput, opts ...func(*redshiftdata.Options)) (*redshiftdata.GetStatementResultOutput, error)
}

// statementName is what every statement the plugin runs is called in the Data API's statement list, so an operator can tell Marmot's statements from others.
const statementName = "marmot"

// maxPollWait caps the wait between two polls of a running statement.
const maxPollWait = 2 * time.Second

// runner runs SQL through the Data API on one cluster or workgroup. The Data API is asynchronous: a statement is submitted, polled until it ends and its result read page by page.
type runner struct {
	api       dataAPI
	target    target
	pollEvery time.Duration
	// name replaces statementName, so a statement a tool runs carries the task run that asked for it.
	name string
}

// result is a finished statement's rows, each value converted to a plain Go value.
type result struct {
	columns []types.ColumnMetadata
	rows    [][]any
	// truncated is set when the rows were cut at the row limit the caller asked for.
	truncated bool
}

// errStatement is wrapped by every error for a statement Redshift ran and refused, as opposed to a call that failed.
var errStatement = errors.New("statement failed")

// submit starts a statement and returns its id.
func (r *runner) submit(ctx context.Context, database, sql string, params map[string]string) (string, error) {
	in := &redshiftdata.ExecuteStatementInput{
		Database:      aws.String(database),
		Sql:           aws.String(sql),
		StatementName: aws.String(statementName),
	}
	if r.name != "" {
		in.StatementName = aws.String(r.name)
	}
	if r.target.cluster != "" {
		in.ClusterIdentifier = aws.String(r.target.cluster)
	} else {
		in.WorkgroupName = aws.String(r.target.workgroup)
	}
	if r.target.secretARN != "" {
		in.SecretArn = aws.String(r.target.secretARN)
	}
	if r.target.dbUser != "" {
		in.DbUser = aws.String(r.target.dbUser)
	}
	// Parameters go in name order, so a request is the same every time and a fake can match it.
	names := make([]string, 0, len(params))
	for n := range params {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		in.Parameters = append(in.Parameters, types.SqlParameter{Name: aws.String(n), Value: aws.String(params[n])})
	}
	out, err := r.api.ExecuteStatement(ctx, in)
	if err != nil {
		return "", fmt.Errorf("submitting statement: %w", err)
	}
	if str(out.Id) == "" {
		return "", errors.New("the Data API returned no statement id")
	}
	return str(out.Id), nil
}

// wait polls a statement until it ends and returns its description. A statement that fails or is aborted is an error carrying Redshift's message.
func (r *runner) wait(ctx context.Context, id string) (*redshiftdata.DescribeStatementOutput, error) {
	delay := r.pollEvery
	for {
		d, err := r.api.DescribeStatement(ctx, &redshiftdata.DescribeStatementInput{Id: aws.String(id)})
		if err != nil {
			return nil, fmt.Errorf("reading statement %s: %w", id, err)
		}
		switch d.Status {
		case types.StatusStringFinished:
			return d, nil
		case types.StatusStringFailed, types.StatusStringAborted:
			return d, fmt.Errorf("%w (%s): %s", errStatement, strings.ToLower(string(d.Status)), str(d.Error))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, maxPollWait)
	}
}

// query runs a statement in database and reads up to maxRows rows of its result; zero reads them all.
func (r *runner) query(ctx context.Context, database, sql string, params map[string]string, maxRows int64) (*result, error) {
	id, err := r.submit(ctx, database, sql, params)
	if err != nil {
		return nil, err
	}
	d, err := r.wait(ctx, id)
	if err != nil {
		return nil, err
	}
	res := &result{}
	if !aws.ToBool(d.HasResultSet) {
		return res, nil
	}
	err = r.pages(ctx, id, func(cols []types.ColumnMetadata, rows [][]any) bool {
		if res.columns == nil {
			res.columns = cols
		}
		for _, row := range rows {
			if maxRows > 0 && int64(len(res.rows)) >= maxRows {
				res.truncated = true
				return false
			}
			res.rows = append(res.rows, row)
		}
		return true
	})
	return res, err
}

// pages reads a finished statement's result page by page, stopping when fn returns false.
func (r *runner) pages(ctx context.Context, id string, fn func(cols []types.ColumnMetadata, rows [][]any) bool) error {
	var token *string
	for {
		out, err := r.api.GetStatementResult(ctx, &redshiftdata.GetStatementResultInput{Id: aws.String(id), NextToken: token})
		if err != nil {
			return fmt.Errorf("reading the result of statement %s: %w", id, err)
		}
		rows := make([][]any, 0, len(out.Records))
		for _, rec := range out.Records {
			row := make([]any, len(rec))
			for i, f := range rec {
				row[i] = fieldValue(f)
			}
			rows = append(rows, row)
		}
		if !fn(out.ColumnMetadata, rows) {
			return nil
		}
		if aws.ToString(out.NextToken) == "" {
			return nil
		}
		token = out.NextToken
	}
}

// fieldValue converts one Data API value to a plain Go value: a string, int64, float64, bool, nil, or base64 text for binary data.
func fieldValue(f types.Field) any {
	switch v := f.(type) {
	case *types.FieldMemberStringValue:
		return v.Value
	case *types.FieldMemberLongValue:
		return v.Value
	case *types.FieldMemberDoubleValue:
		return v.Value
	case *types.FieldMemberBooleanValue:
		return v.Value
	case *types.FieldMemberIsNull:
		return nil
	case *types.FieldMemberBlobValue:
		return base64.StdEncoding.EncodeToString(v.Value)
	}
	return nil
}

// row reads the columns of one result row by position, tolerating the types the Data API may use for the same SQL type.
type row []any

func (r row) str(i int) string {
	if i >= len(r) || r[i] == nil {
		return ""
	}
	switch v := r[i].(type) {
	case string:
		return strings.TrimRight(v, " ")
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return fmt.Sprint(r[i])
}

func (r row) null(i int) bool { return i >= len(r) || r[i] == nil }

func (r row) int(i int) int64 {
	if i >= len(r) {
		return 0
	}
	switch v := r[i].(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	}
	return 0
}

// bool reads a boolean that Redshift may send as a boolean, as t or f, or as YES or NO.
func (r row) bool(i int) bool {
	if i >= len(r) {
		return false
	}
	switch v := r[i].(type) {
	case bool:
		return v
	case int64:
		return v != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "t", "true", "yes", "y", "1":
			return true
		}
	}
	return false
}

// quoteIdent double-quotes a Redshift name, doubling any double quote inside it.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// sqlList renders constant names as a SQL list of string literals. It is only given names written into this package, never input.
func sqlList(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "'" + strings.ReplaceAll(n, "'", "''") + "'"
	}
	return strings.Join(quoted, ", ")
}
