package tableau

// The structs here document the metadata each asset type carries; Meta lists them as AssetSchemas.

// WorkbookFields describes Workbook assets.
type WorkbookFields struct {
	LUID                    string   `metadata:"luid" description:"Workbook id in the REST API"`
	Project                 string   `metadata:"project" description:"Project the workbook is in"`
	ProjectPath             string   `metadata:"project_path" description:"Project path from the top-level project, joined by slashes"`
	Owner                   string   `metadata:"owner" description:"Username of the owner"`
	OwnerName               string   `metadata:"owner_name" description:"Display name of the owner"`
	URL                     string   `metadata:"url" description:"Link to the workbook"`
	CreatedAt               string   `metadata:"created_at" description:"When the workbook was first published"`
	UpdatedAt               string   `metadata:"updated_at" description:"When the workbook was last published"`
	TableauTags             []string `metadata:"tableau_tags" description:"Tags applied in Tableau"`
	SheetCount              int      `metadata:"sheet_count" description:"Number of worksheets"`
	DashboardCount          int      `metadata:"dashboard_count" description:"Number of dashboards"`
	ExtractRefreshSchedules []string `metadata:"extract_refresh_schedules" description:"Scheduled extract refreshes, as refresh type and frequency"`
}

// SheetFields describes Chart assets, one per worksheet.
type SheetFields struct {
	LUID      string `metadata:"luid" description:"View id in the REST API"`
	Workbook  string `metadata:"workbook" description:"Workbook the sheet is in"`
	Project   string `metadata:"project" description:"Project the workbook is in"`
	Path      string `metadata:"path" description:"View path, workbook/sheet, empty for a hidden sheet"`
	URL       string `metadata:"url" description:"Link to the view"`
	CreatedAt string `metadata:"created_at" description:"When the sheet was created"`
	UpdatedAt string `metadata:"updated_at" description:"When the sheet was last changed"`
}

// DashboardFields describes Dashboard assets.
type DashboardFields struct {
	LUID       string `metadata:"luid" description:"View id in the REST API"`
	Workbook   string `metadata:"workbook" description:"Workbook the dashboard is in"`
	Project    string `metadata:"project" description:"Project the workbook is in"`
	Path       string `metadata:"path" description:"View path, workbook/dashboard"`
	URL        string `metadata:"url" description:"Link to the dashboard"`
	SheetCount int    `metadata:"sheet_count" description:"Number of worksheets on the dashboard"`
	CreatedAt  string `metadata:"created_at" description:"When the dashboard was created"`
	UpdatedAt  string `metadata:"updated_at" description:"When the dashboard was last changed"`
}

// DataSourceFields describes Data Source assets, published or embedded in a workbook.
type DataSourceFields struct {
	Kind                    string   `metadata:"kind" description:"published, or embedded in a workbook"`
	LUID                    string   `metadata:"luid" description:"Data source id in the REST API, for a published data source"`
	Project                 string   `metadata:"project" description:"Project the data source, or its workbook, is in"`
	ProjectPath             string   `metadata:"project_path" description:"Project path from the top-level project, joined by slashes"`
	Workbook                string   `metadata:"workbook" description:"Workbook an embedded data source belongs to"`
	Owner                   string   `metadata:"owner" description:"Username of the owner of a published data source"`
	OwnerName               string   `metadata:"owner_name" description:"Display name of the owner"`
	URL                     string   `metadata:"url" description:"Link to a published data source"`
	HasExtracts             bool     `metadata:"has_extracts" description:"Whether the data source uses an extract"`
	Certified               bool     `metadata:"certified" description:"Whether the data source is certified"`
	ConnectionTypes         []string `metadata:"connection_types" description:"Connection types of the tables it reads"`
	UpstreamTables          []string `metadata:"upstream_tables" description:"Tables it reads, as Tableau names them"`
	TableauTags             []string `metadata:"tableau_tags" description:"Tags applied in Tableau"`
	CreatedAt               string   `metadata:"created_at" description:"When the data source was created"`
	UpdatedAt               string   `metadata:"updated_at" description:"When the data source was last changed"`
	ExtractRefreshSchedules []string `metadata:"extract_refresh_schedules" description:"Scheduled extract refreshes, as refresh type and frequency"`
}

// FieldColumn describes the columns of a Data Source asset, one per Tableau field.
type FieldColumn struct {
	Name        string `metadata:"name" description:"Field name"`
	DataType    string `metadata:"data_type" description:"Field data type, in lower case"`
	Description string `metadata:"description" description:"Field description"`
	Role        string `metadata:"role" description:"dimension or measure"`
	Expression  string `metadata:"expression" description:"Formula of a calculated field"`
}
