package clickup

// WorkspaceFields represents ClickUp workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	WorkspaceID      string   `json:"workspace_id" metadata:"workspace_id" description:"ClickUp workspace ID, which the API calls a team ID"`
	URL              string   `json:"url" metadata:"url" description:"Workspace URL in ClickUp"`
	Members          []string `json:"members" metadata:"members" description:"Display names of the workspace's members, kept only when members are turned on"`
	MembersTruncated bool     `json:"members_truncated" metadata:"members_truncated" description:"Set when the workspace has more members than the plugin keeps"`
}

// SpaceFields represents ClickUp space metadata fields
// +marmot:metadata
type SpaceFields struct {
	SpaceID           string   `json:"space_id" metadata:"space_id" description:"ClickUp space ID"`
	Workspace         string   `json:"workspace" metadata:"workspace" description:"Name of the workspace the space is in"`
	WorkspaceID       string   `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace the space is in"`
	Private           bool     `json:"private" metadata:"private" description:"Whether only invited members can see the space"`
	Archived          bool     `json:"archived" metadata:"archived" description:"Whether the space is archived"`
	Statuses          []string `json:"statuses" metadata:"statuses" description:"Task statuses of the space, in order"`
	MultipleAssignees bool     `json:"multiple_assignees" metadata:"multiple_assignees" description:"Whether a task in the space can have more than one assignee"`
	Features          []string `json:"features" metadata:"features" description:"ClickApps turned on in the space, such as due_dates or time_tracking"`
	Members           []string `json:"members" metadata:"members" description:"Display names of the space's members, kept only when members are turned on"`
	MembersTruncated  bool     `json:"members_truncated" metadata:"members_truncated" description:"Set when the space has more members than the plugin keeps"`
}

// FolderFields represents ClickUp folder metadata fields
// +marmot:metadata
type FolderFields struct {
	FolderID         string   `json:"folder_id" metadata:"folder_id" description:"ClickUp folder ID"`
	Space            string   `json:"space" metadata:"space" description:"Name of the space the folder is in"`
	SpaceID          string   `json:"space_id" metadata:"space_id" description:"ID of the space the folder is in"`
	ParentFolderID   string   `json:"parent_folder_id" metadata:"parent_folder_id" description:"ID of the folder this folder is nested in"`
	Hidden           bool     `json:"hidden" metadata:"hidden" description:"Whether the folder is hidden from the sidebar"`
	Archived         bool     `json:"archived" metadata:"archived" description:"Whether the folder is archived"`
	OverrideStatuses bool     `json:"override_statuses" metadata:"override_statuses" description:"Whether the folder sets its own task statuses instead of the space's"`
	Statuses         []string `json:"statuses" metadata:"statuses" description:"Task statuses that apply in the folder, in order"`
}

// ListFields represents ClickUp list metadata fields
// +marmot:metadata
type ListFields struct {
	ListID                string   `json:"list_id" metadata:"list_id" description:"ClickUp list ID"`
	Space                 string   `json:"space" metadata:"space" description:"Name of the space the list is in"`
	SpaceID               string   `json:"space_id" metadata:"space_id" description:"ID of the space the list is in"`
	Folder                string   `json:"folder" metadata:"folder" description:"Name of the folder the list is in, if any"`
	FolderID              string   `json:"folder_id" metadata:"folder_id" description:"ID of the folder the list is in, if any"`
	Archived              bool     `json:"archived" metadata:"archived" description:"Whether the list is archived"`
	OverrideStatuses      bool     `json:"override_statuses" metadata:"override_statuses" description:"Whether the list sets its own task statuses instead of inheriting them"`
	Statuses              []string `json:"statuses" metadata:"statuses" description:"Task statuses that apply in the list, in order"`
	Priority              string   `json:"priority" metadata:"priority" description:"Priority set on the list, such as high"`
	DueDate               string   `json:"due_date" metadata:"due_date" description:"Due date set on the list"`
	LinkedLists           []string `json:"linked_lists" metadata:"linked_lists" description:"IDs of the lists the list's relationship fields link to"`
	CustomFieldsTruncated bool     `json:"custom_fields_truncated" metadata:"custom_fields_truncated" description:"Set when the list has more custom fields than the plugin keeps"`
	URL                   string   `json:"url" metadata:"url" description:"List URL in ClickUp"`
	TextClosedReason      string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the description of the list, and what opens it"`
}
