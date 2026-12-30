package atlassian

// ProjectFields represents Jira project metadata fields
// +marmot:metadata
type ProjectFields struct {
	Site        string   `json:"site" metadata:"site" description:"Atlassian site the project is on"`
	ProjectID   string   `json:"project_id" metadata:"project_id" description:"Jira project ID"`
	Key         string   `json:"key" metadata:"key" description:"Project key, the prefix of its issue keys"`
	ProjectType string   `json:"project_type" metadata:"project_type" description:"Project type, such as software or business"`
	Style       string   `json:"style" metadata:"style" description:"classic for company-managed, next-gen for team-managed"`
	Private     bool     `json:"private" metadata:"private" description:"Whether the project is private"`
	Category    string   `json:"category" metadata:"category" description:"Project category"`
	Lead        string   `json:"lead" metadata:"lead" description:"Project lead"`
	Owner       string   `json:"owner" metadata:"owner" description:"Owner: the project lead"`
	Owners      []string `json:"owners" metadata:"owners" description:"Owners: the project lead"`
	URL         string   `json:"url" metadata:"url" description:"Project URL in Jira"`
}

// IssueFields represents Jira issue metadata fields
// +marmot:metadata
type IssueFields struct {
	Site           string   `json:"site" metadata:"site" description:"Atlassian site the issue is on"`
	Key            string   `json:"key" metadata:"key" description:"Issue key, such as ENG-123"`
	Project        string   `json:"project" metadata:"project" description:"Key of the issue's project"`
	Summary        string   `json:"summary" metadata:"summary" description:"Summary"`
	Status         string   `json:"status" metadata:"status" description:"Status"`
	StatusCategory string   `json:"status_category" metadata:"status_category" description:"Status category: new, indeterminate or done"`
	IssueType      string   `json:"issue_type" metadata:"issue_type" description:"Issue type, such as Bug or Story"`
	Priority       string   `json:"priority" metadata:"priority" description:"Priority"`
	Assignee       string   `json:"assignee" metadata:"assignee" description:"Assignee"`
	Reporter       string   `json:"reporter" metadata:"reporter" description:"Reporter"`
	Owner          string   `json:"owner" metadata:"owner" description:"Owner: the assignee"`
	Owners         []string `json:"owners" metadata:"owners" description:"Owners: the assignee"`
	Parent         string   `json:"parent" metadata:"parent" description:"Key of the parent issue, such as an epic"`
	Labels         []string `json:"labels" metadata:"labels" description:"Labels"`
	URL            string   `json:"url" metadata:"url" description:"Issue URL in Jira"`
	CreatedAt      string   `json:"created_at" metadata:"created_at" description:"When the issue was created"`
	UpdatedAt      string   `json:"updated_at" metadata:"updated_at" description:"When the issue was last updated"`
	TextClosed     string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and models don't read the issue's text, when they don't"`
}

// SpaceFields represents Confluence space metadata fields
// +marmot:metadata
type SpaceFields struct {
	Site      string   `json:"site" metadata:"site" description:"Atlassian site the space is on"`
	SpaceID   string   `json:"space_id" metadata:"space_id" description:"Confluence space ID"`
	Key       string   `json:"key" metadata:"key" description:"Space key"`
	SpaceType string   `json:"space_type" metadata:"space_type" description:"Space type, such as global or personal"`
	Owner     string   `json:"owner" metadata:"owner" description:"Owner: the space owner, or its creator"`
	Owners    []string `json:"owners" metadata:"owners" description:"Owners: the space owner, or its creator"`
	URL       string   `json:"url" metadata:"url" description:"Space URL in Confluence"`
	CreatedAt string   `json:"created_at" metadata:"created_at" description:"When the space was created"`
}

// PageFields represents Confluence page metadata fields
// +marmot:metadata
type PageFields struct {
	Site       string   `json:"site" metadata:"site" description:"Atlassian site the page is on"`
	PageID     string   `json:"page_id" metadata:"page_id" description:"Confluence page ID"`
	Space      string   `json:"space" metadata:"space" description:"Key of the page's space"`
	ParentID   string   `json:"parent_id" metadata:"parent_id" description:"ID of what the page sits under"`
	ParentType string   `json:"parent_type" metadata:"parent_type" description:"What the page sits under: page, folder or whiteboard"`
	Homepage   bool     `json:"homepage" metadata:"homepage" description:"Whether the page is its space's homepage"`
	Version    int      `json:"version" metadata:"version" description:"Version number"`
	Owner      string   `json:"owner" metadata:"owner" description:"Owner: the page owner, or its author"`
	Owners     []string `json:"owners" metadata:"owners" description:"Owners: the page owner, or its author"`
	URL        string   `json:"url" metadata:"url" description:"Page URL in Confluence"`
	CreatedAt  string   `json:"created_at" metadata:"created_at" description:"When the page was created"`
	UpdatedAt  string   `json:"updated_at" metadata:"updated_at" description:"When the page was last edited"`
	TextClosed string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and models don't read the page's text, when they don't"`
}
