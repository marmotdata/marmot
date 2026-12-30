package notion

// PageFields represents Notion page metadata fields
// +marmot:metadata
type PageFields struct {
	PageID           string   `json:"page_id" metadata:"page_id" description:"Notion page ID"`
	URL              string   `json:"url" metadata:"url" description:"Page URL in Notion"`
	PublicURL        string   `json:"public_url" metadata:"public_url" description:"Public URL, when the page is published to the web"`
	ParentType       string   `json:"parent_type" metadata:"parent_type" description:"What the page sits in: page_id, data_source_id, block_id or workspace"`
	DatabaseRow      bool     `json:"database_row" metadata:"database_row" description:"Whether the page is a row of a database"`
	CreatedTime      string   `json:"created_time" metadata:"created_time" description:"When the page was created"`
	LastEditedTime   string   `json:"last_edited_time" metadata:"last_edited_time" description:"When the page was last edited"`
	CreatedBy        string   `json:"created_by" metadata:"created_by" description:"Who created the page"`
	LastEditedBy     string   `json:"last_edited_by" metadata:"last_edited_by" description:"Who last edited the page"`
	Owner            string   `json:"owner" metadata:"owner" description:"Owner: the person who created the page"`
	Owners           []string `json:"owners" metadata:"owners" description:"Owners: the person who created the page"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the page, and what opens it"`
}

// DatabaseFields represents Notion database metadata fields
// +marmot:metadata
type DatabaseFields struct {
	DataSourceID   string   `json:"data_source_id" metadata:"data_source_id" description:"Notion data source ID"`
	DatabaseID     string   `json:"database_id" metadata:"database_id" description:"ID of the database holding the data source"`
	URL            string   `json:"url" metadata:"url" description:"Database URL in Notion"`
	Properties     []string `json:"properties" metadata:"properties" description:"The database's properties, each with its type"`
	CreatedTime    string   `json:"created_time" metadata:"created_time" description:"When the database was created"`
	LastEditedTime string   `json:"last_edited_time" metadata:"last_edited_time" description:"When the database was last edited"`
	CreatedBy      string   `json:"created_by" metadata:"created_by" description:"Who created the database"`
	LastEditedBy   string   `json:"last_edited_by" metadata:"last_edited_by" description:"Who last edited the database"`
	Owner          string   `json:"owner" metadata:"owner" description:"Owner: the person who created the database"`
	Owners         []string `json:"owners" metadata:"owners" description:"Owners: the person who created the database"`
}
