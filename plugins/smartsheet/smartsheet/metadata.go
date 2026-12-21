package smartsheet

// WorkspaceFields represents Smartsheet workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	WorkspaceID string `json:"workspace_id" metadata:"workspace_id" description:"Smartsheet workspace ID"`
	AccessLevel string `json:"access_level" metadata:"access_level" description:"Access the token's user has to the workspace, such as VIEWER, EDITOR or OWNER"`
	URL         string `json:"url" metadata:"url" description:"Workspace URL in Smartsheet"`
}

// FolderFields represents Smartsheet folder metadata fields
// +marmot:metadata
type FolderFields struct {
	FolderID       string `json:"folder_id" metadata:"folder_id" description:"Smartsheet folder ID"`
	Workspace      string `json:"workspace" metadata:"workspace" description:"Name of the workspace the folder is in"`
	WorkspaceID    string `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace the folder is in"`
	ParentFolderID string `json:"parent_folder_id" metadata:"parent_folder_id" description:"ID of the folder this folder is nested in, if any"`
	URL            string `json:"url" metadata:"url" description:"Folder URL in Smartsheet"`
}

// SheetFields represents Smartsheet sheet metadata fields
// +marmot:metadata
type SheetFields struct {
	SheetID          string   `json:"sheet_id" metadata:"sheet_id" description:"Smartsheet sheet ID"`
	Workspace        string   `json:"workspace" metadata:"workspace" description:"Name of the workspace the sheet is in"`
	WorkspaceID      string   `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace the sheet is in"`
	Folder           string   `json:"folder" metadata:"folder" description:"Name of the folder the sheet is in, if any"`
	FolderID         string   `json:"folder_id" metadata:"folder_id" description:"ID of the folder the sheet is in, if any"`
	AccessLevel      string   `json:"access_level" metadata:"access_level" description:"Access the token's user has to the sheet, such as VIEWER, EDITOR or OWNER"`
	CreatedAt        string   `json:"created_at" metadata:"created_at" description:"When the sheet was created in Smartsheet"`
	ColumnCount      int      `json:"column_count" metadata:"column_count" description:"Number of columns in the sheet"`
	SourceSheets     []string `json:"source_sheets" metadata:"source_sheets" description:"IDs of the sheets the sheet's cross-sheet references read"`
	ColumnsTruncated bool     `json:"columns_truncated" metadata:"columns_truncated" description:"Set when the sheet has more columns than the plugin keeps"`
	URL              string   `json:"url" metadata:"url" description:"Sheet URL in Smartsheet"`
}

// ReportFields represents Smartsheet report metadata fields
// +marmot:metadata
type ReportFields struct {
	ReportID         string   `json:"report_id" metadata:"report_id" description:"Smartsheet report ID"`
	Workspace        string   `json:"workspace" metadata:"workspace" description:"Name of the workspace the report is in"`
	WorkspaceID      string   `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace the report is in"`
	Folder           string   `json:"folder" metadata:"folder" description:"Name of the folder the report is in, if any"`
	FolderID         string   `json:"folder_id" metadata:"folder_id" description:"ID of the folder the report is in, if any"`
	AccessLevel      string   `json:"access_level" metadata:"access_level" description:"Access the token's user has to the report, such as VIEWER, EDITOR or OWNER"`
	CreatedAt        string   `json:"created_at" metadata:"created_at" description:"When the report was created in Smartsheet"`
	SourceSheets     []string `json:"source_sheets" metadata:"source_sheets" description:"IDs of the sheets the report reads rows from"`
	SourceWorkspaces []string `json:"source_workspaces" metadata:"source_workspaces" description:"IDs of the workspaces whose every sheet the report reads rows from"`
	URL              string   `json:"url" metadata:"url" description:"Report URL in Smartsheet"`
}

// DashboardFields represents Smartsheet dashboard metadata fields
// +marmot:metadata
type DashboardFields struct {
	DashboardID       string   `json:"dashboard_id" metadata:"dashboard_id" description:"Smartsheet dashboard ID, which the API calls a sight ID"`
	Workspace         string   `json:"workspace" metadata:"workspace" description:"Name of the workspace the dashboard is in"`
	WorkspaceID       string   `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace the dashboard is in"`
	Folder            string   `json:"folder" metadata:"folder" description:"Name of the folder the dashboard is in, if any"`
	FolderID          string   `json:"folder_id" metadata:"folder_id" description:"ID of the folder the dashboard is in, if any"`
	AccessLevel       string   `json:"access_level" metadata:"access_level" description:"Access the token's user has to the dashboard, such as VIEWER, EDITOR or OWNER"`
	CreatedAt         string   `json:"created_at" metadata:"created_at" description:"When the dashboard was created in Smartsheet"`
	WidgetCount       int      `json:"widget_count" metadata:"widget_count" description:"Number of widgets on the dashboard"`
	ReferencedSheets  []string `json:"referenced_sheets" metadata:"referenced_sheets" description:"IDs of the sheets the dashboard's widgets show or link to"`
	ReferencedReports []string `json:"referenced_reports" metadata:"referenced_reports" description:"IDs of the reports the dashboard's widgets show or link to"`
	URL               string   `json:"url" metadata:"url" description:"Dashboard URL in Smartsheet"`
}
