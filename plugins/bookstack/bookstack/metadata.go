package bookstack

// Asset types.
const (
	shelfType   = "Shelf"
	bookType    = "Book"
	chapterType = "Chapter"
	pageType    = "Page"
)

// ShelfFields represents BookStack shelf metadata fields
// +marmot:metadata
type ShelfFields struct {
	ShelfID   int64    `json:"shelf_id" metadata:"shelf_id" description:"BookStack shelf ID, which stays the same when the shelf is renamed"`
	Slug      string   `json:"slug" metadata:"slug" description:"The shelf's slug, as it appears in its address"`
	Tags      []string `json:"tags" metadata:"tags" description:"The shelf's BookStack tags, as name or name: value"`
	Owner     string   `json:"owner" metadata:"owner" description:"Display name of the shelf's owner"`
	CreatedBy string   `json:"created_by" metadata:"created_by" description:"Display name of the person who created the shelf"`
	UpdatedBy string   `json:"updated_by" metadata:"updated_by" description:"Display name of the person who last changed the shelf"`
	CreatedAt string   `json:"created_at" metadata:"created_at" description:"When the shelf was created"`
	UpdatedAt string   `json:"updated_at" metadata:"updated_at" description:"When the shelf was last changed"`
	URL       string   `json:"url" metadata:"url" description:"Link to the shelf"`
}

// BookFields represents BookStack book metadata fields
// +marmot:metadata
type BookFields struct {
	BookID    int64    `json:"book_id" metadata:"book_id" description:"BookStack book ID, which stays the same when the book is renamed"`
	Slug      string   `json:"slug" metadata:"slug" description:"The book's slug, as it appears in its address"`
	Tags      []string `json:"tags" metadata:"tags" description:"The book's BookStack tags, as name or name: value"`
	Owner     string   `json:"owner" metadata:"owner" description:"Display name of the book's owner"`
	CreatedBy string   `json:"created_by" metadata:"created_by" description:"Display name of the person who created the book"`
	UpdatedBy string   `json:"updated_by" metadata:"updated_by" description:"Display name of the person who last changed the book"`
	CreatedAt string   `json:"created_at" metadata:"created_at" description:"When the book was created"`
	UpdatedAt string   `json:"updated_at" metadata:"updated_at" description:"When the book was last changed"`
	URL       string   `json:"url" metadata:"url" description:"Link to the book"`
}

// ChapterFields represents BookStack chapter metadata fields
// +marmot:metadata
type ChapterFields struct {
	ChapterID int64    `json:"chapter_id" metadata:"chapter_id" description:"BookStack chapter ID, which stays the same when the chapter is renamed or moved"`
	Slug      string   `json:"slug" metadata:"slug" description:"The chapter's slug, as it appears in its address"`
	Book      string   `json:"book" metadata:"book" description:"Name of the book holding the chapter"`
	BookID    int64    `json:"book_id" metadata:"book_id" description:"ID of the book holding the chapter"`
	Priority  int64    `json:"priority" metadata:"priority" description:"The chapter's place in its book; lower comes first"`
	Tags      []string `json:"tags" metadata:"tags" description:"The chapter's BookStack tags, as name or name: value"`
	Owner     string   `json:"owner" metadata:"owner" description:"Display name of the chapter's owner"`
	CreatedBy string   `json:"created_by" metadata:"created_by" description:"Display name of the person who created the chapter"`
	UpdatedBy string   `json:"updated_by" metadata:"updated_by" description:"Display name of the person who last changed the chapter"`
	CreatedAt string   `json:"created_at" metadata:"created_at" description:"When the chapter was created"`
	UpdatedAt string   `json:"updated_at" metadata:"updated_at" description:"When the chapter was last changed"`
	URL       string   `json:"url" metadata:"url" description:"Link to the chapter"`
}

// PageFields represents BookStack page metadata fields
// +marmot:metadata
type PageFields struct {
	PageID           int64    `json:"page_id" metadata:"page_id" description:"BookStack page ID, which stays the same when the page is renamed or moved"`
	Slug             string   `json:"slug" metadata:"slug" description:"The page's slug, as it appears in its address"`
	Book             string   `json:"book" metadata:"book" description:"Name of the book holding the page"`
	BookID           int64    `json:"book_id" metadata:"book_id" description:"ID of the book holding the page"`
	Chapter          string   `json:"chapter" metadata:"chapter" description:"Name of the chapter holding the page, when it is in one"`
	ChapterID        int64    `json:"chapter_id" metadata:"chapter_id" description:"ID of the chapter holding the page, when it is in one"`
	Priority         int64    `json:"priority" metadata:"priority" description:"The page's place in its chapter or book; lower comes first"`
	Editor           string   `json:"editor" metadata:"editor" description:"The editor the page was last saved with, such as markdown or wysiwyg"`
	Draft            bool     `json:"draft" metadata:"draft" description:"Whether the page is an unpublished draft, catalogued only when drafts are turned on"`
	Template         bool     `json:"template" metadata:"template" description:"Whether the page is a template, catalogued only when templates are turned on"`
	Tags             []string `json:"tags" metadata:"tags" description:"The page's BookStack tags, as name or name: value"`
	Owner            string   `json:"owner" metadata:"owner" description:"Display name of the page's owner"`
	CreatedBy        string   `json:"created_by" metadata:"created_by" description:"Display name of the person who created the page"`
	UpdatedBy        string   `json:"updated_by" metadata:"updated_by" description:"Display name of the person who last edited the page"`
	CreatedAt        string   `json:"created_at" metadata:"created_at" description:"When the page was created"`
	UpdatedAt        string   `json:"updated_at" metadata:"updated_at" description:"When the page was last edited"`
	URL              string   `json:"url" metadata:"url" description:"Link to the page"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the page, and what opens it"`
}
