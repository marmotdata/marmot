package alation

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Glossaries become glossary terms in Marmot: each glossary a top-level term named after it, and each term a term under the first of its glossaries by name, named glossary.term. A term in no glossary Marmot can name is a top-level term named by its title. Two terms that would share a name keep it apart with their ID. A term's object set fields that name other terms make them related terms, and those that name tables, schemas, columns or documents, together with the objects whose own object set fields name the term, become the assets it describes.

func (c *collector) buildGlossary() {
	ids := make([]int, 0, len(c.glossaries))
	for id := range c.glossaries {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := c.glossaries[ids[i]].title, c.glossaries[ids[j]].title
		if a != b {
			return a < b
		}
		return ids[i] < ids[j]
	})
	used := map[string]bool{}
	for _, id := range ids {
		g := c.glossaries[id]
		if g.title == "" || used[g.title] {
			continue
		}
		used[g.title] = true
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:       g.title,
			Definition: firstNonEmpty(plainText(g.text, maxDescription), g.title),
			Metadata:   map[string]any{"alation": map[string]any{"id": id, "otype": "glossary_v3"}},
		})
	}

	terms := slices.Clone(c.termList)
	sort.Slice(terms, func(i, j int) bool { return terms[i].ID < terms[j].ID })
	names := map[int]string{}
	parents := map[int]string{}
	for _, t := range terms {
		title := oneLine(t.Title)
		if t.Deleted || title == "" {
			continue
		}
		var glossaries []string
		for _, gid := range t.GlossaryIDs {
			if g, ok := c.glossaries[gid]; ok && g.title != "" {
				glossaries = append(glossaries, g.title)
			}
		}
		sort.Strings(glossaries)
		name := title
		if len(glossaries) > 0 {
			parents[t.ID] = glossaries[0]
			name = glossaries[0] + "." + title
		}
		if used[name] {
			name += " (" + strconv.Itoa(t.ID) + ")"
		}
		used[name] = true
		names[t.ID] = name
	}

	for _, t := range terms {
		name, ok := names[t.ID]
		if !ok {
			continue
		}
		var related, assets []string
		for _, f := range t.CustomFields {
			objs, _ := f.objects()
			for _, o := range objs {
				if strings.EqualFold(o.OType, "glossary_term") {
					if n, ok := names[o.OID]; ok && n != name {
						related = append(related, n)
					}
					continue
				}
				if m, ok := c.objMRN[o.String()]; ok {
					assets = append(assets, m)
				}
			}
		}
		assets = append(assets, c.termLinks[t.ID]...)
		sort.Strings(related)
		sort.Strings(assets)

		flags, tags := c.trust(objectKey{OType: "glossary_term", OID: t.ID})
		meta := map[string]any{"alation": fields("id", t.ID, "otype", "glossary_term", "trust_flags", flags)}
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:         name,
			Definition:   firstNonEmpty(plainText(t.Description, maxDescription), oneLine(t.Title)),
			Parent:       parents[t.ID],
			Tags:         tags,
			Metadata:     meta,
			RelatedTerms: slices.Compact(related),
			AssetMRNs:    slices.Compact(assets),
		})
	}
}
