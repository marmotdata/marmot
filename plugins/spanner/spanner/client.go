package spanner

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gspanner "cloud.google.com/go/spanner"
	database "cloud.google.com/go/spanner/admin/database/apiv1"
	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	instance "cloud.google.com/go/spanner/admin/instance/apiv1"
	"cloud.google.com/go/spanner/admin/instance/apiv1/instancepb"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/api/option/internaloption"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// backend is everything the plugin asks of Spanner. The Google implementation talks to the instance and database admin APIs and runs every statement in a single-use read-only transaction; tests supply a fake.
type backend interface {
	Instances(ctx context.Context) ([]instanceInfo, error)
	Databases(ctx context.Context, instance string) ([]databaseInfo, error)
	// Query runs a statement in a read-only transaction and returns every row as text.
	Query(ctx context.Context, instance, database, sql string) ([]record, error)
	// Stream runs a statement in a read-only transaction and hands its rows over one at a time with typed values; columns is called once, before the first row or at the end when there are none.
	Stream(ctx context.Context, instance, database, sql string, columns func([]resultColumn) error, row func([]any) (bool, error)) error
	// Plan compiles a statement without running it and returns its plan's nodes.
	Plan(ctx context.Context, instance, database, sql string) ([]planNode, error)
	DDL(ctx context.Context, instance, database string) ([]string, error)
	Operations(ctx context.Context, instance, database string) ([]operationInfo, error)
	Backups(ctx context.Context, instance, database string) ([]backupInfo, error)
	CreateBackup(ctx context.Context, instance, database, backupID string, expire time.Time) (string, error)
	Close()
}

// instanceInfo is what the instance admin API says about one instance.
type instanceInfo struct {
	ID              string
	DisplayName     string
	Config          string
	NodeCount       int32
	ProcessingUnits int32
	Autoscaling     bool
	MinNodes        int32
	MaxNodes        int32
	MinProcessing   int32
	MaxProcessing   int32
	State           string
	Edition         string
	Labels          map[string]string
}

// databaseInfo is what the database admin API says about one database.
type databaseInfo struct {
	ID               string
	State            string
	Dialect          string
	VersionRetention string
	DefaultLeader    string
	KMSKeyNames      []string
	DropProtection   bool
	CreateTime       time.Time
}

// record is one row of a catalog query: column names in lower case, every value as text and NULL as "".
type record map[string]string

func (r record) str(key string) string { return r[key] }

// yes reads a flag, which GoogleSQL returns as a BOOL and PostgreSQL as 'YES' or 'NO'.
func (r record) yes(key string) bool {
	switch strings.ToUpper(r[key]) {
	case "TRUE", "YES":
		return true
	}
	return false
}

// resultColumn is one column of a query result.
type resultColumn struct {
	Name string
	Type string
}

// planNode is one node of a query plan.
type planNode struct {
	DisplayName string
	Kind        string
	Metadata    map[string]string
}

// operationInfo is one long-running operation on a database.
type operationInfo struct {
	ID         string
	Type       string
	Done       bool
	Error      string
	Progress   int32
	StartTime  time.Time
	EndTime    time.Time
	Statements []string
	Backup     string
}

// backupInfo is one backup of a database.
type backupInfo struct {
	ID          string
	State       string
	CreateTime  time.Time
	ExpireTime  time.Time
	VersionTime time.Time
	SizeBytes   int64
}

// googleBackend talks to Spanner through Google's clients. Data clients are opened per database on first use.
type googleBackend struct {
	config *Config
	opts   []option.ClientOption

	mu       sync.Mutex
	instance *instance.InstanceAdminClient
	database *database.DatabaseAdminClient
	data     map[string]*gspanner.Client
}

func newGoogleBackend(ctx context.Context, config *Config) (*googleBackend, error) {
	opts, err := clientOptions(ctx, config)
	if err != nil {
		return nil, err
	}
	return &googleBackend{config: config, opts: opts, data: map[string]*gspanner.Client{}}, nil
}

// clientOptions builds the options every client is created with. An emulator speaks plain gRPC and knows nothing about Google accounts, so pointing at one switches off both TLS and authentication. Otherwise the token comes from the configured key, federation or Application Default Credentials, fetched through the host when the plugin runs without network access of its own.
func clientOptions(ctx context.Context, config *Config) ([]option.ClientOption, error) {
	var opts []option.ClientOption
	for _, o := range pluginsdk.GRPCDialOptions(ctx) {
		opts = append(opts, option.WithGRPCDialOption(o))
	}
	if config.EmulatorHost != "" {
		return append(opts,
			option.WithEndpoint("passthrough:///"+config.EmulatorHost),
			option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
			option.WithoutAuthentication(),
			internaloption.SkipDialSettingsValidation(),
		), nil
	}
	ts, err := config.GCPConfig.TokenSource(ctx)
	if err != nil {
		return nil, fmt.Errorf("configuring Google credentials: %w", err)
	}
	return append(opts, option.WithTokenSource(ts)), nil
}

func (g *googleBackend) instanceAdmin(ctx context.Context) (*instance.InstanceAdminClient, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.instance == nil {
		c, err := instance.NewInstanceAdminClient(ctx, g.opts...)
		if err != nil {
			return nil, fmt.Errorf("creating instance admin client: %w", err)
		}
		g.instance = c
	}
	return g.instance, nil
}

func (g *googleBackend) databaseAdmin(ctx context.Context) (*database.DatabaseAdminClient, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.database == nil {
		c, err := database.NewDatabaseAdminClient(ctx, g.opts...)
		if err != nil {
			return nil, fmt.Errorf("creating database admin client: %w", err)
		}
		g.database = c
	}
	return g.database, nil
}

func (g *googleBackend) client(ctx context.Context, instanceID, databaseID string) (*gspanner.Client, error) {
	name := g.databaseName(instanceID, databaseID)
	g.mu.Lock()
	defer g.mu.Unlock()
	if c, ok := g.data[name]; ok {
		return c, nil
	}
	c, err := gspanner.NewClientWithConfig(ctx, name, gspanner.ClientConfig{
		DatabaseRole: g.config.DatabaseRole,
		// The client otherwise exports its own metrics to Cloud Monitoring, which this plugin was never asked to write to.
		DisableNativeMetrics: true,
		UserAgent:            "marmot-plugin-spanner",
	}, g.opts...)
	if err != nil {
		return nil, fmt.Errorf("connecting to database %s/%s: %w", instanceID, databaseID, err)
	}
	g.data[name] = c
	return c, nil
}

func (g *googleBackend) instanceName(id string) string {
	return "projects/" + g.config.ProjectID + "/instances/" + id
}

func (g *googleBackend) databaseName(instanceID, databaseID string) string {
	return g.instanceName(instanceID) + "/databases/" + databaseID
}

func (g *googleBackend) Instances(ctx context.Context) ([]instanceInfo, error) {
	c, err := g.instanceAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var out []instanceInfo
	it := c.ListInstances(ctx, &instancepb.ListInstancesRequest{Parent: "projects/" + g.config.ProjectID})
	for {
		in, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("listing instances: %w", err)
		}
		out = append(out, newInstanceInfo(in))
	}
	return out, nil
}

func newInstanceInfo(in *instancepb.Instance) instanceInfo {
	info := instanceInfo{
		ID:              lastSegment(in.GetName()),
		DisplayName:     in.GetDisplayName(),
		Config:          lastSegment(in.GetConfig()),
		NodeCount:       in.GetNodeCount(),
		ProcessingUnits: in.GetProcessingUnits(),
		Labels:          in.GetLabels(),
	}
	if s := in.GetState(); s != instancepb.Instance_STATE_UNSPECIFIED {
		info.State = s.String()
	}
	if e := in.GetEdition(); e != instancepb.Instance_EDITION_UNSPECIFIED {
		info.Edition = e.String()
	}
	if as := in.GetAutoscalingConfig(); as != nil {
		info.Autoscaling = true
		if l := as.GetAutoscalingLimits(); l != nil {
			info.MinNodes, info.MaxNodes = l.GetMinNodes(), l.GetMaxNodes()
			info.MinProcessing, info.MaxProcessing = l.GetMinProcessingUnits(), l.GetMaxProcessingUnits()
		}
	}
	return info
}

func (g *googleBackend) Databases(ctx context.Context, instanceID string) ([]databaseInfo, error) {
	c, err := g.databaseAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var out []databaseInfo
	it := c.ListDatabases(ctx, &databasepb.ListDatabasesRequest{Parent: g.instanceName(instanceID)})
	for {
		db, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("listing databases of instance %s: %w", instanceID, err)
		}
		info := databaseInfo{
			ID:               lastSegment(db.GetName()),
			Dialect:          db.GetDatabaseDialect().String(),
			VersionRetention: db.GetVersionRetentionPeriod(),
			DefaultLeader:    db.GetDefaultLeader(),
			DropProtection:   db.GetEnableDropProtection(),
		}
		if db.GetDatabaseDialect() == databasepb.DatabaseDialect_DATABASE_DIALECT_UNSPECIFIED {
			info.Dialect = dialectGoogleSQL
		}
		if s := db.GetState(); s != databasepb.Database_STATE_UNSPECIFIED {
			info.State = s.String()
		}
		if ec := db.GetEncryptionConfig(); ec != nil {
			keys := ec.GetKmsKeyNames()
			if ec.GetKmsKeyName() != "" && !contains(keys, ec.GetKmsKeyName()) {
				keys = append([]string{ec.GetKmsKeyName()}, keys...)
			}
			info.KMSKeyNames = keys
		}
		if t := db.GetCreateTime(); t != nil && t.IsValid() && t.AsTime().Unix() > 0 {
			info.CreateTime = t.AsTime().UTC()
		}
		out = append(out, info)
	}
	return out, nil
}

func (g *googleBackend) Query(ctx context.Context, instanceID, databaseID, sql string) ([]record, error) {
	c, err := g.client(ctx, instanceID, databaseID)
	if err != nil {
		return nil, err
	}
	var out []record
	err = c.Single().Query(ctx, gspanner.Statement{SQL: sql}).Do(func(row *gspanner.Row) error {
		r := make(record, row.Size())
		for i := 0; i < row.Size(); i++ {
			r[strings.ToLower(row.ColumnName(i))] = text(row.ColumnType(i), row.ColumnValue(i))
		}
		out = append(out, r)
		return nil
	})
	return out, err
}

func (g *googleBackend) Stream(ctx context.Context, instanceID, databaseID, sql string, columns func([]resultColumn) error, row func([]any) (bool, error)) error {
	c, err := g.client(ctx, instanceID, databaseID)
	if err != nil {
		return err
	}
	it := c.Single().Query(ctx, gspanner.Statement{SQL: sql})
	defer it.Stop()
	sent := false
	sendColumns := func() error {
		if sent {
			return nil
		}
		sent = true
		var cols []resultColumn
		if it.Metadata != nil && it.Metadata.GetRowType() != nil {
			for _, f := range it.Metadata.GetRowType().GetFields() {
				cols = append(cols, resultColumn{Name: f.GetName(), Type: typeName(f.GetType())})
			}
		}
		return columns(cols)
	}
	for {
		r, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return sendColumns()
		}
		if err != nil {
			return err
		}
		if err := sendColumns(); err != nil {
			return err
		}
		values := make([]any, r.Size())
		for i := range values {
			values[i] = convert(r.ColumnType(i), r.ColumnValue(i))
		}
		more, err := row(values)
		if err != nil || !more {
			return err
		}
	}
}

func (g *googleBackend) Plan(ctx context.Context, instanceID, databaseID, sql string) ([]planNode, error) {
	c, err := g.client(ctx, instanceID, databaseID)
	if err != nil {
		return nil, err
	}
	// AnalyzeQuery treats an answer without a plan as an error; here it is a plan with no nodes, which the caller marks incomplete.
	mode := spannerpb.ExecuteSqlRequest_PLAN
	it := c.Single().QueryWithOptions(ctx, gspanner.Statement{SQL: sql}, gspanner.QueryOptions{Mode: &mode})
	defer it.Stop()
	for {
		_, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	plan := it.QueryPlan
	nodes := make([]planNode, 0, len(plan.GetPlanNodes()))
	for _, n := range plan.GetPlanNodes() {
		node := planNode{DisplayName: n.GetDisplayName(), Kind: n.GetKind().String(), Metadata: map[string]string{}}
		for k, v := range n.GetMetadata().GetFields() {
			node.Metadata[k] = valueText(v)
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func (g *googleBackend) DDL(ctx context.Context, instanceID, databaseID string) ([]string, error) {
	c, err := g.databaseAdmin(ctx)
	if err != nil {
		return nil, err
	}
	res, err := c.GetDatabaseDdl(ctx, &databasepb.GetDatabaseDdlRequest{Database: g.databaseName(instanceID, databaseID)})
	if err != nil {
		return nil, err
	}
	return res.GetStatements(), nil
}

// maxOperations bounds how many operations one read walks through; Spanner keeps them for seven days.
const maxOperations = 500

func (g *googleBackend) Operations(ctx context.Context, instanceID, databaseID string) ([]operationInfo, error) {
	c, err := g.databaseAdmin(ctx)
	if err != nil {
		return nil, err
	}
	it := c.ListDatabaseOperations(ctx, &databasepb.ListDatabaseOperationsRequest{
		Parent: g.instanceName(instanceID),
		Filter: fmt.Sprintf(`name:%s/operations/`, g.databaseName(instanceID, databaseID)),
	})
	var out []operationInfo
	for len(out) < maxOperations {
		op, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
		info := operationInfo{ID: lastSegment(op.GetName()), Done: op.GetDone()}
		if e := op.GetError(); e != nil {
			info.Error = e.GetMessage()
		}
		describeOperation(&info, op.GetMetadata())
		out = append(out, info)
	}
	return out, nil
}

// describeOperation fills in what an operation's metadata says, for the kinds of operation a database has.
func describeOperation(info *operationInfo, meta *anypb.Any) {
	if meta == nil {
		return
	}
	info.Type = lastSegment(strings.ReplaceAll(meta.GetTypeUrl(), ".", "/"))
	msg, err := meta.UnmarshalNew()
	if err != nil {
		return
	}
	setTimes := func(p *databasepb.OperationProgress) {
		if p == nil {
			return
		}
		info.Progress = p.GetProgressPercent()
		info.StartTime = timeOf(p.GetStartTime())
		info.EndTime = timeOf(p.GetEndTime())
	}
	switch m := msg.(type) {
	case *databasepb.UpdateDatabaseDdlMetadata:
		info.Statements = m.GetStatements()
		if ts := m.GetCommitTimestamps(); len(ts) > 0 {
			info.EndTime = timeOf(ts[len(ts)-1])
		}
		if ps := m.GetProgress(); len(ps) > 0 {
			info.StartTime = timeOf(ps[0].GetStartTime())
		}
	case *databasepb.CreateBackupMetadata:
		info.Backup = lastSegment(m.GetName())
		setTimes(m.GetProgress())
	case *databasepb.CopyBackupMetadata:
		info.Backup = lastSegment(m.GetName())
		setTimes(m.GetProgress())
	case *databasepb.RestoreDatabaseMetadata:
		setTimes(m.GetProgress())
	case *databasepb.OptimizeRestoredDatabaseMetadata:
		setTimes(m.GetProgress())
	}
}

func (g *googleBackend) Backups(ctx context.Context, instanceID, databaseID string) ([]backupInfo, error) {
	c, err := g.databaseAdmin(ctx)
	if err != nil {
		return nil, err
	}
	it := c.ListBackups(ctx, &databasepb.ListBackupsRequest{
		Parent: g.instanceName(instanceID),
		Filter: fmt.Sprintf(`database:%s`, g.databaseName(instanceID, databaseID)),
	})
	var out []backupInfo
	for len(out) < maxOperations {
		b, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
		// The filter matches by prefix, so a database whose ID starts with this one's would otherwise slip in.
		if lastSegment(b.GetDatabase()) != databaseID {
			continue
		}
		out = append(out, backupInfo{
			ID:          lastSegment(b.GetName()),
			State:       b.GetState().String(),
			CreateTime:  timeOf(b.GetCreateTime()),
			ExpireTime:  timeOf(b.GetExpireTime()),
			VersionTime: timeOf(b.GetVersionTime()),
			SizeBytes:   b.GetSizeBytes(),
		})
	}
	return out, nil
}

func (g *googleBackend) CreateBackup(ctx context.Context, instanceID, databaseID, backupID string, expire time.Time) (string, error) {
	c, err := g.databaseAdmin(ctx)
	if err != nil {
		return "", err
	}
	op, err := c.CreateBackup(ctx, &databasepb.CreateBackupRequest{
		Parent:   g.instanceName(instanceID),
		BackupId: backupID,
		Backup: &databasepb.Backup{
			Database:   g.databaseName(instanceID, databaseID),
			ExpireTime: timestamppb.New(expire),
		},
	})
	if err != nil {
		return "", err
	}
	return op.Name(), nil
}

func (g *googleBackend) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.data {
		c.Close()
	}
	if g.instance != nil {
		_ = g.instance.Close()
	}
	if g.database != nil {
		_ = g.database.Close()
	}
}

func timeOf(t *timestamppb.Timestamp) time.Time {
	if t == nil || !t.IsValid() || t.AsTime().Unix() <= 0 {
		return time.Time{}
	}
	return t.AsTime().UTC()
}

func lastSegment(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// typeName renders a column type as Spanner names it, with array element types spelled out.
func typeName(t *spannerpb.Type) string {
	if t == nil {
		return ""
	}
	switch t.GetCode() {
	case spannerpb.TypeCode_ARRAY:
		return "ARRAY<" + typeName(t.GetArrayElementType()) + ">"
	case spannerpb.TypeCode_STRUCT:
		return "STRUCT"
	}
	return t.GetCode().String()
}

// text renders a catalog value as text: bytes are decoded, flags become true or false and NULL becomes "".
func text(t *spannerpb.Type, v *structpb.Value) string {
	if v == nil {
		return ""
	}
	if _, ok := v.GetKind().(*structpb.Value_NullValue); ok {
		return ""
	}
	if t != nil && t.GetCode() == spannerpb.TypeCode_BYTES {
		if b, err := base64.StdEncoding.DecodeString(v.GetStringValue()); err == nil {
			return string(b)
		}
	}
	return valueText(v)
}

func valueText(v *structpb.Value) string {
	switch k := v.GetKind().(type) {
	case *structpb.Value_StringValue:
		return k.StringValue
	case *structpb.Value_BoolValue:
		return strconv.FormatBool(k.BoolValue)
	case *structpb.Value_NumberValue:
		return strconv.FormatFloat(k.NumberValue, 'f', -1, 64)
	case *structpb.Value_ListValue:
		parts := make([]string, 0, len(k.ListValue.GetValues()))
		for _, item := range k.ListValue.GetValues() {
			parts = append(parts, valueText(item))
		}
		return strings.Join(parts, ",")
	}
	return ""
}

// convert turns a result value into what a query result carries: INT64 as a number, FLOAT64 as a number unless it is NaN or infinite, BOOL as a boolean, arrays and structs as lists and objects, and everything else, NUMERIC, TIMESTAMP, DATE, JSON and base64 BYTES included, as the text Spanner sent.
func convert(t *spannerpb.Type, v *structpb.Value) any {
	if v == nil {
		return nil
	}
	switch k := v.GetKind().(type) {
	case *structpb.Value_NullValue:
		return nil
	case *structpb.Value_BoolValue:
		return k.BoolValue
	case *structpb.Value_NumberValue:
		return k.NumberValue
	case *structpb.Value_ListValue:
		items := k.ListValue.GetValues()
		if t != nil && t.GetCode() == spannerpb.TypeCode_STRUCT {
			fields := t.GetStructType().GetFields()
			out := make(map[string]any, len(items))
			for i, item := range items {
				name := strconv.Itoa(i)
				var ft *spannerpb.Type
				if i < len(fields) {
					ft = fields[i].GetType()
					if fields[i].GetName() != "" {
						name = fields[i].GetName()
					}
				}
				out[name] = convert(ft, item)
			}
			return out
		}
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = convert(t.GetArrayElementType(), item)
		}
		return out
	case *structpb.Value_StringValue:
		if t != nil && (t.GetCode() == spannerpb.TypeCode_INT64 || t.GetCode() == spannerpb.TypeCode_ENUM) {
			if n, err := strconv.ParseInt(k.StringValue, 10, 64); err == nil {
				return n
			}
		}
		return k.StringValue
	}
	return nil
}

// sortedKeys returns a map's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
