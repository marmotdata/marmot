package dataplex

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"cloud.google.com/go/dataplex/apiv1/dataplexpb"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Business glossaries become glossary terms in Marmot: each glossary a top-level term named after it, each category a term under its parent category or the glossary, named glossary.category with the path of its parents, and each term a term under its category, or the glossary when it has none, named glossary.term. Dataplex keeps a term's links in entry links that name the term's entry, in the @dataplex entry group, as their target: a definition link's source is the asset the term describes, possibly one of its columns, and a related or synonym link's source is another term.

// Entry link types Dataplex defines for glossary terms.
const (
	linkDefinition = "projects/dataplex-types/locations/global/entryLinkTypes/definition"
	linkRelated    = "projects/dataplex-types/locations/global/entryLinkTypes/related"
	linkSynonym    = "projects/dataplex-types/locations/global/entryLinkTypes/synonym"
)

func (c *collector) buildGlossaries(ctx context.Context, project, location string) error {
	parent := fmt.Sprintf("projects/%s/locations/%s", project, location)
	glossaries, err := c.client.listGlossaries(ctx, parent)
	if err != nil {
		return fmt.Errorf("listing glossaries in %s: %w", parent, err)
	}
	sort.Slice(glossaries, func(i, j int) bool { return glossaries[i].GetName() < glossaries[j].GetName() })
	for _, g := range glossaries {
		if len(c.cfg.Glossaries) > 0 && !slices.Contains(c.cfg.Glossaries, lastSegment(g.GetName())) {
			continue
		}
		if err := c.glossary(ctx, g); err != nil {
			return err
		}
	}
	return nil
}

func (c *collector) glossary(ctx context.Context, g *dataplexpb.Glossary) error {
	root := firstNonEmpty(g.GetDisplayName(), lastSegment(g.GetName()))
	categories, err := c.client.listCategories(ctx, g.GetName())
	if err != nil {
		return fmt.Errorf("listing categories of glossary %s: %w", g.GetName(), err)
	}
	terms, err := c.client.listTerms(ctx, g.GetName())
	if err != nil {
		return fmt.Errorf("listing terms of glossary %s: %w", g.GetName(), err)
	}

	c.terms = append(c.terms, pluginsdk.GlossaryTerm{
		Name:       root,
		Definition: firstNonEmpty(g.GetDescription(), root),
		Metadata:   map[string]any{"dataplex": glossaryMetadata(g.GetName(), "", g.GetLabels())},
	})

	byName := map[string]*dataplexpb.GlossaryCategory{}
	for _, cat := range categories {
		byName[nameKey(cat.GetName())] = cat
	}
	catNames := map[string]string{}
	var catName func(name string, depth int) string
	catName = func(name string, depth int) string {
		key := nameKey(name)
		if n, ok := catNames[key]; ok {
			return n
		}
		cat, ok := byName[key]
		if !ok || depth > 32 {
			return ""
		}
		parent := root
		if p := catName(cat.GetParent(), depth+1); p != "" {
			parent = p
		}
		n := parent + "." + firstNonEmpty(cat.GetDisplayName(), lastSegment(cat.GetName()))
		catNames[key] = n
		return n
	}
	sort.Slice(categories, func(i, j int) bool { return catName(categories[i].GetName(), 0) < catName(categories[j].GetName(), 0) })
	for _, cat := range categories {
		name := catName(cat.GetName(), 0)
		parent := root
		if i := strings.LastIndex(name, "."); i > 0 {
			parent = name[:i]
		}
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:       name,
			Definition: firstNonEmpty(cat.GetDescription(), cat.GetDisplayName(), lastSegment(cat.GetName())),
			Parent:     parent,
			Metadata:   map[string]any{"dataplex": glossaryMetadata(cat.GetName(), "category", cat.GetLabels())},
		})
	}

	termNames := map[string]string{}
	used := map[string]bool{}
	sort.Slice(terms, func(i, j int) bool { return terms[i].GetName() < terms[j].GetName() })
	for _, t := range terms {
		n := root + "." + firstNonEmpty(t.GetDisplayName(), lastSegment(t.GetName()))
		if used[n] {
			// Two terms with one display name stay apart by their IDs.
			n = root + "." + lastSegment(t.GetName())
		}
		used[n] = true
		termNames[nameKey(t.GetName())] = n
	}
	for _, t := range terms {
		key := nameKey(t.GetName())
		c.termNames[key] = termNames[key]
		parent := root
		if p := catName(t.GetParent(), 0); p != "" {
			parent = p
		}
		c.pending = append(c.pending, pendingTerm{term: t, name: termNames[key], parent: parent})
	}
	return nil
}

func glossaryMetadata(name, kind string, labels map[string]string) map[string]any {
	m := map[string]any{"glossary_resource": name}
	if kind != "" {
		m["kind"] = kind
	}
	if l := safeStrings(labels); len(l) > 0 {
		m["labels"] = l
	}
	return m
}

// pendingTerm is a term whose links are read once every glossary's terms are named, since a related term may sit in another glossary.
type pendingTerm struct {
	term         *dataplexpb.GlossaryTerm
	name, parent string
}

// finishTerms reads the links of every term and sends it.
func (c *collector) finishTerms(ctx context.Context) error {
	for _, p := range c.pending {
		t := p.term
		related, synonyms, assets, err := c.termLinks(ctx, t, p.name)
		if err != nil {
			return err
		}
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:         p.name,
			Definition:   firstNonEmpty(t.GetDescription(), t.GetDisplayName(), lastSegment(t.GetName())),
			Parent:       p.parent,
			Synonyms:     synonyms,
			RelatedTerms: related,
			AssetMRNs:    assets,
			Metadata:     map[string]any{"dataplex": glossaryMetadata(t.GetName(), "term", t.GetLabels())},
		})
	}
	return nil
}

// termEntry is the name of the entry Dataplex keeps for a glossary term.
func termEntry(term string) string {
	return locationOf(term) + "/entryGroups/" + dataplexGroup + "/entries/" + term
}

// termLinks reads the entry links that name a term's entry as their target: the assets it defines and the terms related to it or synonymous with it. A related term in a glossary outside the run is left out.
func (c *collector) termLinks(ctx context.Context, t *dataplexpb.GlossaryTerm, name string) (related, synonyms, assets []string, err error) {
	links, err := c.client.lookupEntryLinks(ctx, locationOf(t.GetName()), termEntry(t.GetName()), []string{linkDefinition, linkRelated, linkSynonym})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("reading the links of glossary term %s: %w", t.GetName(), err)
	}
	self := nameKey(termEntry(t.GetName()))
	for _, l := range links {
		for _, ref := range l.GetEntryReferences() {
			if ref.GetType() == dataplexpb.EntryLink_EntryReference_TARGET || nameKey(ref.GetName()) == self {
				continue
			}
			switch entryTypeID(l.GetEntryLinkType()) {
			case "definition":
				m, err := c.entryMRN(ctx, ref.GetName())
				if err != nil {
					return nil, nil, nil, err
				}
				if m != "" && !slices.Contains(assets, m) {
					assets = append(assets, m)
				}
			case "related", "synonym":
				other := c.termNames[nameKey(entryID(ref.GetName()))]
				if other == "" || other == name {
					continue
				}
				if !slices.Contains(related, other) {
					related = append(related, other)
				}
				if entryTypeID(l.GetEntryLinkType()) == "synonym" {
					label := other[strings.LastIndex(other, ".")+1:]
					if !slices.Contains(synonyms, label) {
						synonyms = append(synonyms, label)
					}
				}
			}
		}
	}
	sort.Strings(related)
	sort.Strings(synonyms)
	sort.Strings(assets)
	return related, synonyms, assets, nil
}

// entryMRN names the asset of an entry a term link points at: the asset it was imported as, else the native asset its fully qualified name maps to, read from Dataplex. An entry of no native system that was not imported has no asset, so the link is left out.
func (c *collector) entryMRN(ctx context.Context, name string) (string, error) {
	key := nameKey(name)
	if m, ok := c.byName[key]; ok {
		return m, nil
	}
	if m, ok := c.resolved[key]; ok {
		return m, nil
	}
	e, err := c.client.getEntry(ctx, name)
	if status.Code(err) == codes.NotFound {
		// A link left behind by a deleted entry points at nothing.
		c.resolved[key] = ""
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading entry %s, which a glossary term links to: %w", name, err)
	}
	m := ""
	if p, ok := place(e.GetFullyQualifiedName(), e.GetEntryType(), false); ok {
		m = c.nativeMRN(p)
	}
	c.resolved[key] = m
	return m, nil
}

// nameKey drops the leading projects/<project>/ of a resource name: responses name a project by ID or by number, so names are compared without it.
func nameKey(name string) string {
	if strings.HasPrefix(name, "projects/") {
		if _, rest, ok := strings.Cut(strings.TrimPrefix(name, "projects/"), "/"); ok {
			return rest
		}
	}
	return name
}
