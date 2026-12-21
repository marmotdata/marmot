package collibra

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Relations give lineage and the glossary's links. The plugin lists the relation types once and reads the relations of only the types it uses: those whose role or co-role is a lineage role, a term link role or a related term role. A lineage relation is a FEEDS edge from where data comes from to where it goes; between two columns it becomes column lineage on the FEEDS edge between their tables. Business Term assets become glossary terms: each under a term for its domain, which sits under a term for each community above it, named by joining the names with dots. A term link relation links a term to the asset at its other end, or to the table of a column, and a related term relation between two terms makes them related.

type edgeKey struct{ source, target, kind string }

// edgeSet collects lineage edges once each, in the order they were first added.
type edgeSet struct {
	edges map[edgeKey]*pluginsdk.LineageEdge
	order []edgeKey
}

func newEdgeSet() *edgeSet { return &edgeSet{edges: map[edgeKey]*pluginsdk.LineageEdge{}} }

func (s *edgeSet) add(source, target, kind string) *pluginsdk.LineageEdge {
	k := edgeKey{source, target, kind}
	if e, ok := s.edges[k]; ok {
		return e
	}
	e := &pluginsdk.LineageEdge{Source: source, Target: target, Type: kind}
	s.edges[k] = e
	s.order = append(s.order, k)
	return e
}

func (s *edgeSet) list() []pluginsdk.LineageEdge {
	out := make([]pluginsdk.LineageEdge, 0, len(s.order))
	for _, k := range s.order {
		e := *s.edges[k]
		sort.Slice(e.ColumnLineage, func(i, j int) bool { return e.ColumnLineage[i].ToColumn < e.ColumnLineage[j].ToColumn })
		out = append(out, e)
	}
	return out
}

// direction says how a relation type matched a set of roles: by its role, source to target, or by its co-role, target to source.
type direction int

const (
	noMatch direction = iota
	forward
	backward
)

func matchRoles(rt relationType, roles []string) direction {
	has := func(r string) bool {
		r = strings.TrimSpace(r)
		return r != "" && slices.ContainsFunc(roles, func(x string) bool { return strings.EqualFold(strings.TrimSpace(x), r) })
	}
	switch {
	case has(rt.Role):
		return forward
	case has(rt.CoRole):
		return backward
	}
	return noMatch
}

// termLinks collects the glossary links the relations give, by term asset ID.
type termLinks struct {
	assets   map[string][]string
	related  map[string][]string
	synonyms map[string][]string
}

func (c *collector) readRelations(ctx context.Context) error {
	types, err := c.client.relationTypes(ctx)
	if err != nil {
		return fmt.Errorf("listing relation types: %w", err)
	}
	sort.Slice(types, func(i, j int) bool { return types[i].ID < types[j].ID })
	links := termLinks{assets: map[string][]string{}, related: map[string][]string{}, synonyms: map[string][]string{}}
	for _, rt := range types {
		lineage := noMatch
		if c.cfg.IncludeLineage {
			lineage = matchRoles(rt, c.cfg.LineageRoles)
		}
		var termLink, related, synonym bool
		if c.cfg.IncludeGlossary {
			termLink = matchRoles(rt, c.cfg.TermLinkRoles) != noMatch
			related = matchRoles(rt, c.cfg.RelatedTermRoles) != noMatch
			synonym = matchRoles(rt, c.cfg.SynonymRoles) != noMatch
		}
		if lineage == noMatch && !termLink && !related && !synonym {
			continue
		}
		rels, err := c.client.relations(ctx, rt.ID)
		if err != nil {
			return fmt.Errorf("listing relations of type %s: %w", firstNonEmpty(rt.PublicID, rt.Role, rt.ID), err)
		}
		sort.Slice(rels, func(i, j int) bool { return rels[i].ID < rels[j].ID })
		for _, r := range rels {
			src, tgt := c.byID[r.Source.ID], c.byID[r.Target.ID]
			if src == nil || tgt == nil || src == tgt {
				continue
			}
			if lineage != noMatch {
				if lineage == backward {
					src, tgt = tgt, src
				}
				c.lineageEdge(src, tgt)
				continue
			}
			srcTerm, tgtTerm := src.kind == kindBusinessTerm, tgt.kind == kindBusinessTerm
			switch {
			case srcTerm && tgtTerm && (related || synonym):
				links.related[src.a.ID] = append(links.related[src.a.ID], tgt.a.ID)
				links.related[tgt.a.ID] = append(links.related[tgt.a.ID], src.a.ID)
				if synonym {
					links.synonyms[src.a.ID] = append(links.synonyms[src.a.ID], tgt.a.ID)
					links.synonyms[tgt.a.ID] = append(links.synonyms[tgt.a.ID], src.a.ID)
				}
			case termLink && srcTerm != tgtTerm:
				term, other := src, tgt
				if tgtTerm {
					term, other = tgt, src
				}
				if m := c.assetMRN(other); m != "" {
					links.assets[term.a.ID] = append(links.assets[term.a.ID], m)
				}
			}
		}
	}
	if c.cfg.IncludeGlossary {
		c.buildGlossary(links)
	}
	return nil
}

// assetMRN is the MRN an asset was sent under, or for a column its table's.
func (c *collector) assetMRN(it *item) string {
	if it.kind == kindColumn && it.table != "" {
		return it.table
	}
	if it.kind == kindBusinessTerm {
		return ""
	}
	return it.id
}

// lineageEdge draws FEEDS from one asset to another, with column lineage when both are columns of tables.
func (c *collector) lineageEdge(src, tgt *item) {
	from, to := c.assetMRN(src), c.assetMRN(tgt)
	if from == "" || to == "" || from == to {
		return
	}
	e := c.lineage.add(from, to, "FEEDS")
	if src.column == "" || tgt.column == "" {
		return
	}
	for i := range e.ColumnLineage {
		if e.ColumnLineage[i].ToColumn == tgt.column {
			if !slices.Contains(e.ColumnLineage[i].FromColumns, src.column) {
				e.ColumnLineage[i].FromColumns = append(e.ColumnLineage[i].FromColumns, src.column)
				sort.Strings(e.ColumnLineage[i].FromColumns)
			}
			return
		}
	}
	e.ColumnLineage = append(e.ColumnLineage, pluginsdk.ColumnEdge{FromColumns: []string{src.column}, ToColumn: tgt.column})
}

// buildGlossary turns the Business Term assets into glossary terms under their domains and communities.
func (c *collector) buildGlossary(links termLinks) {
	termName := map[string]string{}
	var terms []*item
	for _, it := range c.items {
		if it.kind == kindBusinessTerm {
			d := c.domainByID[it.a.Domain.ID]
			termName[it.a.ID] = strings.Join(append(c.domainPath(d), c.displayName(it)), ".")
			terms = append(terms, it)
		}
	}
	sort.SliceStable(terms, func(i, j int) bool { return termName[terms[i].a.ID] < termName[terms[j].a.ID] })

	// The hierarchy: a term per community and domain that holds a business term.
	parents := map[string]bool{}
	var roots []pluginsdk.GlossaryTerm
	addParent := func(path []string, definition string, meta map[string]any) {
		name := strings.Join(path, ".")
		if parents[name] {
			return
		}
		parents[name] = true
		t := pluginsdk.GlossaryTerm{Name: name, Definition: firstNonEmpty(plainText(definition), path[len(path)-1]), Metadata: map[string]any{"collibra": meta}}
		if len(path) > 1 {
			t.Parent = strings.Join(path[:len(path)-1], ".")
		}
		roots = append(roots, t)
	}
	for _, it := range terms {
		d := c.domainByID[it.a.Domain.ID]
		chain := c.chain(d.Community.ID)
		for i, cm := range chain {
			path := make([]string, 0, i+1)
			for _, x := range chain[:i+1] {
				path = append(path, x.Name)
			}
			addParent(path, cm.Description, map[string]any{"id": cm.ID, "type": "Community"})
		}
		addParent(c.domainPath(d), d.Description, map[string]any{"id": d.ID, "type": firstNonEmpty(d.Type.Name, "Domain")})
	}
	sort.SliceStable(roots, func(i, j int) bool { return roots[i].Name < roots[j].Name })
	c.terms = append(c.terms, roots...)

	names := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			if n, ok := termName[id]; ok {
				out = append(out, n)
			}
		}
		sort.Strings(out)
		return slices.Compact(out)
	}
	for _, it := range terms {
		name := termName[it.a.ID]
		d := c.domainByID[it.a.Domain.ID]
		definition := plainText(it.attr(attrDefinition))
		description := plainText(it.attr(attrDescription))
		meta := map[string]any{"id": it.a.ID, "type": it.a.Type.Name, "full_name": it.a.Name, "domain": d.Name}
		if s := strings.TrimSpace(it.a.Status.Name); s != "" {
			meta["status"] = s
		}
		if attrs := c.attributes(it, attrDefinition, attrDescription); len(attrs) > 0 {
			meta["attributes"] = attrs
		}
		var synonyms []string
		for _, id := range links.synonyms[it.a.ID] {
			if o := c.byID[id]; o != nil {
				synonyms = append(synonyms, c.displayName(o))
			}
		}
		sort.Strings(synonyms)
		assets := append([]string{}, links.assets[it.a.ID]...)
		sort.Strings(assets)
		t := pluginsdk.GlossaryTerm{
			Name:         name,
			Definition:   firstNonEmpty(definition, description, c.displayName(it)),
			Parent:       strings.Join(c.domainPath(d), "."),
			Synonyms:     slices.Compact(synonyms),
			Tags:         it.tags,
			Metadata:     map[string]any{"collibra": meta},
			RelatedTerms: slices.DeleteFunc(names(links.related[it.a.ID]), func(n string) bool { return n == name }),
			AssetMRNs:    slices.Compact(assets),
		}
		if definition != "" && description != "" && description != definition {
			t.Description = description
		}
		c.terms = append(c.terms, t)
	}
}
