package glossaryfile

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// CSV dialects, as source_format records them.
const (
	dialectPlain        = "csv"
	dialectOpenMetadata = "openmetadata-csv"
	dialectDataHub      = "datahub-csv"
)

// Columns, by their normalised header, that only an OpenMetadata glossary export has.
var openMetadataOnly = []string{"displayname", "glossarystatus", "reviewers", "references", "iconurl", "extension"}

// Columns, by their normalised header, that only DataHub's CSV download of search results has.
var dataHubOnly = []string{"userowners", "groupowners", "entityurl", "userowneremails", "groupowneremails"}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// rowError is a malformed row, reported with its line.
type rowError struct {
	file string
	line int
	err  error
}

func (e *rowError) Error() string { return fmt.Sprintf("%s line %d: %v", e.file, e.line, e.err) }

func (e *rowError) Unwrap() error { return e.err }

// header maps normalised header names to their column.
type header map[string]int

// normalise makes "Related Terms", "related_terms" and "relatedTerms*" the same header.
func normalise(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimSuffix(h, "*")
	return strings.NewReplacer(" ", "", "_", "", "-", "").Replace(h)
}

func (h header) has(names ...string) bool {
	for _, n := range names {
		if _, ok := h[n]; ok {
			return true
		}
	}
	return false
}

// get returns the trimmed value of the first of names that the header holds.
func (h header) get(rec []string, names ...string) string {
	for _, n := range names {
		if i, ok := h[n]; ok && i < len(rec) {
			return strings.TrimSpace(rec[i])
		}
	}
	return ""
}

// dialect turns the rows of one CSV file into terms.
type dialect interface {
	// row reads one row, returning nil for a row that holds no term.
	row(rec []string, line int) (*term, error)
	// finish returns the file's terms once every row is read.
	finish() ([]*term, error)
}

func parseCSV(f sourceFile, cfg *Config) ([]*term, error) {
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(f.data, utf8BOM)))
	r.Comma = f.delimiter
	if r.Comma == 0 {
		r.Comma = ','
	}
	r.FieldsPerRecord = 0
	first, err := r.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s is empty", f.name)
		}
		return nil, fmt.Errorf("%s: reading the header: %w", f.name, err)
	}
	h := header{}
	for i, name := range first {
		if n := normalise(name); n != "" {
			if _, dup := h[n]; !dup {
				h[n] = i
			}
		}
	}
	d, err := newDialect(f, cfg, h)
	if err != nil {
		return nil, err
	}

	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		line, _ := r.FieldPos(0)
		if err != nil {
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				line, err = pe.Line, pe.Err
			}
			if err := skipOrFail(cfg, &rowError{file: f.name, line: line, err: err}); err != nil {
				return nil, err
			}
			continue
		}
		if blank(rec) {
			continue
		}
		if _, err := d.row(rec, line); err != nil {
			if err := skipOrFail(cfg, &rowError{file: f.name, line: line, err: err}); err != nil {
				return nil, err
			}
		}
	}
	return d.finish()
}

// skipOrFail fails the run with a malformed row, or with lenient set logs it and goes on.
func skipOrFail(cfg *Config, err error) error {
	if !cfg.Lenient {
		return err
	}
	log.Warn().Err(err).Msg("Skipped a malformed glossary row")
	return nil
}

func blank(rec []string) bool {
	for _, v := range rec {
		if strings.TrimSpace(v) != "" {
			return false
		}
	}
	return true
}

func newDialect(f sourceFile, cfg *Config, h header) (dialect, error) {
	if cfg.Columns.any() {
		return newPlain(f, cfg, h, cfg.Columns)
	}
	switch {
	case h.has("urn") && h.has(dataHubOnly...):
		if !h.has("name") {
			return nil, fmt.Errorf("%s: a DataHub export needs a name column", f.name)
		}
		return &dataHubCSV{file: f.name, h: h}, nil
	case h.has("name") && h.has(openMetadataOnly...):
		return &openMetadataCSV{file: f.name, cfg: cfg, h: h}, nil
	}
	return newPlain(f, cfg, h, nil)
}

// splitList splits a cell that holds a list.
func splitList(cell, sep string) []string {
	if strings.TrimSpace(cell) == "" {
		return nil
	}
	return unique(strings.Split(cell, sep))
}

// plainCSV reads the documented column set, or the headers the config names instead.
type plainCSV struct {
	file  string
	sep   string
	h     header
	cols  map[string][]string
	terms []*term
}

func newPlain(f sourceFile, cfg *Config, h header, cc *ColumnConfig) (*plainCSV, error) {
	cols := map[string][]string{
		"name":         {"name", "term", "termname"},
		"definition":   {"definition", "description"},
		"description":  {},
		"parent":       {"parent", "parentterm", "broader"},
		"synonyms":     {"synonyms", "synonym", "altlabels"},
		"relatedterms": {"relatedterms", "related"},
		"tags":         {"tags"},
		"owners":       {"owners", "owner"},
		"assets":       {"assets", "asset", "linkedassets"},
	}
	if h.has("definition") && h.has("description") {
		cols["description"] = []string{"description"}
	}
	if cc.any() {
		for field, header := range map[string]string{
			"name": cc.Name, "definition": cc.Definition, "description": cc.Description, "parent": cc.Parent,
			"synonyms": cc.Synonyms, "relatedterms": cc.RelatedTerms, "tags": cc.Tags, "owners": cc.Owners, "assets": cc.Assets,
		} {
			cols[field] = nil
			if header == "" {
				continue
			}
			n := normalise(header)
			if !h.has(n) {
				return nil, fmt.Errorf("%s has no %q column, which columns.%s names", f.name, header, columnKey(field))
			}
			cols[field] = []string{n}
		}
	}
	if !h.has(cols["name"]...) {
		return nil, fmt.Errorf("%s has no name column; name the header of each term's name with columns.name", f.name)
	}
	return &plainCSV{file: f.name, sep: cfg.ListSeparator, h: h, cols: cols}, nil
}

func columnKey(field string) string {
	if field == "relatedterms" {
		return "related_terms"
	}
	return field
}

func (p *plainCSV) get(rec []string, field string) string { return p.h.get(rec, p.cols[field]...) }

func (p *plainCSV) row(rec []string, line int) (*term, error) {
	name := p.get(rec, "name")
	if name == "" {
		return nil, fmt.Errorf("the term has no name")
	}
	t := &term{
		name:        name,
		definition:  p.get(rec, "definition"),
		description: p.get(rec, "description"),
		parent:      p.get(rec, "parent"),
		synonyms:    splitList(p.get(rec, "synonyms"), p.sep),
		related:     splitList(p.get(rec, "relatedterms"), p.sep),
		tags:        splitList(p.get(rec, "tags"), p.sep),
		owners:      splitList(p.get(rec, "owners"), p.sep),
		origin:      fmt.Sprintf("%s line %d", p.file, line),
		meta:        map[string]any{metaSourcePath: p.file, metaSourceFormat: dialectPlain},
	}
	if t.parent == t.name {
		return nil, fmt.Errorf("term %q names itself as its parent", name)
	}
	for _, a := range splitList(p.get(rec, "assets"), p.sep) {
		ref, err := assetRef(a)
		if err != nil {
			return nil, err
		}
		t.assets = append(t.assets, ref)
	}
	p.terms = append(p.terms, t)
	return t, nil
}

func (p *plainCSV) finish() ([]*term, error) { return p.terms, nil }

// assetRef is an asset a term applies to: an MRN in its canonical form, or a qualified name as written.
func assetRef(v string) (string, error) {
	if strings.HasPrefix(strings.ToLower(v), "mrn://") {
		canonical, err := mrn.Canonical(v)
		if err != nil {
			return "", fmt.Errorf("asset %q is not a valid MRN: %w", v, err)
		}
		return canonical, nil
	}
	return v, nil
}

// openMetadataCSV reads an OpenMetadata glossary export, documented in glossaryCsvDocumentation.json. Terms are
// named by their OpenMetadata fully qualified name, glossary first, as the openmetadata plugin names them, and the
// glossary itself becomes the term at the top. The export does not name its glossary, so it comes from the parent
// column, from the glossary setting, or from the file name.
type openMetadataCSV struct {
	file string
	cfg  *Config
	h    header
	rows []omRow
}

type omRow struct {
	line int
	t    *term
	// name is the term's own name, and parent the fully qualified name of its parent.
	name, parent string
}

// openMetadataRelations are the relation types an OpenMetadata relatedTerms entry may start with.
var openMetadataRelations = map[string]bool{
	"relatedto": true, "synonym": true, "broader": true, "narrower": true, "antonym": true, "partof": true, "haspart": true,
}

func (o *openMetadataCSV) row(rec []string, line int) (*term, error) {
	g := func(names ...string) string { return o.h.get(rec, names...) }
	name := g("name")
	if name == "" {
		return nil, fmt.Errorf("the term has no name")
	}
	if strings.Contains(name, `"`) {
		return nil, fmt.Errorf("term name %q holds a double quote, which OpenMetadata does not allow", name)
	}
	t := &term{
		definition: g("description"),
		synonyms:   splitList(g("synonyms"), ";"),
		tags:       splitList(g("tags"), ";"),
		origin:     fmt.Sprintf("%s line %d", o.file, line),
		meta:       map[string]any{metaSourcePath: o.file, metaSourceFormat: dialectOpenMetadata},
	}
	for _, r := range splitList(g("relatedterms"), ";") {
		if kind, fqn, ok := strings.Cut(r, ":"); ok && openMetadataRelations[strings.ToLower(kind)] {
			r = strings.TrimSpace(fqn)
		}
		t.related = append(t.related, r)
	}
	owners, err := openMetadataOwners(g("owner", "owners"))
	if err != nil {
		return nil, err
	}
	t.owners = owners
	refs, err := openMetadataReferences(g("references"))
	if err != nil {
		return nil, err
	}
	if len(refs) > 0 {
		t.meta["references"] = refs
	}
	putString(t.meta, "display_name", g("displayname"))
	putString(t.meta, "status", g("glossarystatus"))
	putList(t.meta, "reviewers", splitList(g("reviewers"), ";"))
	putList(t.meta, "domains", splitList(g("domains"), ";"))
	o.rows = append(o.rows, omRow{line: line, t: t, name: name, parent: g("parent")})
	return t, nil
}

// openMetadataOwners reads the owner column: "user;john;team;marketing" as the export writes it, or "user:john".
func openMetadataOwners(cell string) ([]string, error) {
	parts := splitListKeepOrder(cell, ";")
	var out []string
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		kind := strings.ToLower(p)
		if (kind == "user" || kind == "team") && i+1 < len(parts) {
			out = append(out, kind+":"+parts[i+1])
			i++
			continue
		}
		if k, v, ok := strings.Cut(p, ":"); ok && (strings.EqualFold(k, "user") || strings.EqualFold(k, "team")) && strings.TrimSpace(v) != "" {
			out = append(out, strings.ToLower(k)+":"+strings.TrimSpace(v))
			continue
		}
		return nil, fmt.Errorf("owner %q needs a user or team prefix", p)
	}
	return out, nil
}

// openMetadataReferences reads the references column, "name;URL;name;URL".
func openMetadataReferences(cell string) ([]any, error) {
	parts := splitListKeepOrder(cell, ";")
	if len(parts)%2 != 0 {
		return nil, fmt.Errorf("references must be name;URL pairs")
	}
	var out []any
	for i := 0; i < len(parts); i += 2 {
		out = append(out, map[string]any{"name": parts[i], "url": parts[i+1]})
	}
	return out, nil
}

// splitListKeepOrder splits a cell without dropping repeats, for cells whose values come in pairs.
func splitListKeepOrder(cell, sep string) []string {
	var out []string
	for _, p := range strings.Split(cell, sep) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (o *openMetadataCSV) finish() ([]*term, error) {
	glossaryFQN := ""
	for _, r := range o.rows {
		if r.parent == "" {
			continue
		}
		first := firstSegment(r.parent)
		if glossaryFQN == "" {
			glossaryFQN = first
		} else if first != glossaryFQN {
			return nil, &rowError{file: o.file, line: r.line, err: fmt.Errorf("parent %q is in glossary %s, but earlier rows are in %s", r.parent, first, glossaryFQN)}
		}
	}
	if o.cfg.Glossary != "" {
		configured := quoteName(o.cfg.Glossary)
		if glossaryFQN != "" && glossaryFQN != configured {
			return nil, fmt.Errorf("%s: glossary is set to %q, but the parent column names glossary %s", o.file, o.cfg.Glossary, glossaryFQN)
		}
		glossaryFQN = configured
	}
	if glossaryFQN == "" {
		base := path.Base(o.file)
		glossaryFQN = quoteName(strings.TrimSuffix(base, path.Ext(base)))
	}

	out := []*term{rootTerm(glossaryFQN, o.file, dialectOpenMetadata)}
	for _, r := range o.rows {
		parent := r.parent
		if parent == "" {
			parent = glossaryFQN
		}
		r.t.name = parent + "." + quoteName(r.name)
		r.t.parent = parent
		out = append(out, r.t)
	}
	return out, nil
}

// quoteName is how OpenMetadata writes a name inside a fully qualified name: in double quotes when it holds a dot.
func quoteName(name string) string {
	if strings.Contains(name, ".") && !(strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`)) {
		return `"` + name + `"`
	}
	return name
}

// firstSegment is the first name of a fully qualified name, quotes kept.
func firstSegment(fqn string) string {
	if strings.HasPrefix(fqn, `"`) {
		if end := strings.Index(fqn[1:], `"`); end >= 0 {
			return fqn[:end+2]
		}
		return fqn
	}
	if i := strings.Index(fqn, "."); i >= 0 {
		return fqn[:i]
	}
	return fqn
}

// dataHubCSV reads the CSV DataHub downloads from a search of glossary terms. It has no column for a term's place
// in the hierarchy, so its terms land at the top, under the glossary setting when one is given. Rows for entities
// other than glossary terms and term groups are skipped.
type dataHubCSV struct {
	file  string
	h     header
	terms []*term
}

func (d *dataHubCSV) row(rec []string, line int) (*term, error) {
	g := func(names ...string) string { return d.h.get(rec, names...) }
	if kind := normalise(g("type")); kind != "" && kind != "glossaryterm" && kind != "glossarynode" {
		return nil, nil
	}
	name := g("name")
	if name == "" {
		return nil, fmt.Errorf("the term has no name")
	}
	t := &term{
		name:       name,
		definition: g("description"),
		tags:       splitList(g("tags"), ","),
		origin:     fmt.Sprintf("%s line %d", d.file, line),
		meta:       map[string]any{metaSourcePath: d.file, metaSourceFormat: dialectDataHub},
	}
	for _, u := range splitList(g("userowners"), ",") {
		t.owners = append(t.owners, "user:"+u)
	}
	for _, grp := range splitList(g("groupowners"), ",") {
		t.owners = append(t.owners, "group:"+grp)
	}
	putString(t.meta, "domain", g("domain"))
	dh := map[string]any{}
	putString(dh, "urn", g("urn"))
	putString(dh, "url", g("entityurl"))
	if len(dh) > 0 {
		t.meta["datahub"] = dh
	}
	d.terms = append(d.terms, t)
	return t, nil
}

func (d *dataHubCSV) finish() ([]*term, error) { return d.terms, nil }
