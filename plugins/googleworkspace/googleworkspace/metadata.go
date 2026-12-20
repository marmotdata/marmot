package googleworkspace

// GroupFields represents Google group metadata fields
// +marmot:metadata
type GroupFields struct {
	GroupID          string   `json:"group_id" metadata:"group_id" description:"Google group ID"`
	Email            string   `json:"email" metadata:"email" description:"The group's email address, which is also its name in the catalog"`
	DisplayName      string   `json:"display_name" metadata:"display_name" description:"The group's display name in Google Workspace"`
	Aliases          []string `json:"aliases" metadata:"aliases" description:"Other email addresses of the group"`
	AdminCreated     bool     `json:"admin_created" metadata:"admin_created" description:"Set when an admin created the group, rather than a user"`
	Members          []string `json:"members" metadata:"members" description:"Member users as display name and work email, only when include_members is on; suspended members are left out"`
	MembersTruncated bool     `json:"members_truncated" metadata:"members_truncated" description:"Set when the group has more member users than max_members"`
	URL              string   `json:"url" metadata:"url" description:"Group page in the Google Admin console"`
}

// OrgUnitFields represents organisational unit metadata fields
// +marmot:metadata
type OrgUnitFields struct {
	OrgUnitID  string `json:"org_unit_id" metadata:"org_unit_id" description:"Organisational unit ID"`
	Path       string `json:"path" metadata:"path" description:"Full path of the unit, such as /Engineering/Data; the top-level unit is /"`
	ParentPath string `json:"parent_path" metadata:"parent_path" description:"Path of the unit that contains this one"`
}

// DriveFields represents shared drive metadata fields
// +marmot:metadata
type DriveFields struct {
	DriveID      string   `json:"drive_id" metadata:"drive_id" description:"Shared drive ID"`
	Created      string   `json:"created" metadata:"created" description:"When the shared drive was created"`
	Hidden       bool     `json:"hidden" metadata:"hidden" description:"Set when the shared drive is hidden from the default view"`
	Restrictions []string `json:"restrictions" metadata:"restrictions" description:"Restrictions turned on for the drive, such as domain_users_only or copy_requires_writer_permission"`
	GroupAccess  []string `json:"group_access" metadata:"group_access" description:"Groups with access to the drive, as email (role); people with access of their own are never recorded"`
	URL          string   `json:"url" metadata:"url" description:"The shared drive in Google Drive"`
}

// FolderFields represents the metadata of a folder at the top of a shared drive
// +marmot:metadata
type FolderFields struct {
	FolderID string `json:"folder_id" metadata:"folder_id" description:"Drive folder ID"`
	DriveID  string `json:"drive_id" metadata:"drive_id" description:"ID of the shared drive the folder is in"`
	URL      string `json:"url" metadata:"url" description:"The folder in Google Drive"`
}
