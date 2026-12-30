package monday

// WorkspaceFields represents monday.com workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	WorkspaceID string `json:"workspace_id" metadata:"workspace_id" description:"monday.com workspace ID"`
	Kind        string `json:"kind" metadata:"kind" description:"Who can join the workspace: open, closed or template"`
	CreatedAt   string `json:"created_at" metadata:"created_at" description:"When the workspace was created"`
}

// BoardFields represents monday.com board metadata fields
// +marmot:metadata
type BoardFields struct {
	BoardID         string   `json:"board_id" metadata:"board_id" description:"monday.com board ID"`
	Workspace       string   `json:"workspace" metadata:"workspace" description:"Name of the workspace the board is in"`
	WorkspaceID     string   `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace the board is in"`
	BoardKind       string   `json:"board_kind" metadata:"board_kind" description:"Who can see the board. Always public, the whole account, as private and shareable boards are left out"`
	State           string   `json:"state" metadata:"state" description:"State of the board, such as active"`
	BoardFolder     string   `json:"board_folder" metadata:"board_folder" description:"Name of the folder the board is in"`
	BoardFolderID   string   `json:"board_folder_id" metadata:"board_folder_id" description:"ID of the folder the board is in"`
	ItemTerminology string   `json:"item_terminology" metadata:"item_terminology" description:"What the board calls its items, such as Task or Lead"`
	Owners          []string `json:"owners" metadata:"owners" description:"Display names of the board owners"`
	Groups          []string `json:"groups" metadata:"groups" description:"Titles of the board's groups, in board order"`
	GroupsTruncated bool     `json:"groups_truncated" metadata:"groups_truncated" description:"Set when the board has more groups than the plugin keeps"`
	ConnectedBoards []string `json:"connected_boards" metadata:"connected_boards" description:"IDs of the boards the board's connect boards columns link to"`
	MirroredBoards  []string `json:"mirrored_boards" metadata:"mirrored_boards" description:"IDs of the boards the board's mirror columns show columns of"`
	URL             string   `json:"url" metadata:"url" description:"Board URL in monday.com"`
}
