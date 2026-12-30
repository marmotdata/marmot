package trello

// WorkspaceFields represents Trello workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	WorkspaceID   string `json:"workspace_id" metadata:"workspace_id" description:"Trello workspace ID"`
	WorkspaceName string `json:"workspace_name" metadata:"workspace_name" description:"Short name of the workspace, as it appears in the workspace's URL"`
	URL           string `json:"url" metadata:"url" description:"Workspace URL in Trello"`
	TextClosed    string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and models don't read the workspace's text, when they don't"`
}

// BoardFields represents Trello board metadata fields
// +marmot:metadata
type BoardFields struct {
	BoardID         string   `json:"board_id" metadata:"board_id" description:"Trello board ID"`
	Workspace       string   `json:"workspace" metadata:"workspace" description:"Display name of the workspace the board is in"`
	WorkspaceID     string   `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace the board is in"`
	Closed          bool     `json:"closed" metadata:"closed" description:"Set when the board is closed, Trello's archived state"`
	PermissionLevel string   `json:"permission_level" metadata:"permission_level" description:"Who can see the board: org, enterprise or public. Private boards are left out"`
	URL             string   `json:"url" metadata:"url" description:"Board URL in Trello"`
	Lists           []string `json:"lists" metadata:"lists" description:"Names of the board's open lists, in board order"`
	ListsTruncated  bool     `json:"lists_truncated" metadata:"lists_truncated" description:"Set when the board has more lists than the plugin keeps"`
	Labels          []string `json:"labels" metadata:"labels" description:"Names of the board's labels"`
	LabelsTruncated bool     `json:"labels_truncated" metadata:"labels_truncated" description:"Set when the board has more named labels than the plugin keeps"`
	Members         []string `json:"members" metadata:"members" description:"Display names of the board's members, kept only when the pipeline opts in"`
	MembersTrunc    bool     `json:"members_truncated" metadata:"members_truncated" description:"Set when the board has more members than the plugin keeps"`
	TextClosed      string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and models don't read the board's text, when they don't"`
}
