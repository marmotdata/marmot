package powerbi

// Asset types.
const (
	workspaceType     = "Workspace"
	semanticModelType = "Semantic Model"
	tableType         = "Table"
	reportType        = "Report"
	dashboardType     = "Dashboard"
	dataflowType      = "Dataflow"
	datamartType      = "Datamart"
)

// WorkspaceFields represents Power BI workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	WorkspaceID           string `json:"workspace_id" metadata:"workspace_id" description:"Workspace ID"`
	Type                  string `json:"type" metadata:"type" description:"Workspace, PersonalGroup or another type the scan reports"`
	State                 string `json:"state" metadata:"state" description:"Workspace state, such as Active"`
	IsOnDedicatedCapacity bool   `json:"is_on_dedicated_capacity" metadata:"is_on_dedicated_capacity" description:"Whether the workspace runs on a Premium or Fabric capacity"`
	CapacityID            string `json:"capacity_id" metadata:"capacity_id" description:"Capacity the workspace is assigned to"`
	URL                   string `json:"url" metadata:"url" description:"Workspace web URL"`
}

// SemanticModelFields represents Power BI semantic model metadata fields
// +marmot:metadata
type SemanticModelFields struct {
	DatasetID           string   `json:"dataset_id" metadata:"dataset_id" description:"Semantic model (dataset) ID"`
	WorkspaceID         string   `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace holding it"`
	Workspace           string   `json:"workspace" metadata:"workspace" description:"Name of the workspace holding it"`
	ConfiguredBy        string   `json:"configured_by" metadata:"configured_by" description:"Owner of the semantic model"`
	CreatedAt           string   `json:"created_at" metadata:"created_at" description:"When it was created"`
	TargetStorageMode   string   `json:"target_storage_mode" metadata:"target_storage_mode" description:"Storage mode, such as Abf for the small format or PremiumFiles for the large one"`
	ContentProviderType string   `json:"content_provider_type" metadata:"content_provider_type" description:"How it was made, such as PbixInImportMode"`
	Endorsement         string   `json:"endorsement" metadata:"endorsement" description:"Promoted or Certified"`
	CertifiedBy         string   `json:"certified_by" metadata:"certified_by" description:"Who certified it"`
	SensitivityLabelID  string   `json:"sensitivity_label_id" metadata:"sensitivity_label_id" description:"ID of its sensitivity label"`
	DatasourceTypes     []string `json:"datasource_types" metadata:"datasource_types" description:"Types of the datasources it reads, such as Sql or Snowflake"`
	TableCount          int      `json:"table_count" metadata:"table_count" description:"Number of tables, without the date tables Power BI makes itself"`
	URL                 string   `json:"url" metadata:"url" description:"Semantic model web URL"`
}

// TableFields represents Power BI semantic model table metadata fields
// +marmot:metadata
type TableFields struct {
	DatasetID    string `json:"dataset_id" metadata:"dataset_id" description:"ID of the semantic model holding the table"`
	Dataset      string `json:"dataset" metadata:"dataset" description:"Name of the semantic model holding the table"`
	WorkspaceID  string `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace"`
	Workspace    string `json:"workspace" metadata:"workspace" description:"Name of the workspace"`
	IsHidden     bool   `json:"is_hidden" metadata:"is_hidden" description:"Whether the table is hidden from report authors"`
	ColumnCount  int    `json:"column_count" metadata:"column_count" description:"Number of columns"`
	MeasureCount int    `json:"measure_count" metadata:"measure_count" description:"Number of measures"`
}

// ReportFields represents Power BI report metadata fields
// +marmot:metadata
type ReportFields struct {
	ReportID           string `json:"report_id" metadata:"report_id" description:"Report ID"`
	WorkspaceID        string `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace"`
	Workspace          string `json:"workspace" metadata:"workspace" description:"Name of the workspace"`
	ReportType         string `json:"report_type" metadata:"report_type" description:"PowerBIReport or PaginatedReport"`
	DatasetID          string `json:"dataset_id" metadata:"dataset_id" description:"ID of the semantic model it reads"`
	CreatedAt          string `json:"created_at" metadata:"created_at" description:"When it was created"`
	ModifiedAt         string `json:"modified_at" metadata:"modified_at" description:"When it was last changed"`
	CreatedBy          string `json:"created_by" metadata:"created_by" description:"Who created it"`
	ModifiedBy         string `json:"modified_by" metadata:"modified_by" description:"Who last changed it"`
	AppID              string `json:"app_id" metadata:"app_id" description:"ID of the app it was published in, for a report in an app"`
	Endorsement        string `json:"endorsement" metadata:"endorsement" description:"Promoted or Certified"`
	CertifiedBy        string `json:"certified_by" metadata:"certified_by" description:"Who certified it"`
	SensitivityLabelID string `json:"sensitivity_label_id" metadata:"sensitivity_label_id" description:"ID of its sensitivity label"`
	URL                string `json:"url" metadata:"url" description:"Report web URL"`
}

// DashboardFields represents Power BI dashboard metadata fields
// +marmot:metadata
type DashboardFields struct {
	DashboardID        string `json:"dashboard_id" metadata:"dashboard_id" description:"Dashboard ID"`
	WorkspaceID        string `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace"`
	Workspace          string `json:"workspace" metadata:"workspace" description:"Name of the workspace"`
	IsReadOnly         bool   `json:"is_read_only" metadata:"is_read_only" description:"Whether the dashboard is read-only"`
	TileCount          int    `json:"tile_count" metadata:"tile_count" description:"Number of tiles"`
	DataClassification string `json:"data_classification" metadata:"data_classification" description:"Data classification tag"`
	AppID              string `json:"app_id" metadata:"app_id" description:"ID of the app it was published in, for a dashboard in an app"`
	SensitivityLabelID string `json:"sensitivity_label_id" metadata:"sensitivity_label_id" description:"ID of its sensitivity label"`
	URL                string `json:"url" metadata:"url" description:"Dashboard web URL"`
}

// DataflowFields represents Power BI dataflow metadata fields
// +marmot:metadata
type DataflowFields struct {
	DataflowID         string   `json:"dataflow_id" metadata:"dataflow_id" description:"Dataflow ID"`
	WorkspaceID        string   `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace"`
	Workspace          string   `json:"workspace" metadata:"workspace" description:"Name of the workspace"`
	ConfiguredBy       string   `json:"configured_by" metadata:"configured_by" description:"Owner of the dataflow"`
	ModifiedBy         string   `json:"modified_by" metadata:"modified_by" description:"Who last changed it"`
	ModifiedAt         string   `json:"modified_at" metadata:"modified_at" description:"When it was last changed"`
	Endorsement        string   `json:"endorsement" metadata:"endorsement" description:"Promoted or Certified"`
	CertifiedBy        string   `json:"certified_by" metadata:"certified_by" description:"Who certified it"`
	SensitivityLabelID string   `json:"sensitivity_label_id" metadata:"sensitivity_label_id" description:"ID of its sensitivity label"`
	DatasourceTypes    []string `json:"datasource_types" metadata:"datasource_types" description:"Types of the datasources it reads"`
	URL                string   `json:"url" metadata:"url" description:"Dataflow web URL"`
}

// DatamartFields represents Power BI datamart metadata fields
// +marmot:metadata
type DatamartFields struct {
	DatamartID         string   `json:"datamart_id" metadata:"datamart_id" description:"Datamart ID"`
	WorkspaceID        string   `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace"`
	Workspace          string   `json:"workspace" metadata:"workspace" description:"Name of the workspace"`
	DatamartType       string   `json:"datamart_type" metadata:"datamart_type" description:"Datamart type, such as Sql"`
	State              string   `json:"state" metadata:"state" description:"Datamart state"`
	ConfiguredBy       string   `json:"configured_by" metadata:"configured_by" description:"Owner of the datamart"`
	ModifiedBy         string   `json:"modified_by" metadata:"modified_by" description:"Who last changed it"`
	ModifiedAt         string   `json:"modified_at" metadata:"modified_at" description:"When it was last changed"`
	Endorsement        string   `json:"endorsement" metadata:"endorsement" description:"Promoted or Certified"`
	CertifiedBy        string   `json:"certified_by" metadata:"certified_by" description:"Who certified it"`
	SensitivityLabelID string   `json:"sensitivity_label_id" metadata:"sensitivity_label_id" description:"ID of its sensitivity label"`
	DatasourceTypes    []string `json:"datasource_types" metadata:"datasource_types" description:"Types of the datasources it reads"`
}
