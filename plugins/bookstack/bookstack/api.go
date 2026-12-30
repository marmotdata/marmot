package bookstack

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// The shapes of BookStack's API answers, as its own API docs (/api/docs) and controllers give them. Only the fields the plugin uses are decoded: a page read also carries its comments, which are never decoded, and a person is kept only by display name.

// userRef is a person as a read answer gives one, {"id", "name", "slug"}, or as a listing gives one, a bare ID. Only the display name is kept.
type userRef struct {
	Name string
}

func (u *userRef) UnmarshalJSON(raw []byte) error {
	var obj struct {
		Name string `json:"name"`
	}
	if len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		u.Name = oneLine(obj.Name)
	}
	return nil
}

type tag struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Order int    `json:"order"`
}

// tagStrings gives tags as "name" or "name: value", in BookStack's order.
func tagStrings(tags []tag) []string {
	sorted := slices.Clone(tags)
	slices.SortStableFunc(sorted, func(a, b tag) int { return a.Order - b.Order })
	var out []string
	for _, t := range sorted {
		name := oneLine(t.Name)
		if name == "" {
			continue
		}
		if v := oneLine(t.Value); v != "" {
			name += ": " + v
		}
		out = append(out, name)
	}
	return out
}

// owned is what every entity read carries about who made and owns it.
type owned struct {
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
	CreatedBy userRef `json:"created_by"`
	UpdatedBy userRef `json:"updated_by"`
	OwnedBy   userRef `json:"owned_by"`
}

type entityRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

// listedEntity is an item of /api/shelves or /api/books.
type listedEntity struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type shelf struct {
	ID          int64       `json:"id"`
	Name        string      `json:"name"`
	Slug        string      `json:"slug"`
	Description string      `json:"description"`
	Tags        []tag       `json:"tags"`
	Books       []entityRef `json:"books"`
	owned
}

// contentItem is a chapter or page in a book's contents tree; a chapter holds its pages.
type contentItem struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"`
	Name     string `json:"name"`
	Slug     string `json:"slug"`
	Priority int64  `json:"priority"`
	Draft    bool   `json:"draft"`
	Template bool   `json:"template"`
	// ChapterID is the chapter the run found a page in, which the contents give by nesting.
	ChapterID int64         `json:"-"`
	Pages     []contentItem `json:"pages"`
}

type book struct {
	ID          int64         `json:"id"`
	Name        string        `json:"name"`
	Slug        string        `json:"slug"`
	Description string        `json:"description"`
	Tags        []tag         `json:"tags"`
	Contents    []contentItem `json:"contents"`
	owned
}

type chapter struct {
	ID          int64  `json:"id"`
	BookID      int64  `json:"book_id"`
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Description string `json:"description"`
	Priority    int64  `json:"priority"`
	Tags        []tag  `json:"tags"`
	owned
}

type page struct {
	ID        int64  `json:"id"`
	BookID    int64  `json:"book_id"`
	ChapterID int64  `json:"chapter_id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	Priority  int64  `json:"priority"`
	Draft     bool   `json:"draft"`
	Template  bool   `json:"template"`
	Editor    string `json:"editor"`
	// HTML is the page rendered as BookStack shows it, includes resolved and links absolute.
	HTML string `json:"html"`
	// RawHTML is the stored HTML, what the editor shows.
	RawHTML       string `json:"raw_html"`
	Markdown      string `json:"markdown"`
	RevisionCount int64  `json:"revision_count"`
	Tags          []tag  `json:"tags"`
	BookSlug      string `json:"book_slug"`
	owned
}

// listedPage is an item of /api/pages.
type listedPage struct {
	ID        int64  `json:"id"`
	BookID    int64  `json:"book_id"`
	ChapterID int64  `json:"chapter_id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	BookSlug  string `json:"book_slug"`
	Draft     bool   `json:"draft"`
	Template  bool   `json:"template"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type system struct {
	Version string `json:"version"`
	BaseURL string `json:"base_url"`
}

// searchHit is an item of /api/search/book/{id}.
type searchHit struct {
	ID     int64  `json:"id"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Slug   string `json:"slug"`
	BookID int64  `json:"book_id"`
	// ChapterID is there whenever the page is in a chapter, while Chapter is only there when the token's user can see it.
	ChapterID int64     `json:"chapter_id"`
	Draft     bool      `json:"draft"`
	Tags      []tag     `json:"tags"`
	Chapter   entityRef `json:"chapter"`
	Preview   struct {
		Content string `json:"content"`
	} `json:"preview_html"`
}

// timestamp normalises a BookStack time, such as 2026-12-21T10:21:19.000000Z, to RFC 3339 in UTC, or "".
func timestamp(s string) string {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
