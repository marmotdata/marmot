package glossaryfile

import (
	"fmt"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"
)

const (
	skosNS      = "http://www.w3.org/2004/02/skos/core#"
	rdfsLabel   = "http://www.w3.org/2000/01/rdf-schema#label"
	rdfsComment = "http://www.w3.org/2000/01/rdf-schema#comment"
	dctDesc     = "http://purl.org/dc/terms/description"

	skosConcept       = skosNS + "Concept"
	skosConceptScheme = skosNS + "ConceptScheme"
	skosCollection    = skosNS + "Collection"
	skosPrefLabel     = skosNS + "prefLabel"
	skosAltLabel      = skosNS + "altLabel"
	skosDefinition    = skosNS + "definition"
	skosScopeNote     = skosNS + "scopeNote"
	skosBroader       = skosNS + "broader"
	skosNarrower      = skosNS + "narrower"
	skosRelated       = skosNS + "related"
	skosInScheme      = skosNS + "inScheme"
	skosTopConceptOf  = skosNS + "topConceptOf"
	skosHasTopConcept = skosNS + "hasTopConcept"
	skosNotation      = skosNS + "notation"
)

const formatSKOSTurtle = "skos-turtle"

// resource is everything a SKOS file says about one subject.
type resource struct {
	id    string
	line  int
	props map[string][]node
}

func (r *resource) objects(pred string) []node { return r.props[pred] }

func (r *resource) iris(pred string) []string {
	var out []string
	for _, n := range r.props[pred] {
		if n.kind != nodeLiteral {
			out = append(out, n.value)
		}
	}
	return out
}

func (r *resource) hasType(t string) bool {
	for _, n := range r.props[rdfType] {
		if n.kind == nodeIRI && n.value == t {
			return true
		}
	}
	return false
}

// parseSKOS reads a SKOS vocabulary in Turtle. Each concept becomes a term named by its preferred label in the
// configured language; skos:broader, or skos:narrower from the other side, gives its parent, and a concept with
// neither sits under its concept scheme, which becomes a term of its own.
func parseSKOS(f sourceFile, cfg *Config) ([]*term, error) {
	triples, err := parseTurtle(f.data, "")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.name, err)
	}
	resources := map[string]*resource{}
	for _, t := range triples {
		if t.s.kind == nodeLiteral {
			continue
		}
		r := resources[t.s.value]
		if r == nil {
			r = &resource{id: t.s.value, line: t.line, props: map[string][]node{}}
			resources[t.s.value] = r
		}
		r.props[t.p.value] = append(r.props[t.p.value], t.o)
	}

	var concepts, schemes []*resource
	for _, r := range resources {
		switch {
		case r.hasType(skosConceptScheme):
			schemes = append(schemes, r)
		case r.hasType(skosCollection):
		case r.hasType(skosConcept) || len(r.objects(skosPrefLabel)) > 0:
			concepts = append(concepts, r)
		}
	}
	byLine := func(list []*resource) {
		sort.Slice(list, func(i, j int) bool {
			if list[i].line != list[j].line {
				return list[i].line < list[j].line
			}
			return list[i].id < list[j].id
		})
	}
	byLine(concepts)
	byLine(schemes)
	if len(concepts) == 0 {
		return nil, fmt.Errorf("%s holds no SKOS concepts", f.name)
	}

	lang := strings.ToLower(cfg.Language)
	names := map[string]string{}
	usedBy := map[string]*resource{}
	isConcept := map[string]bool{}
	var kept []*resource
	for _, r := range concepts {
		name := labelOf(r, lang)
		if name == "" {
			if err := skipOrFail(cfg, &rowError{file: f.name, line: r.line, err: fmt.Errorf("concept %s has no label", r.id)}); err != nil {
				return nil, err
			}
			continue
		}
		if other, dup := usedBy[name]; dup {
			err := &rowError{file: f.name, line: r.line, err: fmt.Errorf("concepts %s and %s (line %d) share the label %q", r.id, other.id, other.line, name)}
			if err := skipOrFail(cfg, err); err != nil {
				return nil, err
			}
			continue
		}
		usedBy[name] = r
		names[r.id] = name
		isConcept[r.id] = true
		kept = append(kept, r)
	}

	schemeNames := map[string]string{}
	var out []*term
	for _, s := range schemes {
		name := labelOf(s, lang)
		if name == "" {
			continue
		}
		if _, clash := usedBy[name]; clash {
			// A concept already carries the name; its concepts sit under it instead.
			schemeNames[s.id] = name
			continue
		}
		schemeNames[s.id] = name
		t := &term{
			name:       name,
			definition: firstLiteral(s, lang, skosDefinition, dctDesc, rdfsComment),
			origin:     fmt.Sprintf("%s line %d", f.name, s.line),
			// Several files may describe one scheme; they merge rather than clash.
			root: true,
			meta: map[string]any{metaSourcePath: f.name, metaSourceFormat: formatSKOSTurtle},
		}
		t.meta["skos"] = map[string]any{"iri": s.id}
		out = append(out, t)
	}

	// The other side of skos:narrower, skos:hasTopConcept and skos:related.
	narrowerOf := map[string][]string{}
	topOf := map[string][]string{}
	relatedFrom := map[string][]string{}
	for _, r := range resources {
		for _, n := range r.iris(skosNarrower) {
			narrowerOf[n] = append(narrowerOf[n], r.id)
		}
		for _, c := range r.iris(skosHasTopConcept) {
			topOf[c] = append(topOf[c], r.id)
		}
		for _, c := range r.iris(skosRelated) {
			relatedFrom[c] = append(relatedFrom[c], r.id)
		}
	}

	for _, r := range kept {
		t := &term{
			name:        names[r.id],
			definition:  firstLiteral(r, lang, skosDefinition),
			description: firstLiteral(r, lang, skosScopeNote),
			synonyms:    literals(r.objects(skosAltLabel), lang),
			origin:      fmt.Sprintf("%s line %d", f.name, r.line),
			meta:        map[string]any{metaSourcePath: f.name, metaSourceFormat: formatSKOSTurtle},
		}
		skos := map[string]any{"iri": r.id}
		if n := r.objects(skosNotation); len(n) > 0 {
			skos["notation"] = n[0].value
		}
		t.meta["skos"] = skos

		var broader []string
		for _, b := range sortedUnique(append(r.iris(skosBroader), narrowerOf[r.id]...)) {
			if isConcept[b] && b != r.id {
				broader = append(broader, names[b])
			}
		}
		if len(broader) > 0 {
			t.parent = broader[0]
			if len(broader) > 1 {
				// Marmot gives a term one parent; the others are kept so they are not lost.
				putList(skos, "broader", broader)
			}
		} else {
			for _, s := range sortedUnique(append(append(r.iris(skosTopConceptOf), r.iris(skosInScheme)...), topOf[r.id]...)) {
				if name, ok := schemeNames[s]; ok && name != t.name {
					t.parent = name
					break
				}
			}
		}

		for _, rel := range sortedUnique(append(r.iris(skosRelated), relatedFrom[r.id]...)) {
			if rel == r.id {
				continue
			}
			if name, ok := names[rel]; ok {
				t.related = append(t.related, name)
			} else if !strings.HasPrefix(rel, "_:") {
				t.related = append(t.related, rel)
			}
		}
		out = append(out, t)
	}
	log.Debug().Str("file", f.name).Int("concepts", len(kept)).Int("schemes", len(schemeNames)).Msg("Read SKOS vocabulary")
	return out, nil
}

// labelOf names a concept or scheme: its preferred label, else its rdfs:label, else the last part of its IRI.
func labelOf(r *resource, lang string) string {
	if l := firstLiteral(r, lang, skosPrefLabel, rdfsLabel); l != "" {
		return l
	}
	if strings.HasPrefix(r.id, "_:") {
		return ""
	}
	id := strings.TrimRight(r.id, "/#")
	if i := strings.LastIndexAny(id, "/#:"); i >= 0 {
		id = id[i+1:]
	}
	return strings.TrimSpace(id)
}

// firstLiteral is the value of the first of preds that has one, in lang when it can be.
func firstLiteral(r *resource, lang string, preds ...string) string {
	for _, p := range preds {
		if v := pickLiteral(r.objects(p), lang); v != "" {
			return v
		}
	}
	return ""
}

func langMatches(tag, want string) bool {
	return tag == want || strings.HasPrefix(tag, want+"-")
}

// pickLiteral picks one literal: the first in the language, else the first without one, else the first in the
// alphabetically first language, so the choice does not depend on the order of the file.
func pickLiteral(nodes []node, lang string) string {
	var untagged string
	var other *node
	for i, n := range nodes {
		if n.kind != nodeLiteral {
			continue
		}
		v := strings.TrimSpace(n.value)
		if v == "" {
			continue
		}
		switch {
		case n.lang != "" && langMatches(n.lang, lang):
			return v
		case n.lang == "" && untagged == "":
			untagged = v
		case n.lang != "" && (other == nil || n.lang < other.lang):
			other = &nodes[i]
		}
	}
	if untagged != "" {
		return untagged
	}
	if other != nil {
		return strings.TrimSpace(other.value)
	}
	return ""
}

// literals are the values in the language or without one.
func literals(nodes []node, lang string) []string {
	var out []string
	for _, n := range nodes {
		if n.kind == nodeLiteral && (n.lang == "" || langMatches(n.lang, lang)) {
			out = append(out, n.value)
		}
	}
	return unique(out)
}

func sortedUnique(values []string) []string {
	out := unique(values)
	sort.Strings(out)
	return out
}
