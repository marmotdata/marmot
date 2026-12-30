package datahub

import (
	"context"
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// The business glossary: DataHub's term groups (glossary nodes) and terms. Both become Marmot glossary terms, so a term group keeps its terms under it as it does in DataHub. A term is named by its path of display names, Group.Subgroup.Term, so two groups can each hold a Customer without merging; an asset names the terms assigned to it the same way.

func (c *collector) discoverGlossary(ctx context.Context, cl *client) error {
	nodes, err := scrollAll[glossaryNode](ctx, cl, opGlossaryNodes, glossaryNodeQuery, "GLOSSARY_NODE", nil, c.config.PageSize, nil)
	if err != nil {
		return fmt.Errorf("listing glossary nodes: %w", err)
	}
	terms, err := scrollAll[glossaryTerm](ctx, cl, opGlossaryTerms, glossaryTermQuery, "GLOSSARY_TERM", nil, c.config.PageSize, nil)
	if err != nil {
		return fmt.Errorf("listing glossary terms: %w", err)
	}

	for _, n := range nodes {
		name := ""
		if n.Properties != nil {
			name = strings.TrimSpace(n.Properties.Name)
		}
		if name == "" {
			name = refName(n.URN, nil)
		}
		parents := parentPath(n.ParentNodes)
		path := joinTerm(parents, name)
		definition := name
		if n.Properties != nil && strings.TrimSpace(n.Properties.Description) != "" {
			definition = strings.TrimSpace(n.Properties.Description)
		}
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:       path,
			Definition: definition,
			Parent:     strings.Join(parents, "."),
			Metadata:   c.termMetadata(n.URN, "glossaryNode", n.Ownership, nil, ""),
		})
	}

	// related holds each sent term's related term URNs by its index in c.terms; they are named once every term is read, as a related term may come later in the scroll.
	related := map[int][]string{}
	for _, t := range terms {
		if t.Status != nil && t.Status.Removed {
			continue
		}
		name, definition, sourceURL := "", "", ""
		if t.Properties != nil {
			name = strings.TrimSpace(t.Properties.Name)
			definition = strings.TrimSpace(t.Properties.Description)
			sourceURL = webLink(t.Properties.SourceURL)
		}
		name = firstNonEmpty(name, lastLevel(t.HierarchicalName), refName(t.URN, nil))
		parents := parentPath(t.ParentNodes)
		path := joinTerm(parents, name)
		// Marmot requires a definition and DataHub does not, so a term nobody described is defined by its name.
		if definition == "" {
			definition = name
		}
		c.termNames[t.URN] = path
		if urns := relatedURNs(t); len(urns) > 0 {
			related[len(c.terms)] = urns
		}
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:       path,
			Definition: definition,
			Parent:     strings.Join(parents, "."),
			Metadata:   c.termMetadata(t.URN, "glossaryTerm", t.Ownership, t.Domain, sourceURL),
		})
	}

	// A related term DataHub has removed, or one outside the glossary read, has no name and is left out.
	for i, urns := range related {
		for _, urn := range urns {
			if name, ok := c.termNames[urn]; ok && name != c.terms[i].Name && !slices.Contains(c.terms[i].RelatedTerms, name) {
				c.terms[i].RelatedTerms = append(c.terms[i].RelatedTerms, name)
			}
		}
	}

	log.Debug().Int("nodes", len(nodes)).Int("terms", len(terms)).Msg("Read DataHub glossary")
	return nil
}

// relatedURNs lists the URNs of a term's related terms. DataHub answers at most 1000; a term with more is linked to the first 1000, as links are only ever added and a shorter list removes none.
func relatedURNs(t glossaryTerm) []string {
	if t.RelatedTerms == nil {
		return nil
	}
	var urns []string
	for _, r := range t.RelatedTerms.Relationships {
		if r.Entity != nil && r.Entity.URN != "" {
			urns = append(urns, r.Entity.URN)
		}
	}
	if t.RelatedTerms.Total > len(t.RelatedTerms.Relationships) {
		log.Warn().Str("term", t.URN).Int("related", t.RelatedTerms.Total).Int("read", len(urns)).Msg("Glossary term has more related terms than one request reads, linking the first ones")
	}
	return urns
}

// parentPath is the names of a glossary entity's parent nodes, outermost first. DataHub lists them nearest first.
func parentPath(p *parentNodes) []string {
	if p == nil {
		return nil
	}
	names := make([]string, 0, len(p.Nodes))
	for i := len(p.Nodes) - 1; i >= 0; i-- {
		names = append(names, refName(p.Nodes[i].URN, p.Nodes[i].Properties))
	}
	return names
}

func joinTerm(parents []string, name string) string {
	if len(parents) == 0 {
		return name
	}
	return strings.Join(parents, ".") + "." + name
}

func (c *collector) termMetadata(urn, kind string, o *ownership, d *domainAssociation, sourceURL string) map[string]any {
	dh := map[string]any{"urn": urn}
	putIf(dh, "url", c.entityURL(kind, urn))
	putIf(dh, "source_url", sourceURL)
	metadata := map[string]any{"datahub": dh}
	putIf(metadata, "owners", ownerNames(o))
	if d != nil {
		putIf(metadata, "domain", refName(d.Domain.URN, d.Domain.Properties))
	}
	return metadata
}
