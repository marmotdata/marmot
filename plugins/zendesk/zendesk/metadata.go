package zendesk

// BrandFields represents Zendesk brand metadata fields
// +marmot:metadata
type BrandFields struct {
	BrandID         string `json:"brand_id" metadata:"brand_id" description:"ID of the brand"`
	Subdomain       string `json:"subdomain" metadata:"subdomain" description:"Zendesk subdomain of the brand"`
	URL             string `json:"url" metadata:"url" description:"Address of the brand in Zendesk"`
	HostMapping     string `json:"host_mapping" metadata:"host_mapping" description:"Custom domain the brand's help center is served on"`
	Default         bool   `json:"default" metadata:"default" description:"Whether this is the account's default brand"`
	Active          bool   `json:"active" metadata:"active" description:"Whether the brand is active"`
	HelpCenterState string `json:"help_center_state" metadata:"help_center_state" description:"State of the brand's help center: enabled, restricted or disabled"`
}

// HelpCenterFields represents Zendesk help center metadata fields
// +marmot:metadata
type HelpCenterFields struct {
	BrandID string `json:"brand_id" metadata:"brand_id" description:"ID of the brand the help center belongs to"`
	Brand   string `json:"brand" metadata:"brand" description:"Name of the brand"`
	State   string `json:"state" metadata:"state" description:"Help center state: enabled, or restricted to signed-in users"`
	URL     string `json:"url" metadata:"url" description:"Address of the help center"`
}

// CategoryFields represents Zendesk help center category metadata fields
// +marmot:metadata
type CategoryFields struct {
	CategoryID   string `json:"category_id" metadata:"category_id" description:"ID of the category"`
	Brand        string `json:"brand" metadata:"brand" description:"Brand whose help center holds the category"`
	Locale       string `json:"locale" metadata:"locale" description:"Locale the category is shown in"`
	SourceLocale string `json:"source_locale" metadata:"source_locale" description:"Locale the category was written in"`
	URL          string `json:"url" metadata:"url" description:"The category in the help center"`
}

// SectionFields represents Zendesk help center section metadata fields
// +marmot:metadata
type SectionFields struct {
	SectionID       string `json:"section_id" metadata:"section_id" description:"ID of the section"`
	CategoryID      string `json:"category_id" metadata:"category_id" description:"ID of the category the section is in"`
	ParentSectionID string `json:"parent_section_id" metadata:"parent_section_id" description:"ID of the section this one is nested in"`
	Brand           string `json:"brand" metadata:"brand" description:"Brand whose help center holds the section"`
	Locale          string `json:"locale" metadata:"locale" description:"Locale the section is shown in"`
	SourceLocale    string `json:"source_locale" metadata:"source_locale" description:"Locale the section was written in"`
	URL             string `json:"url" metadata:"url" description:"The section in the help center"`
}

// ArticleFields represents Zendesk help center article metadata fields
// +marmot:metadata
type ArticleFields struct {
	ArticleID    string   `json:"article_id" metadata:"article_id" description:"ID of the article"`
	SectionID    string   `json:"section_id" metadata:"section_id" description:"ID of the section the article is in"`
	Section      string   `json:"section" metadata:"section" description:"Name of the section the article is in"`
	Category     string   `json:"category" metadata:"category" description:"Name of the category the article is in"`
	Brand        string   `json:"brand" metadata:"brand" description:"Brand whose help center holds the article"`
	Locale       string   `json:"locale" metadata:"locale" description:"Locale the article is shown in"`
	SourceLocale string   `json:"source_locale" metadata:"source_locale" description:"Locale the article was written in"`
	Labels       []string `json:"labels" metadata:"labels" description:"The article's labels, also sent as tags"`
	Promoted     bool     `json:"promoted" metadata:"promoted" description:"Whether the article is promoted in its section"`
	Visibility   string   `json:"visibility" metadata:"visibility" description:"Who can read the article. Always everyone, as articles limited to a user segment are left out"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When the article was created"`
	EditedAt     string   `json:"edited_at" metadata:"edited_at" description:"When the article's text was last edited"`
	URL          string   `json:"url" metadata:"url" description:"The article in the help center"`
	Owner        string   `json:"owner" metadata:"owner" description:"Display name of the article's author"`
	Owners       []string `json:"owners" metadata:"owners" description:"Display name of the article's author"`
}

// TeamFields represents Zendesk group metadata fields
// +marmot:metadata
type TeamFields struct {
	GroupID string `json:"group_id" metadata:"group_id" description:"ID of the group"`
	Default bool   `json:"default" metadata:"default" description:"Whether new agents join this group by default"`
	Public  bool   `json:"public" metadata:"public" description:"Whether the group can be seen by everyone who can see tickets"`
}

// TicketSchemaFields represents the metadata of the ticket schema asset
// +marmot:metadata
type TicketSchemaFields struct {
	Account string `json:"account" metadata:"account" description:"Zendesk subdomain of the account"`
}

// TicketFormFields represents Zendesk ticket form metadata fields
// +marmot:metadata
type TicketFormFields struct {
	FormID         string `json:"form_id" metadata:"form_id" description:"ID of the ticket form"`
	DisplayName    string `json:"display_name" metadata:"display_name" description:"Name end users see"`
	Default        bool   `json:"default" metadata:"default" description:"Whether this is the account's default form"`
	Active         bool   `json:"active" metadata:"active" description:"Whether the form is active"`
	EndUserVisible bool   `json:"end_user_visible" metadata:"end_user_visible" description:"Whether end users can choose the form"`
	InAllBrands    bool   `json:"in_all_brands" metadata:"in_all_brands" description:"Whether every brand offers the form"`
}

// RuleFields represents the metadata of a Zendesk macro, trigger, automation or view. Their conditions and actions are never read into the catalog, since actions can hold the text of replies sent to customers.
// +marmot:metadata
type RuleFields struct {
	RuleID     string   `json:"rule_id" metadata:"rule_id" description:"ID of the macro, trigger, automation or view"`
	Active     bool     `json:"active" metadata:"active" description:"Whether it is active"`
	CategoryID string   `json:"category_id" metadata:"category_id" description:"ID of the trigger category, for a trigger"`
	Owner      string   `json:"owner" metadata:"owner" description:"Group it is restricted to"`
	Owners     []string `json:"owners" metadata:"owners" description:"Groups it is restricted to"`
}

// SLAPolicyFields represents Zendesk SLA policy metadata fields
// +marmot:metadata
type SLAPolicyFields struct {
	PolicyID string   `json:"policy_id" metadata:"policy_id" description:"ID of the SLA policy"`
	Targets  []string `json:"targets" metadata:"targets" description:"Each target as priority, metric and minutes, such as urgent first_reply_time 10 min (business hours)"`
}
