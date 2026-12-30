package gitbook

// OrganizationFields represents GitBook organization metadata fields
// +marmot:metadata
type OrganizationFields struct {
	OrganizationID string   `json:"organization_id" metadata:"organization_id" description:"GitBook organization ID"`
	Type           string   `json:"type" metadata:"type" description:"Kind of organization: business or community"`
	CreatedAt      string   `json:"created_at" metadata:"created_at" description:"When the organization was created"`
	URL            string   `json:"url" metadata:"url" description:"Organization URL in GitBook"`
	Members        []string `json:"members" metadata:"members" description:"Display names of the organization's members, when member names are included; service accounts are left out"`
}

// CollectionFields represents GitBook collection metadata fields
// +marmot:metadata
type CollectionFields struct {
	CollectionID     string `json:"collection_id" metadata:"collection_id" description:"GitBook collection ID"`
	OrganizationID   string `json:"organization_id" metadata:"organization_id" description:"ID of the organization owning the collection"`
	ParentCollection string `json:"parent_collection_id" metadata:"parent_collection_id" description:"ID of the collection this one is nested in, if any"`
	URL              string `json:"url" metadata:"url" description:"Collection URL in GitBook"`
}

// SpaceFields represents GitBook space metadata fields
// +marmot:metadata
type SpaceFields struct {
	SpaceID        string `json:"space_id" metadata:"space_id" description:"GitBook space ID"`
	OrganizationID string `json:"organization_id" metadata:"organization_id" description:"ID of the organization owning the space"`
	CollectionID   string `json:"collection_id" metadata:"collection_id" description:"ID of the collection holding the space, if any"`
	Visibility     string `json:"visibility" metadata:"visibility" description:"Who can read the space: public, unlisted, share-link, visitor-auth, in-collection or private"`
	Language       string `json:"language" metadata:"language" description:"Default language of the space's content"`
	CreatedAt      string `json:"created_at" metadata:"created_at" description:"When the space was created"`
	URL            string `json:"url" metadata:"url" description:"Space URL in GitBook"`
	PublishedURL   string `json:"published_url" metadata:"published_url" description:"Where the space is published, for a public or unlisted space"`
	GitProvider    string `json:"git_provider" metadata:"git_provider" description:"Git Sync provider: github or gitlab"`
	GitRepository  string `json:"git_repository" metadata:"git_repository" description:"Repository the space syncs with through Git Sync"`
	GitBranch      string `json:"git_branch" metadata:"git_branch" description:"Branch the space syncs with, as the repository URL GitBook reports names it"`
	GitURL         string `json:"git_url" metadata:"git_url" description:"URL of the synced folder in the repository"`
}

// PageFields represents GitBook page metadata fields
// +marmot:metadata
type PageFields struct {
	PageID           string `json:"page_id" metadata:"page_id" description:"GitBook page ID, unique within its space"`
	SpaceID          string `json:"space_id" metadata:"space_id" description:"ID of the space holding the page"`
	Space            string `json:"space" metadata:"space" description:"Title of the space holding the page"`
	Path             string `json:"path" metadata:"path" description:"Path of the page in its space"`
	PageKind         string `json:"page_type" metadata:"page_type" description:"Kind of page: document, group (a heading that only holds pages) or computed (generated from a source)"`
	ParentID         string `json:"parent_page_id" metadata:"parent_page_id" description:"ID of the page this one is nested under, if any"`
	Hidden           bool   `json:"hidden" metadata:"hidden" description:"Whether the page is left out of the space's navigation"`
	CreatedAt        string `json:"created_at" metadata:"created_at" description:"When the page was first edited"`
	UpdatedAt        string `json:"updated_at" metadata:"updated_at" description:"When the page was last edited"`
	URL              string `json:"url" metadata:"url" description:"Page URL in GitBook"`
	TextClosedReason string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the page, and what opens it"`
}

// SiteFields represents GitBook site metadata fields
// +marmot:metadata
type SiteFields struct {
	SiteID         string `json:"site_id" metadata:"site_id" description:"GitBook site ID"`
	OrganizationID string `json:"organization_id" metadata:"organization_id" description:"ID of the organization owning the site"`
	Type           string `json:"type" metadata:"type" description:"Site plan type, such as basic, premium or ultimate"`
	Visibility     string `json:"visibility" metadata:"visibility" description:"Who can read the site: public, unlisted, share-link or visitor-auth"`
	Published      bool   `json:"published" metadata:"published" description:"Whether the site is live"`
	CreatedAt      string `json:"created_at" metadata:"created_at" description:"When the site was created"`
	URL            string `json:"url" metadata:"url" description:"Site URL in GitBook"`
	PublishedURL   string `json:"published_url" metadata:"published_url" description:"Where the site is published, for a live public or unlisted site"`
}
