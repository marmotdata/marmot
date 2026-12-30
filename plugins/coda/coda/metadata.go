package coda

// WorkspaceFields represents Coda workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	WorkspaceID string `json:"workspace_id" metadata:"workspace_id" description:"Coda workspace ID, starting with ws-"`
	URL         string `json:"url" metadata:"url" description:"Workspace URL in Coda"`
}

// FolderFields represents Coda folder metadata fields
// +marmot:metadata
type FolderFields struct {
	FolderID    string `json:"folder_id" metadata:"folder_id" description:"Coda folder ID"`
	Workspace   string `json:"workspace" metadata:"workspace" description:"Name of the workspace the folder is in"`
	WorkspaceID string `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace the folder is in"`
	URL         string `json:"url" metadata:"url" description:"Folder URL in Coda"`
}

// DocFields represents Coda doc metadata fields
// +marmot:metadata
type DocFields struct {
	DocID            string `json:"doc_id" metadata:"doc_id" description:"Coda doc ID, the part of the doc's URL after _d"`
	Owner            string `json:"owner" metadata:"owner" description:"Display name of the doc's owner. Their email address is never kept"`
	Workspace        string `json:"workspace" metadata:"workspace" description:"Name of the workspace the doc is in"`
	WorkspaceID      string `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace the doc is in"`
	Folder           string `json:"folder" metadata:"folder" description:"Name of the folder the doc is in"`
	FolderID         string `json:"folder_id" metadata:"folder_id" description:"ID of the folder the doc is in"`
	URL              string `json:"url" metadata:"url" description:"Doc URL in Coda"`
	CreatedAt        string `json:"created_at" metadata:"created_at" description:"When the doc was created"`
	UpdatedAt        string `json:"updated_at" metadata:"updated_at" description:"When the doc was last changed"`
	OverAPISizeLimit bool   `json:"over_api_size_limit" metadata:"over_api_size_limit" description:"Set when the doc is too large for Coda's API, which then may not list all of its pages and tables"`
}

// PageFields represents Coda page metadata fields
// +marmot:metadata
type PageFields struct {
	PageID           string `json:"page_id" metadata:"page_id" description:"Coda page ID, such as canvas-IjkLmnO"`
	DocID            string `json:"doc_id" metadata:"doc_id" description:"ID of the doc the page is in"`
	Doc              string `json:"doc" metadata:"doc" description:"Name of the doc the page is in"`
	ParentPageID     string `json:"parent_page_id" metadata:"parent_page_id" description:"ID of the page this page is nested under"`
	ContentType      string `json:"content_type" metadata:"content_type" description:"Kind of page: canvas for a page of text and tables, embed for an embedded site, syncPage for a page synced from another doc"`
	Hidden           bool   `json:"hidden" metadata:"hidden" description:"Whether the page is hidden in the doc"`
	URL              string `json:"url" metadata:"url" description:"Page URL in Coda"`
	CreatedAt        string `json:"created_at" metadata:"created_at" description:"When the page was created"`
	UpdatedAt        string `json:"updated_at" metadata:"updated_at" description:"When the page's content was last changed"`
	TextClosedReason string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the page, and what opens it"`
}

// TableFields represents Coda table metadata fields
// +marmot:metadata
type TableFields struct {
	TableID       string   `json:"table_id" metadata:"table_id" description:"Coda table ID, such as grid-pqRst-U"`
	DocID         string   `json:"doc_id" metadata:"doc_id" description:"ID of the doc the table is in"`
	Doc           string   `json:"doc" metadata:"doc" description:"Name of the doc the table is in"`
	Page          string   `json:"page" metadata:"page" description:"Name of the page the table is on"`
	PageID        string   `json:"page_id" metadata:"page_id" description:"ID of the page the table is on"`
	DisplayColumn string   `json:"display_column" metadata:"display_column" description:"Name of the column that names each row"`
	Layout        string   `json:"layout" metadata:"layout" description:"How the table is laid out, such as default, card or calendar"`
	LinkedTables  []string `json:"linked_tables" metadata:"linked_tables" description:"IDs of the tables the table's lookup columns point at, as doc ID/table ID"`
	URL           string   `json:"url" metadata:"url" description:"Table URL in Coda"`
	CreatedAt     string   `json:"created_at" metadata:"created_at" description:"When the table was created"`
}

// ViewFields represents Coda view metadata fields
// +marmot:metadata
type ViewFields struct {
	ViewID   string `json:"view_id" metadata:"view_id" description:"Coda ID of the view, such as table-AbCdEf"`
	TableID  string `json:"table_id" metadata:"table_id" description:"ID of the table the view shows"`
	Table    string `json:"table" metadata:"table" description:"Name of the table the view shows"`
	DocID    string `json:"doc_id" metadata:"doc_id" description:"ID of the doc the view is in"`
	Doc      string `json:"doc" metadata:"doc" description:"Name of the doc the view is in"`
	Page     string `json:"page" metadata:"page" description:"Name of the page the view is on"`
	PageID   string `json:"page_id" metadata:"page_id" description:"ID of the page the view is on"`
	Layout   string `json:"layout" metadata:"layout" description:"How the view is laid out, such as default, card or calendar"`
	Filtered bool   `json:"filtered" metadata:"filtered" description:"Whether the view filters the table's rows"`
	URL      string `json:"url" metadata:"url" description:"View URL in Coda"`
}
