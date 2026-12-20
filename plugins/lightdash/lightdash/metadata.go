package lightdash

// OrganizationFields represents Lightdash organization metadata fields
// +marmot:metadata
type OrganizationFields struct {
	OrganizationUUID string `json:"organization_uuid" metadata:"organization_uuid" description:"Lightdash organization UUID"`
}

// ProjectFields represents Lightdash project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectUUID       string `json:"project_uuid" metadata:"project_uuid" description:"Lightdash project UUID"`
	ProjectType       string `json:"project_type" metadata:"project_type" description:"DEFAULT for a project, PREVIEW for a preview project"`
	CreatedBy         string `json:"created_by" metadata:"created_by" description:"Name of the user who created the project"`
	UpstreamProject   string `json:"upstream_project_uuid" metadata:"upstream_project_uuid" description:"Project a preview project was copied from"`
	WarehouseType     string `json:"warehouse_type" metadata:"warehouse_type" description:"Warehouse the project queries, such as snowflake or postgres"`
	WarehouseHost     string `json:"warehouse_host" metadata:"warehouse_host" description:"Warehouse host, or the Databricks workspace host"`
	WarehousePort     string `json:"warehouse_port" metadata:"warehouse_port" description:"Warehouse port"`
	WarehouseDatabase string `json:"warehouse_database" metadata:"warehouse_database" description:"Default database, BigQuery project or Databricks catalog"`
	WarehouseSchema   string `json:"warehouse_schema" metadata:"warehouse_schema" description:"Default schema or BigQuery dataset"`
	WarehouseAccount  string `json:"warehouse_account" metadata:"warehouse_account" description:"Snowflake account"`
	DBTConnectionType string `json:"dbt_connection_type" metadata:"dbt_connection_type" description:"Where Lightdash reads the dbt project from, such as github, dbt_cloud_ide or none"`
	DBTRepository     string `json:"dbt_repository" metadata:"dbt_repository" description:"Git repository of the dbt project"`
	DBTBranch         string `json:"dbt_branch" metadata:"dbt_branch" description:"Branch of the dbt project Lightdash compiles"`
	DBTProjectSubPath string `json:"dbt_project_sub_path" metadata:"dbt_project_sub_path" description:"Folder of the dbt project inside the repository"`
	DBTHostDomain     string `json:"dbt_host_domain" metadata:"dbt_host_domain" description:"Git host of the repository, when not the provider's public one"`
	DBTTarget         string `json:"dbt_target" metadata:"dbt_target" description:"dbt target Lightdash compiles with"`
	DBTEnvironmentID  string `json:"dbt_environment_id" metadata:"dbt_environment_id" description:"dbt Cloud environment, for a dbt Cloud project"`
	DBTVersion        string `json:"dbt_version" metadata:"dbt_version" description:"dbt version Lightdash compiles with"`
}

// SpaceFields represents Lightdash space metadata fields
// +marmot:metadata
type SpaceFields struct {
	SpaceUUID       string `json:"space_uuid" metadata:"space_uuid" description:"Lightdash space UUID"`
	ProjectUUID     string `json:"project_uuid" metadata:"project_uuid" description:"Project the space belongs to"`
	ParentSpaceUUID string `json:"parent_space_uuid" metadata:"parent_space_uuid" description:"Space this one is nested in"`
	Path            string `json:"path" metadata:"path" description:"Position of the space in the project's space tree"`
}

// ExploreFields represents Lightdash explore metadata fields
// +marmot:metadata
type ExploreFields struct {
	ExploreName    string   `json:"explore_name" metadata:"explore_name" description:"Explore name in Lightdash"`
	ProjectUUID    string   `json:"project_uuid" metadata:"project_uuid" description:"Project the explore belongs to"`
	ExploreType    string   `json:"explore_type" metadata:"explore_type" description:"Explore type, such as default or virtual"`
	BaseTable      string   `json:"base_table" metadata:"base_table" description:"Table the explore starts from"`
	JoinedTables   []string `json:"joined_tables" metadata:"joined_tables" description:"Tables the explore joins"`
	Database       string   `json:"database" metadata:"database" description:"Database of the base table"`
	Schema         string   `json:"schema" metadata:"schema" description:"Schema of the base table"`
	SQLTable       string   `json:"sql_table" metadata:"sql_table" description:"Relation the base table reads"`
	DBTModel       string   `json:"dbt_model" metadata:"dbt_model" description:"dbt unique ID of the base table's model"`
	TargetDatabase string   `json:"target_database" metadata:"target_database" description:"dbt adapter the project compiles for"`
	GroupLabel     string   `json:"group_label" metadata:"group_label" description:"Menu group of the explore"`
	YMLPath        string   `json:"yml_path" metadata:"yml_path" description:"dbt YAML file that defines the model"`
	SQLPath        string   `json:"sql_path" metadata:"sql_path" description:"dbt SQL file of the model"`
	Errors         []string `json:"errors" metadata:"errors" description:"Compile errors that keep the explore from being used"`
}

// ChartFields represents Lightdash saved chart metadata fields
// +marmot:metadata
type ChartFields struct {
	ChartUUID     string   `json:"chart_uuid" metadata:"chart_uuid" description:"Lightdash saved chart UUID"`
	ProjectUUID   string   `json:"project_uuid" metadata:"project_uuid" description:"Project the chart belongs to"`
	SpaceUUID     string   `json:"space_uuid" metadata:"space_uuid" description:"Space the chart is saved in"`
	DashboardUUID string   `json:"dashboard_uuid" metadata:"dashboard_uuid" description:"Dashboard the chart was saved in, for a chart that belongs to one dashboard"`
	Slug          string   `json:"slug" metadata:"slug" description:"Chart slug"`
	Explore       string   `json:"explore" metadata:"explore" description:"Explore the chart queries"`
	Dimensions    []string `json:"dimensions" metadata:"dimensions" description:"Dimension field IDs the chart selects"`
	Metrics       []string `json:"metrics" metadata:"metrics" description:"Metric field IDs the chart selects"`
	ChartKind     string   `json:"chart_kind" metadata:"chart_kind" description:"Chart kind, such as line or table"`
	ChartType     string   `json:"chart_type" metadata:"chart_type" description:"Visualization type, such as cartesian or big_number"`
	CreatedAt     string   `json:"created_at" metadata:"created_at" description:"When the chart was created"`
	UpdatedAt     string   `json:"updated_at" metadata:"updated_at" description:"When the chart was last changed"`
	UpdatedBy     string   `json:"updated_by" metadata:"updated_by" description:"Name of the user who last changed the chart"`
}

// DashboardFields represents Lightdash dashboard metadata fields
// +marmot:metadata
type DashboardFields struct {
	DashboardUUID string `json:"dashboard_uuid" metadata:"dashboard_uuid" description:"Lightdash dashboard UUID"`
	ProjectUUID   string `json:"project_uuid" metadata:"project_uuid" description:"Project the dashboard belongs to"`
	SpaceUUID     string `json:"space_uuid" metadata:"space_uuid" description:"Space the dashboard is saved in"`
	Slug          string `json:"slug" metadata:"slug" description:"Dashboard slug"`
	TileCount     int    `json:"tile_count" metadata:"tile_count" description:"Number of saved chart tiles on the dashboard"`
	CreatedAt     string `json:"created_at" metadata:"created_at" description:"When the dashboard was created"`
	UpdatedAt     string `json:"updated_at" metadata:"updated_at" description:"When the dashboard was last changed"`
	UpdatedBy     string `json:"updated_by" metadata:"updated_by" description:"Name of the user who last changed the dashboard"`
	Owner         string `json:"owner" metadata:"owner" description:"Email address of the dashboard's owner, or their name without one"`
}
