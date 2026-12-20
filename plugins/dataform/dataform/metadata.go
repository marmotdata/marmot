package dataform

// RepositoryFields represents Dataform repository metadata fields
// +marmot:metadata
type RepositoryFields struct {
	RepositoryID   string            `json:"repository_id" metadata:"repository_id" description:"Dataform repository ID"`
	ProjectID      string            `json:"project_id" metadata:"project_id" description:"Google Cloud project of the repository"`
	Location       string            `json:"location" metadata:"location" description:"Region of the repository"`
	DisplayName    string            `json:"display_name" metadata:"display_name" description:"Display name of the repository"`
	ServiceAccount string            `json:"service_account" metadata:"service_account" description:"Service account workflow invocations run as"`
	GitRemoteURL   string            `json:"git_remote_url" metadata:"git_remote_url" description:"Git remote the repository is linked to"`
	DefaultBranch  string            `json:"default_branch" metadata:"default_branch" description:"Default branch of the Git remote"`
	Labels         map[string]string `json:"labels" metadata:"labels" description:"Repository labels"`
	ReleaseConfigs []string          `json:"release_configs" metadata:"release_configs" description:"Release configs whose compiled actions were read"`
	CreatedAt      string            `json:"created_at" metadata:"created_at" description:"When the repository was created"`
}

// WorkflowFields represents Dataform workflow config metadata fields
// +marmot:metadata
type WorkflowFields struct {
	WorkflowConfigID    string   `json:"workflow_config_id" metadata:"workflow_config_id" description:"Workflow config ID"`
	Repository          string   `json:"repository" metadata:"repository" description:"Repository the workflow config belongs to"`
	ReleaseConfig       string   `json:"release_config" metadata:"release_config" description:"Release config whose compilation the workflow config runs"`
	GitCommitish        string   `json:"git_commitish" metadata:"git_commitish" description:"Branch, tag or commit the release config compiles"`
	CronSchedule        string   `json:"cron_schedule" metadata:"cron_schedule" description:"Cron schedule of automatic runs"`
	TimeZone            string   `json:"time_zone" metadata:"time_zone" description:"Time zone of the cron schedule"`
	Disabled            bool     `json:"disabled" metadata:"disabled" description:"Whether automatic runs are turned off"`
	IncludedTags        []string `json:"included_tags" metadata:"included_tags" description:"Tags of the actions the workflow config runs"`
	IncludedTargets     []string `json:"included_targets" metadata:"included_targets" description:"Actions the workflow config runs, as project.dataset.name"`
	IncludeDependencies bool     `json:"include_dependencies" metadata:"include_dependencies" description:"Whether the dependencies of the included actions run too"`
	IncludeDependents   bool     `json:"include_dependents" metadata:"include_dependents" description:"Whether the dependents of the included actions run too"`
	FullRefresh         bool     `json:"full_refresh" metadata:"full_refresh" description:"Whether incremental tables are rebuilt in full"`
	ServiceAccount      string   `json:"service_account" metadata:"service_account" description:"Service account the runs use"`
	CreatedAt           string   `json:"created_at" metadata:"created_at" description:"When the workflow config was created"`
}

// TableFields represents the metadata Dataform adds to the BigQuery tables and views it builds
// +marmot:metadata
type TableFields struct {
	Repository          string   `json:"dataform_repository" metadata:"dataform_repository" description:"Dataform repository that builds the table"`
	ActionType          string   `json:"dataform_action_type" metadata:"dataform_action_type" description:"What Dataform builds: table, view, incremental_table, materialized_view or operations"`
	FilePath            string   `json:"dataform_file_path" metadata:"dataform_file_path" description:"File that defines the action, relative to the repository root"`
	Disabled            bool     `json:"dataform_disabled" metadata:"dataform_disabled" description:"Whether the action is disabled"`
	PartitionExpression string   `json:"partition_expression" metadata:"partition_expression" description:"Expression the table is partitioned by"`
	ClusterExpressions  []string `json:"cluster_expressions" metadata:"cluster_expressions" description:"Columns or expressions the table is clustered by"`
	TableFormat         string   `json:"table_format" metadata:"table_format" description:"Table format, such as ICEBERG"`
	UniqueKey           []string `json:"unique_key" metadata:"unique_key" description:"Columns that make a row of an incremental table unique"`
}

// AssertionFields represents Dataform assertion metadata fields
// +marmot:metadata
type AssertionFields struct {
	Repository   string   `json:"repository" metadata:"repository" description:"Dataform repository the assertion belongs to"`
	Dataset      string   `json:"dataset" metadata:"dataset" description:"Project and dataset of the view the assertion creates"`
	FilePath     string   `json:"file_path" metadata:"file_path" description:"File that defines the assertion"`
	Disabled     bool     `json:"disabled" metadata:"disabled" description:"Whether the assertion is disabled"`
	TestedTables []string `json:"tested_tables" metadata:"tested_tables" description:"Tables the assertion tests, as project.dataset.name"`
}

// ProcessFields represents Data Lineage process metadata fields
// +marmot:metadata
type ProcessFields struct {
	ProcessID        string `json:"process_id" metadata:"process_id" description:"Data Lineage process ID"`
	ProjectID        string `json:"project_id" metadata:"project_id" description:"Project the process is recorded in"`
	Location         string `json:"location" metadata:"location" description:"Data Lineage location of the process"`
	OriginSourceType string `json:"origin_source_type" metadata:"origin_source_type" description:"System that reported the process, such as BIGQUERY or COMPOSER"`
	OriginName       string `json:"origin_name" metadata:"origin_name" description:"Resource of the system that reported the process"`
}
