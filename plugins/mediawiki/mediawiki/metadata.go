package mediawiki

// Asset types.
const (
	wikiType      = "Wiki"
	namespaceType = "Namespace"
	categoryType  = "Category"
	pageType      = "Page"
)

// WikiFields represents MediaWiki site metadata fields
// +marmot:metadata
type WikiFields struct {
	WikiID      string `json:"wiki_id" metadata:"wiki_id" description:"The wiki's database ID, such as enwiki"`
	Generator   string `json:"generator" metadata:"generator" description:"The MediaWiki version the wiki runs, such as MediaWiki 1.47.1"`
	MainPage    string `json:"main_page" metadata:"main_page" description:"Title of the wiki's main page"`
	Language    string `json:"language" metadata:"language" description:"The wiki's content language code"`
	Server      string `json:"server" metadata:"server" description:"The address the wiki serves its pages from"`
	MainPageURL string `json:"url" metadata:"url" description:"Link to the wiki's main page"`
}

// NamespaceFields represents MediaWiki namespace metadata fields
// +marmot:metadata
type NamespaceFields struct {
	NamespaceID   int    `json:"namespace_id" metadata:"namespace_id" description:"Numeric ID of the namespace, such as 0 for the main namespace"`
	CanonicalName string `json:"canonical_name" metadata:"canonical_name" description:"The namespace's name in every MediaWiki, such as Project, when it has one"`
	Content       bool   `json:"content" metadata:"content" description:"Whether the wiki counts the namespace's pages as content"`
}

// CategoryFields represents MediaWiki category metadata fields
// +marmot:metadata
type CategoryFields struct {
	Category string `json:"category" metadata:"category" description:"The category's name, without the namespace prefix"`
	HasPage  bool   `json:"has_page" metadata:"has_page" description:"Whether the category has a description page of its own"`
	URL      string `json:"url" metadata:"url" description:"Link to the category's page"`
}

// PageFields represents MediaWiki page metadata fields
// +marmot:metadata
type PageFields struct {
	PageID           int64    `json:"page_id" metadata:"page_id" description:"MediaWiki page ID, which stays the same when the page is renamed"`
	Title            string   `json:"title" metadata:"title" description:"The page's full title, with its namespace prefix"`
	Namespace        string   `json:"namespace" metadata:"namespace" description:"Name of the namespace holding the page"`
	NamespaceID      int      `json:"namespace_id" metadata:"namespace_id" description:"Numeric ID of the namespace holding the page"`
	Categories       []string `json:"categories" metadata:"categories" description:"Visible categories the page is in, without the namespace prefix"`
	Language         string   `json:"language" metadata:"language" description:"The page's content language code"`
	ContentModel     string   `json:"content_model" metadata:"content_model" description:"How the page's content is stored, such as wikitext"`
	Protection       []string `json:"protection" metadata:"protection" description:"The page's protections, as action=level, such as edit=sysop"`
	Aliases          []string `json:"aliases" metadata:"aliases" description:"Titles of the redirects that lead to the page"`
	LastEditedBy     string   `json:"last_edited_by" metadata:"last_edited_by" description:"Username of the account that made the latest revision; anonymous and temporary editors are left out"`
	URL              string   `json:"url" metadata:"url" description:"Link to the page"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the page, and what opens it"`
}
