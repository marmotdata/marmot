package atlas

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Glossaries become glossary terms in Marmot: each glossary a top-level term named after it, each category a term under its parent category or the glossary, named glossary.category with the path of its parents, and each term a term under its first category, or the glossary when it has none, named glossary.term. Atlas keeps term names unique within a glossary, so the name stays the same when a term moves between categories. A term's seeAlso and synonym terms become related terms, and the entities it is assigned to, from the term's assignedEntities and the entities' own meanings, become the assets it describes.

func (c *collector) buildGlossary(ctx context.Context) error {
	glossaries, err := c.client.glossaries(ctx)
	if err != nil {
		return fmt.Errorf("listing glossaries: %w", err)
	}
	sort.Slice(glossaries, func(i, j int) bool { return glossaries[i].Name < glossaries[j].Name })

	// meanings maps a term's GUID to the imported assets whose meanings name it.
	meanings := map[string][]string{}
	for guid, id := range c.assetByGUID {
		e := c.entities[guid]
		if e == nil {
			continue
		}
		for _, m := range e.Meanings {
			meanings[m.TermGUID] = append(meanings[m.TermGUID], id)
		}
		for _, r := range e.refs("meanings") {
			meanings[r.GUID] = append(meanings[r.GUID], id)
		}
	}

	for _, g := range glossaries {
		if len(c.cfg.Glossaries) > 0 && !slices.Contains(c.cfg.Glossaries, g.Name) {
			continue
		}
		if err := c.glossary(ctx, g, meanings); err != nil {
			return err
		}
	}
	return nil
}

func (c *collector) glossary(ctx context.Context, g glossary, meanings map[string][]string) error {
	root := strings.TrimSpace(g.Name)
	if root == "" {
		return nil
	}
	categories, err := c.client.categories(ctx, g.GUID)
	if err != nil {
		return fmt.Errorf("listing categories of glossary %s: %w", g.Name, err)
	}
	terms, err := c.client.terms(ctx, g.GUID)
	if err != nil {
		return fmt.Errorf("listing terms of glossary %s: %w", g.Name, err)
	}

	c.terms = append(c.terms, pluginsdk.GlossaryTerm{
		Name:        root,
		Definition:  firstNonEmpty(g.ShortDescription, g.LongDescription, root),
		Description: longer(g.ShortDescription, g.LongDescription),
		Metadata:    map[string]any{"atlas": map[string]any{"guid": g.GUID, "qualified_name": g.QualifiedName}},
	})

	byGUID := map[string]glossaryCategory{}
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
		if cat.ParentCategory != nil && cat.ParentCategory.CategoryGUID != "" {
			if p := catName(cat.ParentCategory.CategoryGUID, depth+1); p != "" {
				parent = p
			}
		}
		n := parent + "." + cat.Name
		catNames[guid] = n
		return n
	}
	sort.Slice(categories, func(i, j int) bool { return catName(categories[i].GUID, 0) < catName(categories[j].GUID, 0) })
	for _, cat := range categories {
		name := catName(cat.GUID, 0)
		if name == "" || cat.Name == "" {
			continue
		}
		parent := root
		if i := strings.LastIndex(name, "."); i > 0 {
			parent = name[:i]
		}
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:        name,
			Definition:  firstNonEmpty(cat.ShortDescription, cat.LongDescription, cat.Name),
			Description: longer(cat.ShortDescription, cat.LongDescription),
			Parent:      parent,
			Metadata:    map[string]any{"atlas": map[string]any{"guid": cat.GUID, "qualified_name": cat.QualifiedName, "glossary": root, "kind": "category"}},
		})
	}

	termNames := map[string]string{}
	for _, t := range terms {
		if t.Name != "" {
			termNames[t.GUID] = root + "." + t.Name
		}
	}
	sort.Slice(terms, func(i, j int) bool { return terms[i].Name < terms[j].Name })
	for _, t := range terms {
		name, ok := termNames[t.GUID]
		if !ok {
			continue
		}
		parent := root
		var cats []string
		for _, ct := range t.Categories {
			if n := catName(ct.CategoryGUID, 0); n != "" {
				cats = append(cats, n)
			}
		}
		if len(cats) > 0 {
			sort.Strings(cats)
			parent = cats[0]
		}

		var related, synonyms []string
		for _, r := range append(append([]relatedTerm{}, t.SeeAlso...), t.Synonyms...) {
			if n, ok := termNames[r.TermGUID]; ok && n != name && !slices.Contains(related, n) {
				related = append(related, n)
			}
		}
		for _, s := range t.Synonyms {
			if d := strings.TrimSpace(s.DisplayText); d != "" && !slices.Contains(synonyms, d) {
				synonyms = append(synonyms, d)
			}
		}

		assets := append([]string{}, meanings[t.GUID]...)
		for _, r := range t.AssignedEntities {
			if m, ok := c.placeRef(r); ok {
				assets = append(assets, m)
			}
		}
		sort.Strings(assets)
		assets = slices.Compact(assets)

		metadata := map[string]any{"atlas": map[string]any{"guid": t.GUID, "qualified_name": t.QualifiedName, "glossary": root}}
		for k, v := range map[string]string{"abbreviation": t.Abbreviation, "usage": t.Usage, "status": t.Status} {
			if v = strings.TrimSpace(v); v != "" {
				metadata[k] = v
			}
		}
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:         name,
			Definition:   firstNonEmpty(t.ShortDescription, t.LongDescription, t.Name),
			Description:  longer(t.ShortDescription, t.LongDescription),
			Parent:       parent,
			Synonyms:     synonyms,
			Metadata:     metadata,
			RelatedTerms: related,
			AssetMRNs:    assets,
		})
	}
	return nil
}

// longer returns the long description when it adds to the short one that serves as the definition.
func longer(short, long string) string {
	long, short = strings.TrimSpace(long), strings.TrimSpace(short)
	if short == "" || long == short {
		return ""
	}
	return long
}
