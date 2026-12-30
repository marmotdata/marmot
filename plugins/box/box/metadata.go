package box

// Asset types.
const (
	templateType       = "MetadataTemplate"
	classificationType = "Classification"
	folderType         = "Folder"
	documentType       = "Document"
)

// TemplateFields represents Box metadata template metadata fields
// +marmot:metadata
type TemplateFields struct {
	TemplateKey string `json:"template_key" metadata:"template_key" description:"Template key, used in the API and in metadata queries"`
	TemplateID  string `json:"template_id" metadata:"template_id" description:"Template ID"`
	Scope       string `json:"scope" metadata:"scope" description:"Scope of the template, such as enterprise_123456"`
	Hidden      bool   `json:"hidden" metadata:"hidden" description:"Whether the template is hidden from people in the Box web and mobile apps"`
	FieldCount  int    `json:"field_count" metadata:"field_count" description:"Number of fields in the template"`
}

// ClassificationFields represents Box classification label metadata fields
// +marmot:metadata
type ClassificationFields struct {
	ClassificationID string `json:"classification_id" metadata:"classification_id" description:"ID of the classification label"`
	Key              string `json:"key" metadata:"key" description:"Name of the label as files carry it, such as Confidential"`
}

// FolderFields represents Box folder metadata fields
// +marmot:metadata
type FolderFields struct {
	FolderID          string   `json:"folder_id" metadata:"folder_id" description:"Folder ID"`
	Path              string   `json:"path" metadata:"path" description:"Path of the folder from the root of the account, such as /All Files/Finance"`
	Owner             string   `json:"owner" metadata:"owner" description:"Display name of the folder's owner"`
	Owners            []string `json:"owners" metadata:"owners" description:"Owners: the folder's owner"`
	Classification    string   `json:"classification" metadata:"classification" description:"Security classification label applied to the folder"`
	MetadataTemplates []string `json:"metadata_templates" metadata:"metadata_templates" description:"Names of the enterprise metadata templates applied to the folder"`
	SharedLinkAccess  string   `json:"shared_link_access" metadata:"shared_link_access" description:"Who a shared link to the folder lets in: open, company or collaborators. The link itself is never recorded"`
	Groups            []string `json:"groups" metadata:"groups" description:"Names of the groups that collaborate on the folder"`
	URL               string   `json:"url" metadata:"url" description:"Folder URL in Box"`
}

// DocumentFields represents Box file metadata fields
// +marmot:metadata
type DocumentFields struct {
	FileID            string                    `json:"file_id" metadata:"file_id" description:"File ID"`
	Extension         string                    `json:"extension" metadata:"extension" description:"File extension, such as pdf"`
	Path              string                    `json:"path" metadata:"path" description:"Path of the file from the root of the account"`
	Owner             string                    `json:"owner" metadata:"owner" description:"Display name of the file's owner"`
	Owners            []string                  `json:"owners" metadata:"owners" description:"Owners: the file's owner"`
	Classification    string                    `json:"classification" metadata:"classification" description:"Security classification label applied to the file"`
	MetadataTemplates []string                  `json:"metadata_templates" metadata:"metadata_templates" description:"Names of the enterprise metadata templates applied to the file"`
	TemplateValues    map[string]map[string]any `json:"template_values" metadata:"template_values" description:"Values of each applied enterprise metadata template, by template key and then field key"`
	SharedLinkAccess  string                    `json:"shared_link_access" metadata:"shared_link_access" description:"Who a shared link to the file lets in: open, company or collaborators. The link itself is never recorded"`
	URL               string                    `json:"url" metadata:"url" description:"File URL in Box"`
	TextClosedReason  string                    `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the document, and what opens it"`
}
