package dropbox

// Asset types.
const (
	folderType = "Folder"
	fileType   = "File"
)

// FolderFields represents Dropbox folder metadata fields
// +marmot:metadata
type FolderFields struct {
	FolderID       string   `json:"folder_id" metadata:"folder_id" description:"Folder ID, such as id:a4ayc_80_OEAAAAAAAAAXz"`
	Path           string   `json:"path" metadata:"path" description:"Path of the folder from the root of the account or team space, such as /Finance/Policies"`
	Shared         bool     `json:"shared" metadata:"shared" description:"Whether the folder is a shared or team folder"`
	SharedFolderID string   `json:"shared_folder_id" metadata:"shared_folder_id" description:"ID of the shared folder, when the folder is one"`
	TeamFolder     bool     `json:"team_folder" metadata:"team_folder" description:"Whether the folder is a team folder"`
	Owners         []string `json:"owners" metadata:"owners" description:"Display names of the people who own the shared folder"`
	Members        []string `json:"members" metadata:"members" description:"Display names of the people the shared folder is shared with, when shared folder members are recorded"`
	Groups         []string `json:"groups" metadata:"groups" description:"Names of the groups the shared folder is shared with, when shared folder members are recorded"`
	URL            string   `json:"url" metadata:"url" description:"Folder URL in Dropbox"`
}

// FileFields represents Dropbox file metadata fields
// +marmot:metadata
type FileFields struct {
	FileID      string `json:"file_id" metadata:"file_id" description:"File ID, such as id:a4ayc_80_OEAAAAAAAAAXw"`
	Path        string `json:"path" metadata:"path" description:"Path of the file from the root of the account or team space"`
	Extension   string `json:"extension" metadata:"extension" description:"File extension, such as pdf, or paper for a Dropbox Paper document"`
	Modified    string `json:"modified" metadata:"modified" description:"When the file last changed in Dropbox"`
	ContentHash string `json:"content_hash" metadata:"content_hash" description:"Dropbox content hash of the file, which changes when its content does"`
	PublicLink  string `json:"public_link" metadata:"public_link" description:"Shared link to the file that anyone may open, when one already exists. Links limited to a team, a password or members are never recorded"`
	URL         string `json:"url" metadata:"url" description:"File URL in Dropbox"`
	TextClosed  string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and models don't read the file's text, when they don't"`
}
