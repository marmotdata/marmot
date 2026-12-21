package freshdesk

// CategoryFields represents Freshdesk solution category metadata fields
// +marmot:metadata
type CategoryFields struct {
	CategoryID string `json:"category_id" metadata:"category_id" description:"ID of the solution category"`
	URL        string `json:"url" metadata:"url" description:"The category in the support portal"`
}

// FolderFields represents Freshdesk solution folder metadata fields
// +marmot:metadata
type FolderFields struct {
	FolderID       string `json:"folder_id" metadata:"folder_id" description:"ID of the solution folder"`
	CategoryID     string `json:"category_id" metadata:"category_id" description:"ID of the category the folder is in"`
	Category       string `json:"category" metadata:"category" description:"Name of the category the folder is in"`
	ParentFolderID string `json:"parent_folder_id" metadata:"parent_folder_id" description:"ID of the folder this one is nested in"`
	Visibility     string `json:"visibility" metadata:"visibility" description:"Who can read the folder's articles: all_users, logged_in_users, agents, selected_companies, bots, selected_contact_segments or selected_company_segments"`
	URL            string `json:"url" metadata:"url" description:"The folder in the support portal"`
}

// ArticleFields represents Freshdesk solution article metadata fields
// +marmot:metadata
type ArticleFields struct {
	ArticleID   string   `json:"article_id" metadata:"article_id" description:"ID of the solution article"`
	FolderID    string   `json:"folder_id" metadata:"folder_id" description:"ID of the folder the article is in"`
	Folder      string   `json:"folder" metadata:"folder" description:"Name of the folder the article is in"`
	CategoryID  string   `json:"category_id" metadata:"category_id" description:"ID of the category the article is in"`
	Category    string   `json:"category" metadata:"category" description:"Name of the category the article is in"`
	Status      string   `json:"status" metadata:"status" description:"Whether the article is published or a draft"`
	ArticleKind string   `json:"article_type" metadata:"article_type" description:"Freshdesk's article type: permanent, or a workaround"`
	Visibility  string   `json:"visibility" metadata:"visibility" description:"Who can read the article, from its folder: all_users, logged_in_users, agents and so on"`
	Tags        []string `json:"tags" metadata:"tags" description:"The article's tags, also sent as asset tags"`
	CreatedAt   string   `json:"created_at" metadata:"created_at" description:"When the article was created"`
	UpdatedAt   string   `json:"updated_at" metadata:"updated_at" description:"When the article was last changed"`
	URL         string   `json:"url" metadata:"url" description:"The article in the support portal"`
	Owner       string   `json:"owner" metadata:"owner" description:"Display name of the agent who wrote the article"`
	Owners      []string `json:"owners" metadata:"owners" description:"Display name of the agent who wrote the article"`
}

// TeamFields represents Freshdesk group metadata fields
// +marmot:metadata
type TeamFields struct {
	GroupID         string   `json:"group_id" metadata:"group_id" description:"ID of the group"`
	EscalateAfter   string   `json:"escalate_after" metadata:"escalate_after" description:"How long a ticket may stay unassigned before Freshdesk sends an escalation email, such as 30m"`
	EscalateTo      string   `json:"escalate_to" metadata:"escalate_to" description:"Display name of the agent the escalation email goes to, when agent names are turned on"`
	Assignment      string   `json:"assignment" metadata:"assignment" description:"Automatic ticket assignment: disabled, round_robin, skill_based_round_robin, load_based_round_robin or omniroute"`
	Agents          []string `json:"agents" metadata:"agents" description:"Display names of the group's agents, when agent names are turned on, up to 50"`
	AgentsTruncated bool     `json:"agents_truncated" metadata:"agents_truncated" description:"Whether the group has more agents than were kept"`
}

// TicketSchemaFields represents the metadata of the ticket schema asset
// +marmot:metadata
type TicketSchemaFields struct {
	Domain string `json:"domain" metadata:"domain" description:"Freshdesk domain of the account"`
}

// ProductFields represents Freshdesk product metadata fields
// +marmot:metadata
type ProductFields struct {
	ProductID string `json:"product_id" metadata:"product_id" description:"ID of the product"`
}

// SLAPolicyFields represents Freshdesk SLA policy metadata fields. The companies a policy applies to and the agents it escalates to are never read.
// +marmot:metadata
type SLAPolicyFields struct {
	PolicyID string   `json:"policy_id" metadata:"policy_id" description:"ID of the SLA policy"`
	Active   bool     `json:"active" metadata:"active" description:"Whether the policy is active"`
	Default  bool     `json:"default" metadata:"default" description:"Whether this is the account's default policy"`
	Targets  []string `json:"targets" metadata:"targets" description:"Each target as priority, respond and resolve times, such as urgent respond 15 min resolve 60 min (business hours)"`
}

// AutomationFields represents the metadata of a Freshdesk automation rule. Its conditions and actions are never read into the catalog, since they can hold email text, customer addresses and webhook credentials.
// +marmot:metadata
type AutomationFields struct {
	RuleID string   `json:"rule_id" metadata:"rule_id" description:"ID of the automation rule"`
	Kind   string   `json:"kind" metadata:"kind" description:"When the rule runs: ticket_creation, ticket_updates or hourly_triggers"`
	Active bool     `json:"active" metadata:"active" description:"Whether the rule is active"`
	Events []string `json:"events" metadata:"events" description:"Ticket properties whose change starts a ticket update rule, without the values"`
}
