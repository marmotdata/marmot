// Package redshift catalogues an Amazon Redshift provisioned cluster or Serverless workgroup through the Redshift Data API: its databases, including datashare consumer databases, and their tables, views, materialised views and Spectrum external tables, with view, materialised view and Spectrum lineage. It answers data queries and previews through the Data API, its tools read statements and load errors, pause and resume clusters and refresh materialised views, and its trigger reports failed loads.
package redshift

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsredshift "github.com/aws/aws-sdk-go-v2/service/redshift"
	"github.com/aws/aws-sdk-go-v2/service/redshiftdata"
	"github.com/aws/aws-sdk-go-v2/service/redshiftserverless"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider = "Redshift"

	clusterType   = "Cluster"
	workgroupType = "Workgroup"
	databaseType  = "Database"
	tableType     = "Table"
	viewType      = "View"

	defaultDatabase         = "dev"
	defaultTableLineageDays = 7
	maxTableLineageDays     = 30
	// defaultPort is the port Redshift listens on unless a cluster or workgroup was created with another.
	defaultPort = 5439
)

var (
	clusterIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	workgroupPattern = regexp.MustCompile(`^[a-z0-9-]{3,64}$`)
	secretARNPattern = regexp.MustCompile(`^arn:aws[a-z-]*:secretsmanager:[a-z0-9-]+:[0-9]{12}:secret:.+$`)
	// identPattern is the shape of a database, schema or table name the plugin accepts from settings and tool parameters, so that every name it quotes into SQL is a plain identifier.
	identPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]{0,126}$`)
)

// Config for the Redshift plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	*pluginsdk.AWSConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	ClusterIdentifier string `json:"cluster_identifier,omitempty" label:"Cluster identifier" description:"Identifier of the provisioned cluster to catalog, such as analytics-prod. Set this or the Serverless workgroup."`
	WorkgroupName     string `json:"workgroup_name,omitempty" label:"Serverless workgroup" description:"Name of the Redshift Serverless workgroup to catalog. Set this or the cluster identifier."`
	Database          string `json:"database,omitempty" description:"Database the plugin connects to. Every database the user can see, datashare databases included, is read from it." default:"dev"`

	SecretARN string `json:"secret_arn,omitempty" group:"Authentication" label:"Secret ARN" description:"ARN of a Secrets Manager secret holding the database user's name and password. Leave empty to sign in with temporary credentials for the AWS identity."`
	DBUser    string `json:"db_user,omitempty" group:"Authentication" label:"Database user" description:"Provisioned clusters only: the database user to get temporary credentials for, instead of a user named after the AWS identity."`

	Databases        []string `json:"databases,omitempty" group:"Discovery" description:"Databases to catalog. All databases when empty"`
	ExcludeDatabases []string `json:"exclude_databases,omitempty" group:"Discovery" description:"Databases to skip"`
	ExcludeSchemas   []string `json:"exclude_schemas,omitempty" group:"Discovery" description:"Schemas to skip in every database. System schemas are always skipped"`

	IncludeColumns        bool `json:"include_columns" group:"Discovery" description:"Whether to read the columns of tables and views" default:"true"`
	IncludeExternalTables bool `json:"include_external_tables" group:"Discovery" label:"Spectrum external tables" description:"Whether to catalog Spectrum external tables, with lineage from their S3 buckets and Glue tables" default:"true"`
	DiscoverViewLineage   bool `json:"discover_view_lineage" group:"Discovery" description:"Whether to read the SQL of views and materialised views, for the asset and for lineage from the tables they read" default:"true"`
	TableLineage          bool `json:"table_lineage" group:"Discovery" description:"Whether to read recent query history as lineage between tables that one statement read from and wrote to. An edge leaves once no such statement is left in the window, and only tables in local databases are covered." default:"false"`
	TableLineageDays      int  `json:"table_lineage_days,omitempty" group:"Discovery" description:"How many days of query history table lineage reads" default:"7" validate:"omitempty,min=1,max=30"`

	GlueZone string `json:"glue_zone,omitempty" group:"Advanced" description:"Zone of the Glue pipeline that catalogs the tables behind Spectrum external schemas, so lineage lands on them. Empty for no zone"`
	S3Zone   string `json:"s3_zone,omitempty" group:"Advanced" label:"S3 zone" description:"Zone of the S3 pipeline that catalogs the buckets Spectrum tables read. Empty for no zone"`

	QueryDatabase string `json:"query_database,omitempty" label:"Query database" description:"Database that data queries run against when this source answers queries. Defaults to the database the plugin connects to"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
cluster_identifier: "analytics-prod"
database: "dev"
credentials:
  region: "eu-west-1"
  role_arn: "arn:aws:iam::123456789012:role/marmot-redshift"
tags:
  - "redshift"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "redshift",
		MarmotVersion: ">=0.13.0",
		Name:          "Amazon Redshift",
		Description:   "Discover databases, tables, views, materialised views and Spectrum external tables from Amazon Redshift clusters and Serverless workgroups, with view and Spectrum lineage",
		Icon:          "redshift",
		Category:      "data-warehouse",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.AWSIdentitySignIn()},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ClusterFields{}, clusterType, "The metadata recorded for a provisioned cluster."),
			pluginsdk.AssetSchemaOf(WorkgroupFields{}, workgroupType, "The metadata recorded for a Serverless workgroup."),
			pluginsdk.AssetSchemaOf(DatabaseFields{}, databaseType, "The metadata recorded for a database."),
			pluginsdk.AssetSchemaOf(TableFields{}, tableType, "The metadata recorded for a table, view, materialised view or Spectrum external table."),
			pluginsdk.AssetSchemaOf(ColumnFields{}, "Column", "The per-column fields embedded in a table's schema."),
		},
	}
}

// Source implements the Redshift plugin.
type Source struct {
	// newClients builds the AWS clients. Nil is the real AWS SDK; tests set it to fakes.
	newClients func(ctx context.Context, config *Config) (*clients, error)
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// pollEvery is the first wait between polls of a running statement; zero is the default. Tests shorten it.
	pollEvery time.Duration
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// clients are the three AWS APIs the plugin calls.
type clients struct {
	data       dataAPI
	clusters   clusterAPI
	serverless serverlessAPI
}

type clusterAPI interface {
	DescribeClusters(ctx context.Context, in *awsredshift.DescribeClustersInput, opts ...func(*awsredshift.Options)) (*awsredshift.DescribeClustersOutput, error)
	PauseCluster(ctx context.Context, in *awsredshift.PauseClusterInput, opts ...func(*awsredshift.Options)) (*awsredshift.PauseClusterOutput, error)
	ResumeCluster(ctx context.Context, in *awsredshift.ResumeClusterInput, opts ...func(*awsredshift.Options)) (*awsredshift.ResumeClusterOutput, error)
}

type serverlessAPI interface {
	GetWorkgroup(ctx context.Context, in *redshiftserverless.GetWorkgroupInput, opts ...func(*redshiftserverless.Options)) (*redshiftserverless.GetWorkgroupOutput, error)
	GetNamespace(ctx context.Context, in *redshiftserverless.GetNamespaceInput, opts ...func(*redshiftserverless.Options)) (*redshiftserverless.GetNamespaceOutput, error)
	ListTagsForResource(ctx context.Context, in *redshiftserverless.ListTagsForResourceInput, opts ...func(*redshiftserverless.Options)) (*redshiftserverless.ListTagsForResourceOutput, error)
}

func (s *Source) clients(ctx context.Context, config *Config) (*clients, error) {
	if s.newClients != nil {
		return s.newClients(ctx, config)
	}
	awsCfg, err := config.AWSConfig.NewAWSConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating AWS config: %w", err)
	}
	return &clients{
		data:       redshiftdata.NewFromConfig(awsCfg),
		clusters:   awsredshift.NewFromConfig(awsCfg),
		serverless: redshiftserverless.NewFromConfig(awsCfg),
	}, nil
}

// loadConfig decodes, defaults and checks a raw config without calling AWS. Discovery, queries, tools and triggers share it, since the host may start a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	// The embedded AWS section stays nil when the config names no AWS setting at all, which is valid: credentials then come from the environment.
	if config.AWSConfig == nil {
		config.AWSConfig = &pluginsdk.AWSConfig{}
	}
	if config.Database == "" {
		config.Database = defaultDatabase
	}
	if config.QueryDatabase == "" {
		config.QueryDatabase = config.Database
	}
	if config.TableLineageDays == 0 {
		config.TableLineageDays = defaultTableLineageDays
	}
	// Go's zero value for a missing bool is false, so options documented as defaulting to true are switched on here unless the config sets them.
	for key, field := range map[string]*bool{
		"include_columns":         &config.IncludeColumns,
		"include_external_tables": &config.IncludeExternalTables,
		"discover_view_lineage":   &config.DiscoverViewLineage,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.check(); err != nil {
		return nil, err
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func invalid(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// check refuses settings the Data API would refuse later, so a mistake shows when the pipeline is saved.
func (c *Config) check() error {
	switch {
	case c.ClusterIdentifier == "" && c.WorkgroupName == "":
		return invalid("cluster_identifier", "set the cluster identifier of a provisioned cluster or the name of a Serverless workgroup")
	case c.ClusterIdentifier != "" && c.WorkgroupName != "":
		return invalid("workgroup_name", "set the cluster identifier or the Serverless workgroup, not both")
	case c.ClusterIdentifier != "" && !clusterIDPattern.MatchString(c.ClusterIdentifier):
		return invalid("cluster_identifier", "a cluster identifier is lower-case letters, digits and hyphens, starting with a letter")
	case c.WorkgroupName != "" && !workgroupPattern.MatchString(c.WorkgroupName):
		return invalid("workgroup_name", "a workgroup name is 3 to 64 lower-case letters, digits and hyphens")
	case c.WorkgroupName != "" && c.DBUser != "":
		return invalid("db_user", "a database user applies to provisioned clusters only; a workgroup signs in with a secret or the AWS identity")
	case c.SecretARN != "" && c.DBUser != "":
		return invalid("db_user", "set a secret or a database user, not both")
	case c.SecretARN != "" && !secretARNPattern.MatchString(c.SecretARN):
		return invalid("secret_arn", "secret_arn must be a Secrets Manager secret ARN: arn:aws:secretsmanager:<region>:<account>:secret:<name>")
	}
	for field, name := range map[string]string{"database": c.Database, "query_database": c.QueryDatabase, "db_user": c.DBUser} {
		if name != "" && !identPattern.MatchString(name) {
			return invalid(field, fmt.Sprintf("%q is not a plain Redshift name", name))
		}
	}
	return nil
}

// Validate checks the config and derives the identity token audience when the pipeline signs in with Marmot's identity.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := config.Federate(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// target is where every Data API statement runs and how it signs in.
type target struct {
	cluster   string
	workgroup string
	secretARN string
	dbUser    string
}

func (c *Config) target() target {
	return target{cluster: c.ClusterIdentifier, workgroup: c.WorkgroupName, secretARN: c.SecretARN, dbUser: c.DBUser}
}

func (c *Config) wantDatabase(name string) bool {
	if slices.Contains(c.ExcludeDatabases, name) {
		return false
	}
	return len(c.Databases) == 0 || slices.Contains(c.Databases, name)
}

func (c *Config) assetMRN(assetType string, path ...string) string {
	return c.AssetMRN(assetType, provider, path...)
}

// Discover catalogues the cluster or workgroup and every database in scope.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	cl, err := s.clients(ctx, config)
	if err != nil {
		return nil, err
	}
	d := &discovery{config: config, cl: cl, run: s.runner(cl.data, config.target())}
	return d.discover(ctx)
}

func (s *Source) runner(api dataAPI, t target) *runner {
	r := &runner{api: api, target: t, pollEvery: s.pollEvery}
	if r.pollEvery == 0 {
		r.pollEvery = 100 * time.Millisecond
	}
	return r
}

func str(p *string) string { return aws.ToString(p) }
