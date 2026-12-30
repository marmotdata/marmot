package figma

// TeamFields represents Figma team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID string `json:"team_id" metadata:"team_id" description:"Figma team ID"`
}

// ProjectFields represents Figma project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectID string `json:"project_id" metadata:"project_id" description:"Figma project ID"`
	Team      string `json:"team" metadata:"team" description:"Team the project belongs to"`
}

// FileFields represents Figma file metadata fields
// +marmot:metadata
type FileFields struct {
	FileKey          string `json:"file_key" metadata:"file_key" description:"Figma file key, the part of the file's URL that names it"`
	Project          string `json:"project" metadata:"project" description:"Project the file is in"`
	Team             string `json:"team" metadata:"team" description:"Team the file's project belongs to"`
	EditorType       string `json:"editor_type" metadata:"editor_type" description:"Editor the file opens in, such as figma, figjam or slides"`
	URL              string `json:"url" metadata:"url" description:"File URL in Figma"`
	PublishedLibrary bool   `json:"published_library" metadata:"published_library" description:"Whether the file publishes components, component sets, styles or variables as a library"`
}

// ComponentFields represents Figma published component and component set metadata fields
// +marmot:metadata
type ComponentFields struct {
	ComponentKey     string   `json:"component_key" metadata:"component_key" description:"Figma component key, which stays the same across files that use the component"`
	FileKey          string   `json:"file_key" metadata:"file_key" description:"Key of the library file the component is published from"`
	File             string   `json:"file" metadata:"file" description:"Name of that file"`
	NodeID           string   `json:"node_id" metadata:"node_id" description:"ID of the component's node in the file"`
	Page             string   `json:"page" metadata:"page" description:"Page of the file the component is on"`
	Frame            string   `json:"frame" metadata:"frame" description:"Frame that contains the component"`
	ComponentSet     string   `json:"component_set" metadata:"component_set" description:"Component set the component is a variant of"`
	DevResources     []string `json:"dev_resources" metadata:"dev_resources" description:"URLs of the Dev Mode resources linked to the component, such as code, stories or tickets"`
	CreatedAt        string   `json:"created_at" metadata:"created_at" description:"When the component was created"`
	UpdatedAt        string   `json:"updated_at" metadata:"updated_at" description:"When the component was last published"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the description of the component, and what opens it"`
}

// StyleFields represents Figma published style metadata fields
// +marmot:metadata
type StyleFields struct {
	StyleKey         string `json:"style_key" metadata:"style_key" description:"Figma style key, which stays the same across files that use the style"`
	StyleType        string `json:"style_type" metadata:"style_type" description:"Kind of style: FILL, TEXT, EFFECT or GRID"`
	FileKey          string `json:"file_key" metadata:"file_key" description:"Key of the library file the style is published from"`
	File             string `json:"file" metadata:"file" description:"Name of that file"`
	NodeID           string `json:"node_id" metadata:"node_id" description:"ID of the style's node in the file"`
	CreatedAt        string `json:"created_at" metadata:"created_at" description:"When the style was created"`
	UpdatedAt        string `json:"updated_at" metadata:"updated_at" description:"When the style was last published"`
	TextClosedReason string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the description of the style, and what opens it"`
}

// CollectionFields represents Figma published variable collection metadata fields
// +marmot:metadata
type CollectionFields struct {
	CollectionKey string `json:"collection_key" metadata:"collection_key" description:"Figma variable collection key, which stays the same across files that use the collection"`
	FileKey       string `json:"file_key" metadata:"file_key" description:"Key of the library file the collection is published from"`
	File          string `json:"file" metadata:"file" description:"Name of that file"`
}
