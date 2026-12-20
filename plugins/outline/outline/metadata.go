package outline

// Asset types.
const (
	collectionType = "Collection"
	documentType   = "Document"
	teamType       = "Team"
)

// CollectionFields represents Outline collection metadata fields
// +marmot:metadata
type CollectionFields struct {
	CollectionID string `json:"collection_id" metadata:"collection_id" description:"Outline collection ID"`
	URLID        string `json:"url_id" metadata:"url_id" description:"Short ID used in the collection's URL"`
	Permission   string `json:"permission" metadata:"permission" description:"What every member of the workspace may do in the collection: read, read_write, or none when access is by membership only"`
	Icon         string `json:"icon" metadata:"icon" description:"The collection's icon or emoji"`
	Sharing      bool   `json:"sharing" metadata:"sharing" description:"Whether documents in the collection may be shared publicly"`
	CreatedAt    string `json:"created_at" metadata:"created_at" description:"When the collection was created"`
	URL          string `json:"url" metadata:"url" description:"Collection URL in Outline"`
}

// DocumentFields represents Outline document metadata fields
// +marmot:metadata
type DocumentFields struct {
	DocumentID   string   `json:"document_id" metadata:"document_id" description:"Outline document ID"`
	URLID        string   `json:"url_id" metadata:"url_id" description:"Short ID used in the document's URL"`
	CollectionID string   `json:"collection_id" metadata:"collection_id" description:"ID of the collection holding the document"`
	Collection   string   `json:"collection" metadata:"collection" description:"Name of the collection holding the document"`
	ParentID     string   `json:"parent_document_id" metadata:"parent_document_id" description:"ID of the document this one is nested under, if any"`
	Template     bool     `json:"template" metadata:"template" description:"Whether the document is a template"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When the document was created"`
	PublishedAt  string   `json:"published_at" metadata:"published_at" description:"When the document was published"`
	UpdatedAt    string   `json:"updated_at" metadata:"updated_at" description:"When the document was last changed"`
	CreatedBy    string   `json:"created_by" metadata:"created_by" description:"Display name of the person who created the document"`
	LastEditedBy string   `json:"last_edited_by" metadata:"last_edited_by" description:"Display name of the person who last changed the document"`
	Owner        string   `json:"owner" metadata:"owner" description:"Owner: the person who created the document"`
	Owners       []string `json:"owners" metadata:"owners" description:"Owners: the person who created the document"`
	URL          string   `json:"url" metadata:"url" description:"Document URL in Outline"`
}

// TeamFields represents Outline group metadata fields
// +marmot:metadata
type TeamFields struct {
	GroupID   string `json:"group_id" metadata:"group_id" description:"Outline group ID"`
	CreatedAt string `json:"created_at" metadata:"created_at" description:"When the group was created"`
}
