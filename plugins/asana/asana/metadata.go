package asana

// WorkspaceFields represents Asana workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	WorkspaceID    string `json:"workspace_id" metadata:"workspace_id" description:"Asana workspace ID"`
	IsOrganization bool   `json:"is_organization" metadata:"is_organization" description:"Whether the workspace is an organization, which has teams"`
}

// TeamFields represents Asana team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID    string `json:"team_id" metadata:"team_id" description:"Asana team ID"`
	Workspace string `json:"workspace" metadata:"workspace" description:"Workspace the team belongs to"`
	URL       string `json:"url" metadata:"url" description:"Team URL in Asana"`
}

// PortfolioFields represents Asana portfolio metadata fields
// +marmot:metadata
type PortfolioFields struct {
	PortfolioID  string   `json:"portfolio_id" metadata:"portfolio_id" description:"Asana portfolio ID"`
	Workspace    string   `json:"workspace" metadata:"workspace" description:"Workspace the portfolio belongs to"`
	URL          string   `json:"url" metadata:"url" description:"Portfolio URL in Asana"`
	StatusUpdate string   `json:"status_update" metadata:"status_update" description:"Title of the latest status update"`
	Owner        string   `json:"owner" metadata:"owner" description:"Display name of the portfolio owner"`
	Owners       []string `json:"owners" metadata:"owners" description:"Owners: the portfolio owner"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When the portfolio was created"`
}

// ProjectFields represents Asana project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectID    string   `json:"project_id" metadata:"project_id" description:"Asana project ID"`
	Workspace    string   `json:"workspace" metadata:"workspace" description:"Workspace the project belongs to"`
	Team         string   `json:"team" metadata:"team" description:"Team the project belongs to"`
	URL          string   `json:"url" metadata:"url" description:"Project URL in Asana"`
	StatusUpdate string   `json:"status_update" metadata:"status_update" description:"Title of the latest status update"`
	FromTemplate bool     `json:"from_template" metadata:"from_template" description:"Whether the project was created from a project template"`
	Template     string   `json:"template" metadata:"template" description:"Name of the template the project was created from"`
	Archived     bool     `json:"archived" metadata:"archived" description:"Whether the project is archived"`
	StartOn      string   `json:"start_on" metadata:"start_on" description:"Planned start date"`
	DueOn        string   `json:"due_on" metadata:"due_on" description:"Due date"`
	Owner        string   `json:"owner" metadata:"owner" description:"Display name of the project owner"`
	Owners       []string `json:"owners" metadata:"owners" description:"Owners: the project owner"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When the project was created"`
}

// SectionFields represents Asana section metadata fields
// +marmot:metadata
type SectionFields struct {
	SectionID string `json:"section_id" metadata:"section_id" description:"Asana section ID"`
	Project   string `json:"project" metadata:"project" description:"Project the section belongs to"`
	ProjectID string `json:"project_id" metadata:"project_id" description:"ID of the project the section belongs to"`
	CreatedAt string `json:"created_at" metadata:"created_at" description:"When the section was created"`
}

// GoalFields represents Asana goal metadata fields
// +marmot:metadata
type GoalFields struct {
	GoalID           string   `json:"goal_id" metadata:"goal_id" description:"Asana goal ID"`
	Workspace        string   `json:"workspace" metadata:"workspace" description:"Workspace the goal belongs to"`
	Team             string   `json:"team" metadata:"team" description:"Team the goal belongs to"`
	IsWorkspaceLevel bool     `json:"is_workspace_level" metadata:"is_workspace_level" description:"Whether the goal belongs to the whole workspace rather than a team"`
	TimePeriod       string   `json:"time_period" metadata:"time_period" description:"Time period the goal is set for, such as Q1 FY27"`
	StartOn          string   `json:"start_on" metadata:"start_on" description:"Start date"`
	DueOn            string   `json:"due_on" metadata:"due_on" description:"Due date"`
	ParentGoals      []string `json:"parent_goals" metadata:"parent_goals" description:"Catalogued goals this goal is a sub-goal of"`
	Owner            string   `json:"owner" metadata:"owner" description:"Display name of the goal owner"`
	Owners           []string `json:"owners" metadata:"owners" description:"Owners: the goal owner"`
}

// CustomFieldFields represents Asana custom field metadata fields
// +marmot:metadata
type CustomFieldFields struct {
	CustomFieldID string   `json:"custom_field_id" metadata:"custom_field_id" description:"Asana custom field ID"`
	Workspace     string   `json:"workspace" metadata:"workspace" description:"Workspace the custom field belongs to"`
	FieldType     string   `json:"field_type" metadata:"field_type" description:"Kind of field: text, number, enum, multi_enum, date or people"`
	Options       []string `json:"options" metadata:"options" description:"Enabled options of an enum or multi-enum field"`
	Formula       bool     `json:"formula" metadata:"formula" description:"Whether the field is computed by a formula"`
	Global        bool     `json:"global" metadata:"global" description:"Whether the field is available to every project in the workspace"`
}

// TaskFields represents Asana task metadata fields
// +marmot:metadata
type TaskFields struct {
	TaskID     string   `json:"task_id" metadata:"task_id" description:"Asana task ID"`
	Project    string   `json:"project" metadata:"project" description:"Project the task is catalogued under"`
	Section    string   `json:"section" metadata:"section" description:"Section of that project the task is in"`
	URL        string   `json:"url" metadata:"url" description:"Task URL in Asana"`
	Completed  bool     `json:"completed" metadata:"completed" description:"Whether the task is completed"`
	Subtype    string   `json:"subtype" metadata:"subtype" description:"Kind of task: default_task, milestone or approval"`
	DueOn      string   `json:"due_on" metadata:"due_on" description:"Due date"`
	Assignee   string   `json:"assignee" metadata:"assignee" description:"Display name of the assignee"`
	Owner      string   `json:"owner" metadata:"owner" description:"Owner: the assignee"`
	Owners     []string `json:"owners" metadata:"owners" description:"Owners: the assignee"`
	Tags       []string `json:"tags" metadata:"tags" description:"Tags"`
	CreatedAt  string   `json:"created_at" metadata:"created_at" description:"When the task was created"`
	ModifiedAt string   `json:"modified_at" metadata:"modified_at" description:"When the task was last changed"`
}
