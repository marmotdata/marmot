package atlan

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Glossaries become glossary terms in Marmot: each glossary a top-level term named after it, each category a term under its parent category or the glossary, named glossary.category with the path of its parents, and each term a term under its first category, or the glossary when it has none, named glossary.term. Atlan keeps term names unique within a glossary, so the name stays the same when a term moves between categories. A term's related terms (seeAlso) and synonyms become related terms, and the assets it is assigned to, from the term's assignedEntities and the assets' own meanings, become the assets it describes.

var glossaryAttributes = []string{
	"name", "qualifiedName", "shortDescription", "longDescription", "abbreviation", "usage", "certificateStatus",
	"anchor", "parentCategory", "categories", "seeAlso", "synonyms", "assignedEntities",
}

func (c *collector) searchType(ctx context.Context, typeName string) ([]entity, error) {
	q := map[string]any{"bool": map[string]any{"filter": []any{activeOnly, termQuery("__typeName.keyword", typeName)}}}
	found, err := c.client.search(ctx, q, glossaryAttributes)
	if err != nil {
		return nil, err
	}
	out := found[:0]
	for _, e := range found {
		if !e.deleted() && e.GUID != "" && e.str("name") != "" {
			out = append(out, e)
		}
	}
	return out, nil
}

// anchor returns the GUID of the glossary a category or term belongs to.
func anchor(e *entity) string {
	for _, r := range e.refs("anchor") {
		return r.GUID
	}
	return ""
}

func (c *collector) buildGlossary(ctx context.Context) error {
	glossaries, err := c.searchType(ctx, typeGlossary)
	if err != nil {
		return fmt.Errorf("searching glossaries: %w", err)
	}
	categories, err := c.searchType(ctx, typeCategory)
	if err != nil {
		return fmt.Errorf("searching glossary categories: %w", err)
	}
	terms, err := c.searchType(ctx, typeTerm)
	if err != nil {
		return fmt.Errorf("searching glossary terms: %w", err)
	}

	// meanings maps a term's GUID to the imported assets that name it among their meanings.
	meanings := map[string][]string{}
	for guid, e := range c.entities {
		id, ok := c.assetByGUID[guid]
		if !ok {
			continue
		}
		for _, m := range e.Meanings {
			meanings[m.TermGUID] = append(meanings[m.TermGUID], id)
		}
		for _, r := range e.refs("meanings") {
			meanings[r.GUID] = append(meanings[r.GUID], id)
		}
	}

	sort.Slice(glossaries, func(i, j int) bool { return glossaries[i].str("name") < glossaries[j].str("name") })
	for i := range glossaries {
		g := &glossaries[i]
		if len(c.cfg.Glossaries) > 0 && !slices.Contains(c.cfg.Glossaries, g.str("name")) {
			continue
		}
		var cats, ts []*entity
		for j := range categories {
			if anchor(&categories[j]) == g.GUID {
				cats = append(cats, &categories[j])
			}
		}
		for j := range terms {
			if anchor(&terms[j]) == g.GUID {
				ts = append(ts, &terms[j])
			}
		}
		c.glossary(g, cats, ts, meanings)
	}
	return nil
}

func (c *collector) glossary(g *entity, categories, terms []*entity, meanings map[string][]string) {
	root := g.str("name")
	c.terms = append(c.terms, pluginsdk.GlossaryTerm{
		Name:        root,
		Definition:  firstNonEmpty(g.str("shortDescription"), g.str("longDescription"), root),
		Description: longer(g.str("shortDescription"), g.str("longDescription")),
		Metadata:    map[string]any{"atlan": map[string]any{"guid": g.GUID, "qualified_name": g.str("qualifiedName")}},
	})

	byGUID := map[string]*entity{}
	for _, cat := range categories {
		byGUID[cat.GUID] = cat
	}
	catNames := map[string]string{}
	var catName func(guid string, depth int) string
	catName = func(guid string, depth int) string {
		if n, ok := catNames[guid]; ok {
			return n
		}
		cat, ok := byGUID[guid]
		if !ok || depth > 32 {
			return ""
		}
		parent := root
		for _, r := range cat.refs("parentCategory") {
			if p := catName(r.GUID, depth+1); p != "" {
				parent = p
			}
		}
		n := parent + "." + cat.str("name")
		catNames[guid] = n
		return n
	}
	sort.Slice(categories, func(i, j int) bool { return catName(categories[i].GUID, 0) < catName(categories[j].GUID, 0) })
	for _, cat := range categories {
		name := catName(cat.GUID, 0)
		if name == "" {
			continue
		}
		parent := root
		if i := strings.LastIndex(name, "."); i > 0 {
			parent = name[:i]
		}
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:        name,
			Definition:  firstNonEmpty(cat.str("shortDescription"), cat.str("longDescription"), cat.str("name")),
			Description: longer(cat.str("shortDescription"), cat.str("longDescription")),
			Parent:      parent,
			Metadata:    map[string]any{"atlan": map[string]any{"guid": cat.GUID, "qualified_name": cat.str("qualifiedName"), "glossary": root, "kind": "category"}},
		})
	}

	termNames := map[string]string{}
	for _, t := range terms {
		termNames[t.GUID] = root + "." + t.str("name")
	}
	sort.Slice(terms, func(i, j int) bool { return terms[i].str("name") < terms[j].str("name") })
	for _, t := range terms {
		name := termNames[t.GUID]
		parent := root
		var cats []string
		for _, r := range t.refs("categories") {
			if n := catName(r.GUID, 0); n != "" {
				cats = append(cats, n)
			}
		}
		if len(cats) > 0 {
			sort.Strings(cats)
			parent = cats[0]
		}

		var related, synonyms []string
		for _, r := range append(t.refs("seeAlso"), t.refs("synonyms")...) {
			if n, ok := termNames[r.GUID]; ok && n != name && !slices.Contains(related, n) {
				related = append(related, n)
			}
		}
		for _, r := range t.refs("synonyms") {
			if d := r.name(); d != "" && !slices.Contains(synonyms, d) {
				synonyms = append(synonyms, d)
			}
		}
		sort.Strings(related)
		sort.Strings(synonyms)

		assets := slices.Clone(meanings[t.GUID])
		for _, r := range t.refs("assignedEntities") {
			if m, ok := c.placeRef(r); ok {
				assets = append(assets, m)
			}
		}
		sort.Strings(assets)
		assets = slices.Compact(assets)

		metadata := map[string]any{"atlan": map[string]any{"guid": t.GUID, "qualified_name": t.str("qualifiedName"), "glossary": root}}
		for k, v := range map[string]string{"abbreviation": t.str("abbreviation"), "usage": t.str("usage"), "certificate_status": t.str("certificateStatus")} {
			if v != "" {
				metadata[k] = v
			}
		}
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:         name,
			Definition:   firstNonEmpty(t.str("shortDescription"), t.str("longDescription"), t.str("name")),
			Description:  longer(t.str("shortDescription"), t.str("longDescription")),
			Parent:       parent,
			Synonyms:     synonyms,
			Metadata:     metadata,
			RelatedTerms: related,
			AssetMRNs:    assets,
		})
	}
}

// longer returns the long description when it adds to the short one that serves as the definition.
func longer(short, long string) string {
	long, short = strings.TrimSpace(long), strings.TrimSpace(short)
	if short == "" || long == short {
		return ""
	}
	return long
}
