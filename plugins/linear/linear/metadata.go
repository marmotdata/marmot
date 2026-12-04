package linear

// TeamFields represents Linear team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID        string `json:"team_id" metadata:"team_id" description:"Linear team ID"`
	Key           string `json:"key" metadata:"key" description:"Team key, the prefix of its issue identifiers"`
	CyclesEnabled bool   `json:"cycles_enabled" metadata:"cycles_enabled" description:"Whether the team works in cycles"`
	URL           string `json:"url" metadata:"url" description:"Team URL in Linear"`
	CreatedAt     string `json:"created_at" metadata:"created_at" description:"When the team was created"`
}

// ProjectFields represents Linear project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectID  string   `json:"project_id" metadata:"project_id" description:"Linear project ID"`
	Teams      []string `json:"teams" metadata:"teams" description:"Keys of the catalogued teams the project belongs to"`
	URL        string   `json:"url" metadata:"url" description:"Project URL in Linear"`
	Status     string   `json:"status" metadata:"status" description:"Project status"`
	StatusType string   `json:"status_type" metadata:"status_type" description:"Kind of status: backlog, planned, started, paused, completed or canceled"`
	Progress   float64  `json:"progress" metadata:"progress" description:"Share of the project's work done, from 0 to 1"`
	StartDate  string   `json:"start_date" metadata:"start_date" description:"Planned start date"`
	TargetDate string   `json:"target_date" metadata:"target_date" description:"Target date"`
	Lead       string   `json:"lead" metadata:"lead" description:"Project lead"`
	Owner      string   `json:"owner" metadata:"owner" description:"Owner: the project lead"`
	Owners     []string `json:"owners" metadata:"owners" description:"Owners: the project lead"`
	CreatedAt  string   `json:"created_at" metadata:"created_at" description:"When the project was created"`
	UpdatedAt  string   `json:"updated_at" metadata:"updated_at" description:"When the project was last updated"`
}

// IssueFields represents Linear issue metadata fields
// +marmot:metadata
type IssueFields struct {
	Identifier string   `json:"identifier" metadata:"identifier" description:"Issue identifier, such as ENG-123"`
	Team       string   `json:"team" metadata:"team" description:"Key of the issue's team"`
	Title      string   `json:"title" metadata:"title" description:"Title"`
	URL        string   `json:"url" metadata:"url" description:"Issue URL in Linear"`
	State      string   `json:"state" metadata:"state" description:"Workflow state"`
	StateType  string   `json:"state_type" metadata:"state_type" description:"Kind of state: triage, backlog, unstarted, started, completed or canceled"`
	Priority   string   `json:"priority" metadata:"priority" description:"Priority"`
	Estimate   float64  `json:"estimate" metadata:"estimate" description:"Estimate"`
	DueDate    string   `json:"due_date" metadata:"due_date" description:"Due date"`
	Assignee   string   `json:"assignee" metadata:"assignee" description:"Assignee"`
	Creator    string   `json:"creator" metadata:"creator" description:"Who created the issue"`
	Owner      string   `json:"owner" metadata:"owner" description:"Owner: the assignee"`
	Owners     []string `json:"owners" metadata:"owners" description:"Owners: the assignee"`
	Project    string   `json:"project" metadata:"project" description:"Project the issue belongs to"`
	Cycle      float64  `json:"cycle" metadata:"cycle" description:"Number of the cycle the issue is in"`
	Labels     []string `json:"labels" metadata:"labels" description:"Labels"`
	CreatedAt  string   `json:"created_at" metadata:"created_at" description:"When the issue was created"`
	UpdatedAt  string   `json:"updated_at" metadata:"updated_at" description:"When the issue was last updated"`
}

// CycleFields represents Linear cycle metadata fields
// +marmot:metadata
type CycleFields struct {
	Team     string  `json:"team" metadata:"team" description:"Key of the cycle's team"`
	Number   float64 `json:"number" metadata:"number" description:"Cycle number"`
	Name     string  `json:"name" metadata:"name" description:"Cycle name, when it has one"`
	StartsAt string  `json:"starts_at" metadata:"starts_at" description:"When the cycle starts"`
	EndsAt   string  `json:"ends_at" metadata:"ends_at" description:"When the cycle ends"`
	Active   bool    `json:"active" metadata:"active" description:"Whether the cycle is the current one"`
	Progress float64 `json:"progress" metadata:"progress" description:"Share of the cycle's work done, from 0 to 1"`
	URL      string  `json:"url" metadata:"url" description:"Cycle URL in Linear"`
}
