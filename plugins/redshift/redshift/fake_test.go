package redshift

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsredshift "github.com/aws/aws-sdk-go-v2/service/redshift"
	rstypes "github.com/aws/aws-sdk-go-v2/service/redshift/types"
	"github.com/aws/aws-sdk-go-v2/service/redshiftdata"
	"github.com/aws/aws-sdk-go-v2/service/redshiftdata/types"
	"github.com/aws/aws-sdk-go-v2/service/redshiftserverless"
	sltypes "github.com/aws/aws-sdk-go-v2/service/redshiftserverless/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakeRedshift is a stateful fake of the Data API and the provisioned and Serverless control planes. A statement is answered by the marker comment it starts with and the database it runs in; pausing, resuming and refreshing change the state later reads see.
type fakeRedshift struct {
	mu sync.Mutex

	// results answers a statement by "<database>/<marker>", or by "*/<marker>" for any database.
	results map[string]fakeResult
	// pageSize splits results into pages of this many rows; zero is one page.
	pageSize int

	statements map[string]*fakeStatement
	// ran lists every statement in order, for tests to check what was submitted.
	ran []redshiftdata.ExecuteStatementInput
	// pendingPolls is how many DescribeStatement calls report a statement as still running before it finishes.
	pendingPolls int

	clusters map[string]*rstypes.Cluster
	paused   []string
	resumed  []string

	workgroup *sltypes.Workgroup
	namespace *sltypes.Namespace
	tags      []sltypes.Tag
}

type fakeResult struct {
	columns []string
	rows    [][]any
	// fail is Redshift's error message for a statement that fails.
	fail string
	// onRun changes the fake's state when the statement runs, such as a refresh making a view fresh.
	onRun func(f *fakeRedshift)
}

type fakeStatement struct {
	in    redshiftdata.ExecuteStatementInput
	res   fakeResult
	polls int
}

func newFake() *fakeRedshift {
	return &fakeRedshift{results: map[string]fakeResult{}, statements: map[string]*fakeStatement{}, clusters: map[string]*rstypes.Cluster{}}
}

func (f *fakeRedshift) set(database, marker string, columns []string, rows ...[]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[database+"/"+marker] = fakeResult{columns: columns, rows: rows}
}

func (f *fakeRedshift) setResult(database, marker string, r fakeResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[database+"/"+marker] = r
}

var markerPattern = regexp.MustCompile(`^/\* marmot:([a-z_]+) \*/`)

func (f *fakeRedshift) ExecuteStatement(_ context.Context, in *redshiftdata.ExecuteStatementInput, _ ...func(*redshiftdata.Options)) (*redshiftdata.ExecuteStatementOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran = append(f.ran, *in)
	db := aws.ToString(in.Database)
	marker := "query"
	if m := markerPattern.FindStringSubmatch(aws.ToString(in.Sql)); m != nil {
		marker = m[1]
	}
	res, ok := f.results[db+"/"+marker]
	if !ok {
		res, ok = f.results["*/"+marker]
	}
	if !ok {
		return nil, &smithy.GenericAPIError{Code: "ValidationException", Message: fmt.Sprintf("the fake has no answer for %s in %s", marker, db)}
	}
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(f.ran))
	f.statements[id] = &fakeStatement{in: *in, res: res}
	return &redshiftdata.ExecuteStatementOutput{Id: aws.String(id)}, nil
}

func (f *fakeRedshift) DescribeStatement(_ context.Context, in *redshiftdata.DescribeStatementInput, _ ...func(*redshiftdata.Options)) (*redshiftdata.DescribeStatementOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.statements[aws.ToString(in.Id)]
	if st == nil {
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "no such statement"}
	}
	out := &redshiftdata.DescribeStatementOutput{
		Id: in.Id, Database: st.in.Database, QueryString: st.in.Sql, ClusterIdentifier: st.in.ClusterIdentifier, WorkgroupName: st.in.WorkgroupName,
		CreatedAt: aws.Time(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)), Duration: int64(1500 * time.Millisecond),
	}
	st.polls++
	switch {
	case st.polls <= f.pendingPolls:
		out.Status = types.StatusStringStarted
	case st.res.fail != "":
		out.Status = types.StatusStringFailed
		out.Error = aws.String(st.res.fail)
		if st.polls == f.pendingPolls+1 && st.res.onRun != nil {
			st.res.onRun(f)
		}
	default:
		if st.polls == f.pendingPolls+1 && st.res.onRun != nil {
			st.res.onRun(f)
		}
		out.Status = types.StatusStringFinished
		out.HasResultSet = aws.Bool(st.res.columns != nil)
		out.ResultRows = int64(len(st.res.rows))
	}
	return out, nil
}

func (f *fakeRedshift) GetStatementResult(_ context.Context, in *redshiftdata.GetStatementResultInput, _ ...func(*redshiftdata.Options)) (*redshiftdata.GetStatementResultOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.statements[aws.ToString(in.Id)]
	if st == nil {
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "no such statement"}
	}
	start := 0
	if in.NextToken != nil {
		if _, err := fmt.Sscanf(*in.NextToken, "page-%d", &start); err != nil {
			return nil, err
		}
	}
	end := len(st.res.rows)
	if f.pageSize > 0 && start+f.pageSize < end {
		end = start + f.pageSize
	}
	out := &redshiftdata.GetStatementResultOutput{TotalNumRows: int64(len(st.res.rows))}
	for _, c := range st.res.columns {
		out.ColumnMetadata = append(out.ColumnMetadata, types.ColumnMetadata{Name: aws.String(c), TypeName: aws.String("varchar")})
	}
	for _, r := range st.res.rows[start:end] {
		rec := make([]types.Field, len(r))
		for i, v := range r {
			switch v := v.(type) {
			case nil:
				rec[i] = &types.FieldMemberIsNull{Value: true}
			case string:
				rec[i] = &types.FieldMemberStringValue{Value: v}
			case int:
				rec[i] = &types.FieldMemberLongValue{Value: int64(v)}
			case int64:
				rec[i] = &types.FieldMemberLongValue{Value: v}
			case bool:
				rec[i] = &types.FieldMemberBooleanValue{Value: v}
			case float64:
				rec[i] = &types.FieldMemberDoubleValue{Value: v}
			default:
				panic(fmt.Sprintf("fake cannot send %T", v))
			}
		}
		out.Records = append(out.Records, rec)
	}
	if end < len(st.res.rows) {
		out.NextToken = aws.String(fmt.Sprintf("page-%d", end))
	}
	return out, nil
}

func (f *fakeRedshift) DescribeClusters(_ context.Context, in *awsredshift.DescribeClustersInput, _ ...func(*awsredshift.Options)) (*awsredshift.DescribeClustersOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.clusters[aws.ToString(in.ClusterIdentifier)]
	if c == nil {
		return nil, &smithy.GenericAPIError{Code: "ClusterNotFound", Message: "Cluster not found"}
	}
	cp := *c
	return &awsredshift.DescribeClustersOutput{Clusters: []rstypes.Cluster{cp}}, nil
}

func (f *fakeRedshift) PauseCluster(_ context.Context, in *awsredshift.PauseClusterInput, _ ...func(*awsredshift.Options)) (*awsredshift.PauseClusterOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.ClusterIdentifier)
	c := f.clusters[id]
	if c == nil {
		return nil, &smithy.GenericAPIError{Code: "ClusterNotFound", Message: "Cluster not found"}
	}
	if aws.ToString(c.ClusterStatus) != "available" {
		return nil, &smithy.GenericAPIError{Code: "InvalidClusterState", Message: "cluster is not available"}
	}
	c.ClusterStatus = aws.String("pausing")
	f.paused = append(f.paused, id)
	cp := *c
	return &awsredshift.PauseClusterOutput{Cluster: &cp}, nil
}

func (f *fakeRedshift) ResumeCluster(_ context.Context, in *awsredshift.ResumeClusterInput, _ ...func(*awsredshift.Options)) (*awsredshift.ResumeClusterOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.ClusterIdentifier)
	c := f.clusters[id]
	if c == nil {
		return nil, &smithy.GenericAPIError{Code: "ClusterNotFound", Message: "Cluster not found"}
	}
	if aws.ToString(c.ClusterStatus) != "paused" {
		return nil, &smithy.GenericAPIError{Code: "InvalidClusterState", Message: "cluster is not paused"}
	}
	c.ClusterStatus = aws.String("resuming")
	f.resumed = append(f.resumed, id)
	cp := *c
	return &awsredshift.ResumeClusterOutput{Cluster: &cp}, nil
}

func (f *fakeRedshift) GetWorkgroup(_ context.Context, in *redshiftserverless.GetWorkgroupInput, _ ...func(*redshiftserverless.Options)) (*redshiftserverless.GetWorkgroupOutput, error) {
	if f.workgroup == nil || aws.ToString(f.workgroup.WorkgroupName) != aws.ToString(in.WorkgroupName) {
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "no workgroup"}
	}
	return &redshiftserverless.GetWorkgroupOutput{Workgroup: f.workgroup}, nil
}

func (f *fakeRedshift) GetNamespace(_ context.Context, in *redshiftserverless.GetNamespaceInput, _ ...func(*redshiftserverless.Options)) (*redshiftserverless.GetNamespaceOutput, error) {
	if f.namespace == nil || aws.ToString(f.namespace.NamespaceName) != aws.ToString(in.NamespaceName) {
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "no namespace"}
	}
	return &redshiftserverless.GetNamespaceOutput{Namespace: f.namespace}, nil
}

func (f *fakeRedshift) ListTagsForResource(_ context.Context, _ *redshiftserverless.ListTagsForResourceInput, _ ...func(*redshiftserverless.Options)) (*redshiftserverless.ListTagsForResourceOutput, error) {
	return &redshiftserverless.ListTagsForResourceOutput{Tags: f.tags}, nil
}

// source returns a Source whose AWS clients are the fake.
func (f *fakeRedshift) source() *Source {
	return &Source{
		newClients: func(context.Context, *Config) (*clients, error) {
			return &clients{data: f, clusters: f, serverless: f}, nil
		},
		pollEvery: time.Millisecond,
	}
}

func (f *fakeRedshift) markers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, in := range f.ran {
		m := markerPattern.FindStringSubmatch(aws.ToString(in.Sql))
		name := "query"
		if m != nil {
			name = m[1]
		}
		out = append(out, aws.ToString(in.Database)+"/"+name)
	}
	return out
}

func clusterConfig(extra map[string]any) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{
		"cluster_identifier": "analytics-prod",
		"database":           "dev",
		"credentials":        map[string]any{"region": "eu-west-1", "id": "AKIDEXAMPLE", "secret": "secret"},
	}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}
