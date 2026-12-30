package sharepoint

// Asset types.
const (
	siteType    = "Site"
	libraryType = "Library"
	folderType  = "Folder"
	fileType    = "File"
	listType    = "List"
	pageType    = "Page"
	teamType    = "Team"
	channelType = "Channel"
)

// SiteFields represents SharePoint site metadata fields
// +marmot:metadata
type SiteFields struct {
	SiteID   string   `json:"site_id" metadata:"site_id" description:"Site ID: host name, site collection ID and web ID"`
	Hostname string   `json:"hostname" metadata:"hostname" description:"SharePoint host name"`
	Name     string   `json:"name" metadata:"name" description:"Site name in its URL"`
	GroupID  string   `json:"group_id" metadata:"group_id" description:"ID of the Microsoft 365 group the site belongs to, for a group site"`
	Owners   []string `json:"owners" metadata:"owners" description:"Owners of the site's Microsoft 365 group"`
	URL      string   `json:"url" metadata:"url" description:"Site web URL"`
}

// LibraryFields represents SharePoint document library or OneDrive metadata fields
// +marmot:metadata
type LibraryFields struct {
	DriveID   string   `json:"drive_id" metadata:"drive_id" description:"Drive ID"`
	DriveType string   `json:"drive_type" metadata:"drive_type" description:"documentLibrary for a SharePoint library, business or personal for a OneDrive"`
	SiteID    string   `json:"site_id" metadata:"site_id" description:"ID of the site holding the library"`
	Site      string   `json:"site" metadata:"site" description:"Name of the site holding the library"`
	CreatedBy string   `json:"created_by" metadata:"created_by" description:"Who created the library"`
	Owners    []string `json:"owners" metadata:"owners" description:"The site's owners, or the OneDrive's owner"`
	URL       string   `json:"url" metadata:"url" description:"Library web URL"`
}

// FolderFields represents SharePoint folder metadata fields
// +marmot:metadata
type FolderFields struct {
	DriveID   string `json:"drive_id" metadata:"drive_id" description:"ID of the drive holding the folder"`
	ItemID    string `json:"item_id" metadata:"item_id" description:"Drive item ID"`
	Path      string `json:"path" metadata:"path" description:"Path from the top of the library"`
	CreatedBy string `json:"created_by" metadata:"created_by" description:"Who created the folder"`
	URL       string `json:"url" metadata:"url" description:"Folder web URL"`
}

// FileFields represents SharePoint file metadata fields
// +marmot:metadata
type FileFields struct {
	DriveID    string   `json:"drive_id" metadata:"drive_id" description:"ID of the drive holding the file"`
	ItemID     string   `json:"item_id" metadata:"item_id" description:"Drive item ID"`
	Path       string   `json:"path" metadata:"path" description:"Path from the top of the library"`
	MimeType   string   `json:"mime_type" metadata:"mime_type" description:"MIME type"`
	FileType   string   `json:"file_type" metadata:"file_type" description:"Broad kind of file, such as Document or Spreadsheet"`
	Author     string   `json:"author" metadata:"author" description:"Who created the file"`
	ModifiedBy string   `json:"modified_by" metadata:"modified_by" description:"Who last changed the file"`
	CreatedAt  string   `json:"created_at" metadata:"created_at" description:"When the file was created"`
	ModifiedAt string   `json:"modified_at" metadata:"modified_at" description:"When the file was last changed"`
	Owners     []string `json:"owners" metadata:"owners" description:"Owners: the author"`
	URL        string   `json:"url" metadata:"url" description:"File web URL"`
}

// ListFields represents SharePoint list metadata fields
// +marmot:metadata
type ListFields struct {
	ListID      string   `json:"list_id" metadata:"list_id" description:"List ID"`
	SiteID      string   `json:"site_id" metadata:"site_id" description:"ID of the site holding the list"`
	Site        string   `json:"site" metadata:"site" description:"Name of the site holding the list"`
	Template    string   `json:"template" metadata:"template" description:"List template, such as genericList"`
	ColumnCount int      `json:"column_count" metadata:"column_count" description:"Number of visible columns"`
	CreatedBy   string   `json:"created_by" metadata:"created_by" description:"Who created the list"`
	Owners      []string `json:"owners" metadata:"owners" description:"Owners: the list's creator"`
	URL         string   `json:"url" metadata:"url" description:"List web URL"`
}

// PageFields represents SharePoint site page metadata fields
// +marmot:metadata
type PageFields struct {
	PageID           string   `json:"page_id" metadata:"page_id" description:"Page ID"`
	SiteID           string   `json:"site_id" metadata:"site_id" description:"ID of the site holding the page"`
	Site             string   `json:"site" metadata:"site" description:"Name of the site holding the page"`
	FileName         string   `json:"file_name" metadata:"file_name" description:"Page file name, such as Home.aspx"`
	PageLayout       string   `json:"page_layout" metadata:"page_layout" description:"Page layout, such as article"`
	Author           string   `json:"author" metadata:"author" description:"Who created the page"`
	ModifiedBy       string   `json:"modified_by" metadata:"modified_by" description:"Who last changed the page"`
	Owners           []string `json:"owners" metadata:"owners" description:"Owners: the author"`
	URL              string   `json:"url" metadata:"url" description:"Page web URL"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the page, and what opens it"`
}

// TeamFields represents Microsoft Teams team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID     string   `json:"team_id" metadata:"team_id" description:"Team ID, also the ID of its Microsoft 365 group"`
	Visibility string   `json:"visibility" metadata:"visibility" description:"public or private"`
	IsArchived bool     `json:"is_archived" metadata:"is_archived" description:"Whether the team is archived"`
	SiteID     string   `json:"site_id" metadata:"site_id" description:"ID of the team's SharePoint site"`
	Owners     []string `json:"owners" metadata:"owners" description:"Owners of the team"`
	URL        string   `json:"url" metadata:"url" description:"Team web URL"`
}

// ChannelFields represents Microsoft Teams channel metadata fields
// +marmot:metadata
type ChannelFields struct {
	ChannelID      string `json:"channel_id" metadata:"channel_id" description:"Channel ID"`
	TeamID         string `json:"team_id" metadata:"team_id" description:"ID of the team"`
	Team           string `json:"team" metadata:"team" description:"Name of the team"`
	MembershipType string `json:"membership_type" metadata:"membership_type" description:"Always standard, as private and shared channels are left out"`
	IsArchived     bool   `json:"is_archived" metadata:"is_archived" description:"Whether the channel is archived"`
	CreatedAt      string `json:"created_at" metadata:"created_at" description:"When the channel was created"`
	URL            string `json:"url" metadata:"url" description:"Channel web URL"`
}
