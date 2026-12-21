package glossaryfile

import (
	"fmt"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Metadata keys every format shares.
const (
	metaSourcePath   = "source_path"
	metaSourceFormat = "source_format"
	metaOwners       = "owners"
	// metaAssets holds asset references that are not MRNs, such as qualified names, which Marmot cannot link.
	metaAssets = "assets"
)

// term is one glossary term as a file gives it. Name identifies it, across files too, and Parent names another
// term.
type term struct {
	name        string
	definition  string
	description string
	parent      string
	synonyms    []string
	tags        []string
	owners      []string
	related     []string
	assets      []string
	meta        map[string]any
	// origin says where the term was read, such as "finance.csv line 4", for messages.
	origin string
	// root marks a term made up to hold a glossary's top-level terms, rather than one a file defines.
	root bool
}

// glossary collects the terms of every file of a run.
type glossary struct {
	cfg    *Config
	byName map[string]*term
}

func newGlossary(cfg *Config) *glossary {
	return &glossary{cfg: cfg, byName: map[string]*term{}}
}

// addFile parses one file and adds its terms.
func (g *glossary) addFile(f sourceFile) error {
	var (
		terms []*term
		err   error
	)
	switch f.format {
	case formatCSV:
		terms, err = parseCSV(f, g.cfg)
	case formatSKOS:
		terms, err = parseSKOS(f, g.cfg)
	default:
		err = fmt.Errorf("%s: unknown format %q", f.name, f.format)
	}
	if err != nil {
		return err
	}
	for _, t := range terms {
		if err := g.add(t); err != nil {
			return err
		}
	}
	return nil
}

// add records a term. A name defined twice fails the run, or with lenient set keeps the first; a made-up root gives
// way to a term a file defines under the same name.
func (g *glossary) add(t *term) error {
	existing, ok := g.byName[t.name]
	switch {
	case !ok:
		g.byName[t.name] = t
	case t.root:
		// The root is already there, made up or defined.
	case existing.root:
		g.byName[t.name] = t
	default:
		err := fmt.Errorf("%s: term %q is already defined at %s", t.origin, t.name, existing.origin)
		if !g.cfg.Lenient {
			return err
		}
		log.Warn().Err(err).Msg("Skipped a duplicate glossary term")
	}
	return nil
}

// terms returns the run's terms sorted by name, with the configured glossary as the parent of every top-level
// term.
func (g *glossary) terms() ([]pluginsdk.GlossaryTerm, error) {
	if len(g.byName) == 0 {
		return nil, fmt.Errorf("the glossary files hold no terms")
	}
	if root := g.cfg.Glossary; root != "" {
		// An OpenMetadata export already made the root, under the name OpenMetadata gives it.
		if t, ok := g.byName[quoteName(root)]; ok && t.root {
			root = quoteName(root)
		}
		for name, t := range g.byName {
			if t.parent == "" && name != root {
				t.parent = root
			}
		}
		if _, ok := g.byName[root]; !ok {
			g.byName[root] = rootTerm(root, "", "")
		}
	}

	names := make([]string, 0, len(g.byName))
	for name := range g.byName {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]pluginsdk.GlossaryTerm, 0, len(names))
	for _, name := range names {
		out = append(out, g.byName[name].glossaryTerm())
	}
	return out, nil
}

// rootTerm is a made-up term that holds a glossary's top-level terms, defined by its name as nothing else describes
// it.
func rootTerm(name, sourcePath, sourceFormat string) *term {
	t := &term{name: name, definition: name, root: true, meta: map[string]any{}}
	putString(t.meta, metaSourcePath, sourcePath)
	putString(t.meta, metaSourceFormat, sourceFormat)
	return t
}

func (t *term) glossaryTerm() pluginsdk.GlossaryTerm {
	meta := map[string]any{}
	for k, v := range t.meta {
		meta[k] = v
	}
	putList(meta, metaOwners, t.owners)
	var mrns, others []string
	for _, a := range t.assets {
		if strings.HasPrefix(a, "mrn://") {
			mrns = append(mrns, a)
		} else {
			others = append(others, a)
		}
	}
	putList(meta, metaAssets, others)
	definition := strings.TrimSpace(t.definition)
	if definition == "" {
		// Marmot requires a definition and a file need not give one.
		definition = t.name
	}
	gt := pluginsdk.GlossaryTerm{
		Name:        t.name,
		Definition:  definition,
		Description: strings.TrimSpace(t.description),
		Parent:      t.parent,
		Synonyms:    unique(t.synonyms),
		Tags:        unique(t.tags),
		// Related terms and MRNs become links in Marmot; a related term or asset it does not hold is skipped.
		RelatedTerms: unique(t.related),
		AssetMRNs:    unique(mrns),
	}
	if len(meta) > 0 {
		gt.Metadata = meta
	}
	return gt
}

func putString(m map[string]any, key, value string) {
	if value = strings.TrimSpace(value); value != "" {
		m[key] = value
	}
}

func putList(m map[string]any, key string, values []string) {
	values = unique(values)
	if len(values) == 0 {
		return
	}
	list := make([]any, len(values))
	for i, v := range values {
		list[i] = v
	}
	m[key] = list
}

// unique trims values and drops empty and repeated ones, keeping the first order.
func unique(values []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
