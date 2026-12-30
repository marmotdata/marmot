package intercom

// HelpCenterFields represents Intercom help center metadata fields
// +marmot:metadata
type HelpCenterFields struct {
	HelpCenterID    string `json:"help_center_id" metadata:"help_center_id" description:"ID of the help center"`
	Identifier      string `json:"identifier" metadata:"identifier" description:"Short name of the help center, used in its address"`
	URL             string `json:"url" metadata:"url" description:"Address of the help center"`
	CustomDomain    string `json:"custom_domain" metadata:"custom_domain" description:"Custom domain the help center is served on, when it has one"`
	WebsiteTurnedOn bool   `json:"website_turned_on" metadata:"website_turned_on" description:"Whether the help center is published as a website"`
}

// CollectionFields represents Intercom help center collection metadata fields
// +marmot:metadata
type CollectionFields struct {
	CollectionID  string `json:"collection_id" metadata:"collection_id" description:"ID of the collection"`
	HelpCenterID  string `json:"help_center_id" metadata:"help_center_id" description:"ID of the help center the collection is in"`
	HelpCenter    string `json:"help_center" metadata:"help_center" description:"Name of the help center the collection is in"`
	DefaultLocale string `json:"default_locale" metadata:"default_locale" description:"Locale the collection was written in"`
	URL           string `json:"url" metadata:"url" description:"The collection in the help center"`
}

// SectionFields represents the metadata of an Intercom collection nested in another, shown as a section
// +marmot:metadata
type SectionFields struct {
	SectionID          string `json:"section_id" metadata:"section_id" description:"ID of the section, which Intercom calls a nested collection"`
	ParentCollectionID string `json:"parent_collection_id" metadata:"parent_collection_id" description:"ID of the collection or section this section is nested in"`
	ParentCollection   string `json:"parent_collection" metadata:"parent_collection" description:"Name of the collection or section this section is nested in"`
	HelpCenterID       string `json:"help_center_id" metadata:"help_center_id" description:"ID of the help center the section is in"`
	HelpCenter         string `json:"help_center" metadata:"help_center" description:"Name of the help center the section is in"`
	DefaultLocale      string `json:"default_locale" metadata:"default_locale" description:"Locale the section was written in"`
	URL                string `json:"url" metadata:"url" description:"The section in the help center"`
}

// ArticleFields represents Intercom help center article metadata fields
// +marmot:metadata
type ArticleFields struct {
	ArticleID        string   `json:"article_id" metadata:"article_id" description:"ID of the article"`
	State            string   `json:"state" metadata:"state" description:"Whether the article is published or a draft"`
	CollectionID     string   `json:"collection_id" metadata:"collection_id" description:"ID of the collection or section the article is in"`
	Collection       string   `json:"collection" metadata:"collection" description:"Name of the collection or section the article is in"`
	HelpCenterID     string   `json:"help_center_id" metadata:"help_center_id" description:"ID of the help center the article is in"`
	HelpCenter       string   `json:"help_center" metadata:"help_center" description:"Name of the help center the article is in"`
	DefaultLocale    string   `json:"default_locale" metadata:"default_locale" description:"Locale the article was written in"`
	Labels           []string `json:"labels" metadata:"labels" description:"The article's Intercom tags, also sent as tags"`
	CreatedAt        string   `json:"created_at" metadata:"created_at" description:"When the article was created"`
	UpdatedAt        string   `json:"updated_at" metadata:"updated_at" description:"When the article was last changed"`
	URL              string   `json:"url" metadata:"url" description:"The article in the help center"`
	Owner            string   `json:"owner" metadata:"owner" description:"Display name of the teammate who wrote the article"`
	Owners           []string `json:"owners" metadata:"owners" description:"Display name of the teammate who wrote the article"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the article, and what opens it"`
}

// TeamFields represents Intercom team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID             string   `json:"team_id" metadata:"team_id" description:"ID of the team"`
	Members            []string `json:"members" metadata:"members" description:"Display names of the teammates in the team"`
	DistributionMethod string   `json:"distribution_method" metadata:"distribution_method" description:"How the team's conversations are handed out to its teammates, such as round_robin or balanced"`
	AssignmentLimit    int      `json:"assignment_limit" metadata:"assignment_limit" description:"Most open conversations a teammate in the team is given at once, when set"`
}

// TagFields represents Intercom tag metadata fields
// +marmot:metadata
type TagFields struct {
	TagID string `json:"tag_id" metadata:"tag_id" description:"ID of the tag, which people put on conversations, contacts and companies"`
}

// ConversationSchemaFields represents the metadata of the conversation schema asset
// +marmot:metadata
type ConversationSchemaFields struct {
	WorkspaceID string `json:"workspace_id" metadata:"workspace_id" description:"ID of the Intercom workspace whose conversation data attributes are the columns"`
}

// TicketTypeFields represents Intercom ticket type metadata fields
// +marmot:metadata
type TicketTypeFields struct {
	TicketTypeID string `json:"ticket_type_id" metadata:"ticket_type_id" description:"ID of the ticket type"`
	Category     string `json:"category" metadata:"category" description:"Category of the ticket type: Customer, Back-office or Tracker"`
	Archived     bool   `json:"archived" metadata:"archived" description:"Whether the ticket type is archived"`
}
