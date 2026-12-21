package gitbook

import (
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// GitBook stores a page as a JSON document: a tree of blocks, inlines and text leaves, described in the API's JSONDocument, DocumentBlock* and DocumentInline* schemas. markdown turns it into Markdown for documentation and the read tool, and collects the pages it links to, which GitBook records as content references rather than URLs.

// node is any element of a GitBook document. Only the fields the conversion reads are decoded.
type node struct {
	Object    string    `json:"object"`
	Type      string    `json:"type"`
	Data      nodeData  `json:"data"`
	Nodes     []node    `json:"nodes"`
	Leaves    []leaf    `json:"leaves"`
	Fragments []node    `json:"fragments"`
	Fragment  string    `json:"fragment"`
	Marks     []docMark `json:"marks"`
}

type leaf struct {
	Text  string    `json:"text"`
	Marks []docMark `json:"marks"`
}

type docMark struct {
	Type string `json:"type"`
}

// contentRef is GitBook's reference to something: a URL, a page, an anchor, a space, a file or a user. A user reference is never rendered.
type contentRef struct {
	Kind   string `json:"kind"`
	URL    string `json:"url"`
	Page   string `json:"page"`
	Space  string `json:"space"`
	Anchor string `json:"anchor"`
}

type nodeData struct {
	Ref     *contentRef `json:"ref"`
	Syntax  string      `json:"syntax"`
	Start   *int        `json:"start"`
	Checked *bool       `json:"checked"`
	Style   string      `json:"style"`
	Code    string      `json:"code"`
	Title   string      `json:"title"`
	Alt     string      `json:"alt"`
	Formula string      `json:"formula"`
	Label   string      `json:"label"`
	// A table's columns, cells and rows.
	View       *tableView                 `json:"view"`
	Definition map[string]tableDefinition `json:"definition"`
	Records    map[string]tableRecord     `json:"records"`
}

type tableView struct {
	Columns []string `json:"columns"`
}

type tableDefinition struct {
	Title string `json:"title"`
	Type  string `json:"type"`
}

type tableRecord struct {
	OrderIndex string                     `json:"orderIndex"`
	Values     map[string]json.RawMessage `json:"values"`
}

// pageLink is a page a document links to. Space is empty for a page in the same space.
type pageLink struct {
	Space string
	Page  string
}

// converter renders one document. page names a linked page and gives its link target; it returns false for a page it does not know.
type converter struct {
	page  func(pageLink) (title, href string, ok bool)
	links []pageLink
	seen  map[pageLink]bool
	// fragments holds the current table's fragments by ID, for its text cells.
	fragments map[string]node
}

// markdown converts a GitBook JSON document to Markdown and returns the pages it links to, in order and once each.
func markdown(doc *node, page func(pageLink) (string, string, bool)) (string, []pageLink) {
	if doc == nil {
		return "", nil
	}
	c := &converter{page: page, seen: map[pageLink]bool{}}
	if c.page == nil {
		c.page = func(pageLink) (string, string, bool) { return "", "", false }
	}
	text := c.blocks(doc.Nodes)
	return strings.TrimSpace(text) + "\n", c.links
}

func (c *converter) link(ref *contentRef) {
	if ref == nil {
		return
	}
	var l pageLink
	switch ref.Kind {
	case "page":
		l = pageLink{Space: ref.Space, Page: ref.Page}
	case "anchor":
		if ref.Page == "" {
			return
		}
		l = pageLink{Space: ref.Space, Page: ref.Page}
	default:
		return
	}
	if l.Page == "" || c.seen[l] {
		return
	}
	c.seen[l] = true
	c.links = append(c.links, l)
}

// href is where a reference points, or "" for one with no address a reader could follow.
func (c *converter) href(ref *contentRef) string {
	if ref == nil {
		return ""
	}
	switch ref.Kind {
	case "url":
		return safeURL(ref.URL)
	case "page":
		_, h, _ := c.page(pageLink{Space: ref.Space, Page: ref.Page})
		return h
	case "anchor":
		if ref.Page == "" {
			return "#" + ref.Anchor
		}
		_, h, _ := c.page(pageLink{Space: ref.Space, Page: ref.Page})
		if h == "" {
			return ""
		}
		return h + "#" + ref.Anchor
	}
	return ""
}

// safeURL keeps an http, https or mailto link, and drops any other scheme such as javascript:.
func safeURL(u string) string {
	u = strings.TrimSpace(u)
	lower := strings.ToLower(u)
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(u, "/") || strings.HasPrefix(u, "#") {
		return strings.ReplaceAll(strings.ReplaceAll(u, "(", "%28"), ")", "%29")
	}
	return ""
}

func (c *converter) blocks(nodes []node) string {
	var parts []string
	for i := range nodes {
		if s := strings.TrimRight(c.block(&nodes[i]), "\n"); strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (c *converter) block(n *node) string {
	switch n.Type {
	case "paragraph":
		return c.inlines(n.Nodes)
	case "heading-1", "heading-2", "heading-3", "heading-4":
		level, _ := strconv.Atoi(strings.TrimPrefix(n.Type, "heading-"))
		return strings.Repeat("#", level) + " " + oneLine(c.inlines(n.Nodes))
	case "list-ordered", "list-unordered", "list-tasks":
		return c.list(n)
	case "code":
		var lines []string
		for _, line := range n.Nodes {
			lines = append(lines, c.inlines(line.Nodes))
		}
		fence := "```"
		body := strings.Join(lines, "\n")
		for strings.Contains(body, fence) {
			fence += "`"
		}
		return fence + oneLine(n.Data.Syntax) + "\n" + body + "\n" + fence
	case "blockquote":
		return quote(c.blocks(n.Nodes))
	case "hint":
		label := map[string]string{"info": "Info", "warning": "Warning", "danger": "Danger", "success": "Success"}[n.Data.Style]
		body := c.blocks(n.Nodes)
		if label != "" {
			body = "**" + label + ":** " + body
		}
		return quote(body)
	case "divider":
		return "---"
	case "math":
		return "$$\n" + n.Data.Formula + "\n$$"
	case "images":
		var out []string
		for _, img := range n.Nodes {
			if s := c.image(img.Data); s != "" {
				out = append(out, s)
			}
		}
		return strings.Join(out, "\n\n")
	case "image":
		return c.image(n.Data)
	case "content-ref":
		c.link(n.Data.Ref)
		return c.refLink(n.Data.Ref, "")
	case "expandable":
		var title, body string
		for _, f := range n.Fragments {
			switch f.Fragment {
			case "expandable-title":
				title = oneLine(c.blocks(f.Nodes))
			default:
				body = c.blocks(f.Nodes)
			}
		}
		return strings.TrimSpace("**" + title + "**\n\n" + body)
	case "tabs":
		var out []string
		for _, item := range n.Nodes {
			out = append(out, strings.TrimSpace("**"+oneLine(item.Data.Title)+"**\n\n"+c.blocks(item.Nodes)))
		}
		return strings.Join(out, "\n\n")
	case "table":
		return c.table(n)
	}
	// Any other block, such as a stepper, columns or an embed, keeps the text inside it.
	var out []string
	if s := c.blocks(n.Nodes); s != "" {
		out = append(out, s)
	}
	for _, f := range n.Fragments {
		if s := c.blocks(f.Nodes); s != "" {
			out = append(out, s)
		}
	}
	if n.Data.Ref != nil {
		c.link(n.Data.Ref)
		if s := c.refLink(n.Data.Ref, ""); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n\n")
}

func quote(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	return strings.Join(lines, "\n")
}

func (c *converter) list(n *node) string {
	start := 1
	if n.Data.Start != nil {
		start = *n.Data.Start
	}
	var items []string
	for i, item := range n.Nodes {
		marker := "- "
		switch n.Type {
		case "list-ordered":
			marker = strconv.Itoa(start+i) + ". "
		case "list-tasks":
			marker = "- [ ] "
			if item.Data.Checked != nil && *item.Data.Checked {
				marker = "- [x] "
			}
		}
		body := c.blocks(item.Nodes)
		indent := strings.Repeat(" ", len(marker))
		lines := strings.Split(body, "\n")
		for j := range lines {
			if j == 0 {
				lines[j] = marker + lines[j]
			} else if lines[j] != "" {
				lines[j] = indent + lines[j]
			}
		}
		items = append(items, strings.Join(lines, "\n"))
	}
	return strings.Join(items, "\n")
}

func (c *converter) image(d nodeData) string {
	if d.Ref == nil || d.Ref.Kind != "url" {
		if alt := oneLine(d.Alt); alt != "" {
			return "_" + alt + "_"
		}
		return ""
	}
	u := safeURL(d.Ref.URL)
	if u == "" {
		return ""
	}
	return "![" + oneLine(d.Alt) + "](" + u + ")"
}

// refLink renders a reference as a Markdown link, with text when it has none of its own.
func (c *converter) refLink(ref *contentRef, text string) string {
	if ref == nil || ref.Kind == "user" {
		return ""
	}
	h := c.href(ref)
	if text == "" {
		switch ref.Kind {
		case "page", "anchor":
			text, _, _ = c.page(pageLink{Space: ref.Space, Page: ref.Page})
		case "url":
			text = h
		}
	}
	text = oneLine(text)
	switch {
	case text == "":
		return ""
	case h == "":
		return text
	}
	return "[" + text + "](" + h + ")"
}

func (c *converter) inlines(nodes []node) string {
	var b strings.Builder
	for i := range nodes {
		b.WriteString(c.inline(&nodes[i]))
	}
	return b.String()
}

func (c *converter) inline(n *node) string {
	if n.Object == "text" {
		var b strings.Builder
		for _, l := range n.Leaves {
			b.WriteString(marked(l.Text, l.Marks))
		}
		return b.String()
	}
	switch n.Type {
	case "link":
		c.link(n.Data.Ref)
		return c.refLink(n.Data.Ref, c.inlines(n.Nodes))
	case "mention":
		// A mention of a person is left out: people appear in the catalog by display name only, and only on an organization when asked for.
		c.link(n.Data.Ref)
		return c.refLink(n.Data.Ref, "")
	case "emoji":
		if r, err := strconv.ParseInt(n.Data.Code, 16, 32); err == nil && r > 0 && r <= 0x10FFFF {
			return string(rune(r))
		}
		return ""
	case "inline-math":
		return "$" + n.Data.Formula + "$"
	case "inline-image":
		return c.image(n.Data)
	case "button":
		c.link(n.Data.Ref)
		return c.refLink(n.Data.Ref, n.Data.Label)
	}
	return c.inlines(n.Nodes)
}

// marked wraps text in the Markdown for its marks, keeping surrounding spaces outside the markup.
func marked(text string, marks []docMark) string {
	if strings.TrimSpace(text) == "" || len(marks) == 0 {
		return text
	}
	lead := text[:len(text)-len(strings.TrimLeft(text, " "))]
	trail := text[len(strings.TrimRight(text, " ")):]
	core := strings.TrimSpace(text)
	for _, m := range marks {
		switch m.Type {
		case "code":
			core = "`" + core + "`"
		case "bold":
			core = "**" + core + "**"
		case "italic":
			core = "_" + core + "_"
		case "strikethrough":
			core = "~~" + core + "~~"
		}
	}
	return lead + core + trail
}

// table renders a GitBook table as a Markdown table. Cells naming people are left blank.
func (c *converter) table(n *node) string {
	d := n.Data
	c.fragments = map[string]node{}
	for _, f := range n.Fragments {
		c.fragments[f.Fragment] = f
	}
	defer func() { c.fragments = nil }()
	var columns []string
	if d.View != nil && len(d.View.Columns) > 0 {
		columns = d.View.Columns
	} else {
		for id := range d.Definition {
			columns = append(columns, id)
		}
		sort.Strings(columns)
	}
	if len(columns) == 0 {
		return ""
	}
	ids := make([]string, 0, len(d.Records))
	for id := range d.Records {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := d.Records[ids[i]].OrderIndex, d.Records[ids[j]].OrderIndex
		if a != b {
			return a < b
		}
		return ids[i] < ids[j]
	})
	row := func(cells []string) string {
		for i, s := range cells {
			cells[i] = strings.ReplaceAll(oneLine(s), "|", `\|`)
		}
		return "| " + strings.Join(cells, " | ") + " |"
	}
	header := make([]string, len(columns))
	rule := make([]string, len(columns))
	for i, col := range columns {
		header[i] = d.Definition[col].Title
		rule[i] = "---"
	}
	lines := []string{row(header), "| " + strings.Join(rule, " | ") + " |"}
	for _, id := range ids {
		rec := d.Records[id]
		cells := make([]string, len(columns))
		for i, col := range columns {
			cells[i] = c.cell(d.Definition[col].Type, rec.Values[col])
		}
		lines = append(lines, row(cells))
	}
	return strings.Join(lines, "\n")
}

func (c *converter) cell(kind string, raw json.RawMessage) string {
	if len(raw) == 0 || kind == "users" || kind == "files" || kind == "image" {
		return ""
	}
	switch kind {
	case "text":
		var id string
		if json.Unmarshal(raw, &id) == nil {
			if f, ok := c.fragments[id]; ok {
				return c.blocks(f.Nodes)
			}
		}
		return ""
	case "content-ref":
		var ref contentRef
		if json.Unmarshal(raw, &ref) == nil {
			c.link(&ref)
			return c.refLink(&ref, "")
		}
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case []any:
		var parts []string
		for _, p := range x {
			if s, ok := p.(string); ok {
				parts = append(parts, s)
			}
		}
		slices.Sort(parts)
		return strings.Join(parts, ", ")
	}
	return ""
}
