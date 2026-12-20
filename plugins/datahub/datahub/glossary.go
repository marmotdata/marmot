package datahub

import (
	"context"
	"fmt"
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

	for _, t := range terms {
		if t.Status != nil && t.Status.Removed {
			continue
		}
		name, definition, sourceURL := "", "", ""
		if t.Properties != nil {
			name = strings.TrimSpace(t.Properties.Name)
			definition = strings.TrimSpace(t.Properties.Description)
			sourceURL = t.Properties.SourceURL
		}
		name = firstNonEmpty(name, lastLevel(t.HierarchicalName), refName(t.URN, nil))
		parents := parentPath(t.ParentNodes)
		path := joinTerm(parents, name)
		// Marmot requires a definition and DataHub does not, so a term nobody described is defined by its name.
		if definition == "" {
			definition = name
		}
		c.termNames[t.URN] = path
		c.terms = append(c.terms, pluginsdk.GlossaryTerm{
			Name:       path,
			Definition: definition,
			Parent:     strings.Join(parents, "."),
			Metadata:   c.termMetadata(t.URN, "glossaryTerm", t.Ownership, t.Domain, sourceURL),
		})
	}

	log.Debug().Int("nodes", len(nodes)).Int("terms", len(terms)).Msg("Read DataHub glossary")
	return nil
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
