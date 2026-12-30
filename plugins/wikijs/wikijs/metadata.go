package wikijs

// WikiFields represents Wiki.js wiki metadata fields
// +marmot:metadata
type WikiFields struct {
	URL string `json:"url" metadata:"url" description:"Address of the wiki"`
}

// FolderFields represents Wiki.js folder metadata fields
// +marmot:metadata
type FolderFields struct {
	Path   string `json:"path" metadata:"path" description:"Path of the folder in the wiki, such as engineering/runbooks"`
	Locale string `json:"locale" metadata:"locale" description:"Locale of the pages in the folder, such as en"`
}

// PageFields represents Wiki.js page metadata fields
// +marmot:metadata
type PageFields struct {
	PageID           int64    `json:"page_id" metadata:"page_id" description:"Wiki.js page ID, which stays the same when the page moves"`
	Path             string   `json:"path" metadata:"path" description:"Path of the page in the wiki, such as engineering/runbooks/deploy"`
	Locale           string   `json:"locale" metadata:"locale" description:"Locale of the page, such as en"`
	Tags             []string `json:"tags" metadata:"tags" description:"The page's Wiki.js tags"`
	Published        bool     `json:"published" metadata:"published" description:"Whether the page is published"`
	Private          bool     `json:"private" metadata:"private" description:"Whether the page is private"`
	Editor           string   `json:"editor" metadata:"editor" description:"Editor the page is written in, such as markdown, ckeditor or code"`
	ContentType      string   `json:"content_type" metadata:"content_type" description:"Format of the page's text, such as markdown or html"`
	Author           string   `json:"author" metadata:"author" description:"Display name of the person who last edited the page, when authors are included"`
	Creator          string   `json:"creator" metadata:"creator" description:"Display name of the person who created the page, when authors are included"`
	CreatedAt        string   `json:"created_at" metadata:"created_at" description:"When the page was created"`
	UpdatedAt        string   `json:"updated_at" metadata:"updated_at" description:"When the page was last changed"`
	URL              string   `json:"url" metadata:"url" description:"Page URL in the wiki"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the page, and what opens it"`
}
