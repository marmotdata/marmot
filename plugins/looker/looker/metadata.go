package looker

// FolderFields represents Looker folder metadata fields
// +marmot:metadata
type FolderFields struct {
	FolderID   string `json:"folder_id" metadata:"folder_id" description:"Looker folder ID"`
	ParentID   string `json:"parent_id" metadata:"parent_id" description:"ID of the folder this one sits in"`
	IsPersonal bool   `json:"is_personal" metadata:"is_personal" description:"Whether the folder is a user's personal folder or inside one"`
	CreatedAt  string `json:"created_at" metadata:"created_at" description:"When the folder was created"`
	Owner      string `json:"owner" metadata:"owner" description:"Email address of the user who created the folder"`
}

// ProjectFields represents LookML project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectID           string `json:"project_id" metadata:"project_id" description:"LookML project ID"`
	UsesGit             bool   `json:"uses_git" metadata:"uses_git" description:"Whether the project is backed by a Git repository"`
	GitRemoteURL        string `json:"git_remote_url" metadata:"git_remote_url" description:"Git repository of the project, without any credentials"`
	GitProductionBranch string `json:"git_production_branch" metadata:"git_production_branch" description:"Branch Looker deploys to production"`
	ValidationRequired  bool   `json:"validation_required" metadata:"validation_required" description:"Whether LookML must validate before it can be committed"`
	PullRequestMode     string `json:"pull_request_mode" metadata:"pull_request_mode" description:"Whether pull requests are off, links or required"`
}

// ModelFields represents LookML model metadata fields
// +marmot:metadata
type ModelFields struct {
	ModelName          string   `json:"model_name" metadata:"model_name" description:"LookML model name"`
	ProjectName        string   `json:"project_name" metadata:"project_name" description:"LookML project the model belongs to"`
	AllowedConnections []string `json:"allowed_connections" metadata:"allowed_connections" description:"Connections the model may use, when it is limited to some"`
}

// ExploreFields represents Looker explore metadata fields
// +marmot:metadata
type ExploreFields struct {
	ModelName    string   `json:"model_name" metadata:"model_name" description:"LookML model of the explore"`
	ExploreName  string   `json:"explore_name" metadata:"explore_name" description:"Explore name in LookML"`
	ProjectName  string   `json:"project_name" metadata:"project_name" description:"LookML project the explore is defined in"`
	BaseView     string   `json:"base_view" metadata:"base_view" description:"View the explore starts from"`
	SQLTableName string   `json:"sql_table_name" metadata:"sql_table_name" description:"Table the base view reads"`
	Connection   string   `json:"connection" metadata:"connection" description:"Looker connection the explore queries"`
	Dialect      string   `json:"dialect" metadata:"dialect" description:"SQL dialect of that connection"`
	Hidden       bool     `json:"hidden" metadata:"hidden" description:"Whether the explore is hidden from the explore menu"`
	GroupLabel   string   `json:"group_label" metadata:"group_label" description:"Menu group of the explore"`
	SourceFile   string   `json:"source_file" metadata:"source_file" description:"LookML file the explore is defined in"`
	JoinedViews  []string `json:"joined_views" metadata:"joined_views" description:"Views the explore joins"`
}

// ViewFields represents LookML view metadata fields
// +marmot:metadata
type ViewFields struct {
	ProjectName  string `json:"project_name" metadata:"project_name" description:"LookML project the view is defined in"`
	ViewName     string `json:"view_name" metadata:"view_name" description:"View name in LookML"`
	SQLTableName string `json:"sql_table_name" metadata:"sql_table_name" description:"Table the view reads"`
	Connection   string `json:"connection" metadata:"connection" description:"Looker connection of the first explore that uses the view"`
}

// LookFields represents Looker Look metadata fields
// +marmot:metadata
type LookFields struct {
	LookID    string   `json:"look_id" metadata:"look_id" description:"Looker Look ID"`
	FolderID  string   `json:"folder_id" metadata:"folder_id" description:"Folder the Look is saved in"`
	Model     string   `json:"model" metadata:"model" description:"LookML model of the Look's query"`
	Explore   string   `json:"explore" metadata:"explore" description:"Explore of the Look's query"`
	Fields    []string `json:"fields" metadata:"fields" description:"Fields the Look's query selects"`
	Public    bool     `json:"public" metadata:"public" description:"Whether the Look is shared publicly"`
	CreatedAt string   `json:"created_at" metadata:"created_at" description:"When the Look was created"`
	Owner     string   `json:"owner" metadata:"owner" description:"Email address of the Look's owner"`
}

// DashboardFields represents Looker dashboard metadata fields
// +marmot:metadata
type DashboardFields struct {
	DashboardID string `json:"dashboard_id" metadata:"dashboard_id" description:"Looker dashboard ID"`
	FolderID    string `json:"folder_id" metadata:"folder_id" description:"Folder the dashboard is saved in"`
	Hidden      bool   `json:"hidden" metadata:"hidden" description:"Whether the dashboard is hidden"`
	TileCount   int    `json:"tile_count" metadata:"tile_count" description:"Number of query tiles on the dashboard"`
	CreatedAt   string `json:"created_at" metadata:"created_at" description:"When the dashboard was created"`
	Owner       string `json:"owner" metadata:"owner" description:"Email address of the dashboard's owner"`
}

// TileFields represents Looker dashboard tile metadata fields
// +marmot:metadata
type TileFields struct {
	ElementID   string   `json:"element_id" metadata:"element_id" description:"Looker dashboard element ID"`
	DashboardID string   `json:"dashboard_id" metadata:"dashboard_id" description:"Dashboard the tile is on"`
	ElementType string   `json:"element_type" metadata:"element_type" description:"Element type, such as vis or data"`
	LookID      string   `json:"look_id" metadata:"look_id" description:"Look the tile shows, when it is a Look tile"`
	Model       string   `json:"model" metadata:"model" description:"LookML model of the tile's query"`
	Explore     string   `json:"explore" metadata:"explore" description:"Explore of the tile's query"`
	Fields      []string `json:"fields" metadata:"fields" description:"Fields the tile's query selects"`
}

// ConnectionFields represents Looker database connection metadata fields
// +marmot:metadata
type ConnectionFields struct {
	ConnectionName string `json:"connection_name" metadata:"connection_name" description:"Looker connection name"`
	Dialect        string `json:"dialect" metadata:"dialect" description:"SQL dialect of the connection"`
	Host           string `json:"host" metadata:"host" description:"Database host, or the project for BigQuery"`
	Port           string `json:"port" metadata:"port" description:"Database port"`
	Database       string `json:"database" metadata:"database" description:"Default database, or the dataset for BigQuery"`
	Schema         string `json:"schema" metadata:"schema" description:"Default schema"`
}
