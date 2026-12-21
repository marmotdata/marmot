package gravitino

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Gravitino 2.0 adds a glossary of terms and a set of domains to each metalake. Both are read before the metalake's catalogs are walked, so each object's asset carries its terms and domains when it is emitted.

// objectKey identifies an object in a metalake by its Gravitino type and full name.
func objectKey(objType, fullName string) string {
	return strings.ToLower(objType) + "\x00" + fullName
}

// readDomains records the published domains each object of the metalake is directly a member of, that is the objects carrying the domain's backing tag without a value. A member only through a subdomain, or through the catalog or schema above it, is left out, as inherited tags are.
func (c *collector) readDomains(ctx context.Context, ml string) error {
	c.domainsOf = map[string][]string{}
	if !c.cfg.IncludeDomains || c.noDomains {
		return nil
	}
	list, err := c.client.listDomains(ctx, ml)
	if absent(err) || unsupported(err) {
		c.noDomains = true
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing domains of metalake %s: %w", ml, err)
	}
	for _, d := range list {
		// A draft is not yet in use, and a domain with no backing tag, such as the built-in General, has no members.
		if !strings.EqualFold(d.Status, "published") || d.BackingTag == nil {
			continue
		}
		members, err := c.client.domainMembers(ctx, ml, d.Name)
		if err != nil {
			return fmt.Errorf("listing members of domain %s in metalake %s: %w", d.Name, ml, err)
		}
		for _, m := range members {
			if !slices.ContainsFunc(m.Relations, func(r domainRelation) bool { return strings.EqualFold(r.Relation, "direct") }) {
				continue
			}
			key := objectKey(m.Object.Type, m.Object.FullName)
			if !slices.Contains(c.domainsOf[key], d.Name) {
				c.domainsOf[key] = append(c.domainsOf[key], d.Name)
			}
		}
	}
	for _, names := range c.domainsOf {
		sort.Strings(names)
	}
	return nil
}

// readGlossary turns the metalake's terms into glossary terms and records the terms each object is implemented by. Drafts are left out. Gravitino lets a term have several broader terms and Marmot one parent, so the first broader term by name is the parent and any others are linked as related terms. A term already sent from an earlier metalake keeps that metalake's definition.
func (c *collector) readGlossary(ctx context.Context, ml string) error {
	c.termsOf = map[string][]string{}
	if !c.cfg.IncludeGlossary || c.noGlossary {
		return nil
	}
	list, err := c.client.listTerms(ctx, ml)
	if absent(err) || unsupported(err) {
		c.noGlossary = true
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing glossary terms of metalake %s: %w", ml, err)
	}

	known := map[string]bool{}
	var kept []term
	for _, t := range list {
		t.Name = strings.TrimSpace(t.Name)
		if t.Name == "" || strings.EqualFold(t.Status, "DRAFT") {
			continue
		}
		known[t.Name] = true
		kept = append(kept, t)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Name < kept[j].Name })

	for _, t := range kept {
		bindings, err := c.client.termBindings(ctx, ml, t.Name)
		if err != nil {
			return fmt.Errorf("listing objects of glossary term %s in metalake %s: %w", t.Name, ml, err)
		}
		for _, b := range bindings {
			// Column terms are not read, as column tags are not.
			if strings.EqualFold(b.Object.Type, "column") {
				continue
			}
			key := objectKey(b.Object.Type, b.Object.FullName)
			if !slices.Contains(c.termsOf[key], t.Name) {
				c.termsOf[key] = append(c.termsOf[key], t.Name)
			}
		}

		if c.sentTerms[t.Name] {
			continue
		}
		c.sentTerms[t.Name] = true
		c.terms = append(c.terms, c.glossaryTerm(ml, t, known))
	}
	for _, names := range c.termsOf {
		sort.Strings(names)
	}
	return nil
}

func (c *collector) glossaryTerm(ml string, t term, known map[string]bool) pluginsdk.GlossaryTerm {
	inBatch := func(names []string) []string {
		var out []string
		for _, n := range names {
			if n = strings.TrimSpace(n); known[n] && n != t.Name && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
		sort.Strings(out)
		return out
	}
	broader := inBatch(t.Broader)
	parent := ""
	if len(broader) > 0 {
		parent = broader[0]
	}
	related := inBatch(append(slices.Clone(t.Related), broader[min(1, len(broader)):]...))

	prov := map[string]any{"metalake": ml, "status": strings.ToLower(t.Status)}
	if props := safeProperties(t.Properties); len(props) > 0 {
		prov["properties"] = props
	}
	metadata := map[string]any{"gravitino": prov}
	if domains := cleanNames(t.Domains); len(domains) > 0 {
		metadata["domains"] = domains
	}
	if c.cfg.IncludeOwners && t.Owner != nil && strings.TrimSpace(t.Owner.Name) != "" {
		metadata["owners"] = []string{t.Owner.Name}
	}

	// Marmot requires a definition and Gravitino does not, so a term nobody defined is defined by its name.
	definition := strings.TrimSpace(t.Definition)
	if definition == "" {
		definition = t.Name
	}
	synonyms := cleanNames(t.Synonyms)
	return pluginsdk.GlossaryTerm{
		Name:         t.Name,
		Definition:   definition,
		Parent:       parent,
		Synonyms:     synonyms,
		RelatedTerms: related,
		Metadata:     metadata,
	}
}

// cleanNames trims, sorts and de-duplicates names, dropping empty ones.
func cleanNames(names []string) []string {
	var out []string
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}
