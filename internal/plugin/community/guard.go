// Package community holds a community plugin to what the host lets it return: caps on the size of what it sends, clean text, zone bindings only for hosts it reached and a pace between runs. Everything here runs on the host, where the plugin runs, so it holds whichever surface starts the plugin.
package community

import (
	"errors"
	"fmt"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// ErrOverLimit is returned, wrapped, when a community plugin's run goes past a cap. The run fails as a whole and nothing of it is written.
var ErrOverLimit = errors.New("over a community plugin limit")

// Limits cap what one run of a community plugin may return. A zero field takes its default. Each field has a setting under plugins.community.limits, named in the error when a run goes past it.
type Limits struct {
	// MaxAssets, MaxLineage, MaxDocumentation, MaxStatistics, MaxRunHistory, MaxGlossaryTerms and MaxZoneBindings cap how many of each one run returns; MaxRunHistory counts events.
	MaxAssets        int `json:"max_assets" yaml:"max_assets"`
	MaxLineage       int `json:"max_lineage" yaml:"max_lineage"`
	MaxDocumentation int `json:"max_documentation" yaml:"max_documentation"`
	MaxStatistics    int `json:"max_statistics" yaml:"max_statistics"`
	MaxRunHistory    int `json:"max_run_history" yaml:"max_run_history"`
	MaxGlossaryTerms int `json:"max_glossary_terms" yaml:"max_glossary_terms"`
	MaxZoneBindings  int `json:"max_zone_bindings" yaml:"max_zone_bindings"`
	// MaxStringBytes caps a name, MRN, type, tag, key or other short value, and MaxTextBytes a description, definition, document, query or metadata value.
	MaxStringBytes int `json:"max_string_bytes" yaml:"max_string_bytes"`
	MaxTextBytes   int `json:"max_text_bytes" yaml:"max_text_bytes"`
	// MaxMetadataKeys caps the keys of one asset's or term's metadata, nested maps included, and MaxColumns the columns of one asset's schema or one lineage edge.
	MaxMetadataKeys int `json:"max_metadata_keys" yaml:"max_metadata_keys"`
	MaxColumns      int `json:"max_columns" yaml:"max_columns"`
	// MaxQueryRows and MaxQueryBytes cap one query's result. A community plugin is never asked for a data preview, so there is no cap for one.
	MaxQueryRows  int   `json:"max_query_rows" yaml:"max_query_rows"`
	MaxQueryBytes int64 `json:"max_query_bytes" yaml:"max_query_bytes"`
	// MaxResultBytes caps one message from the plugin, such as a whole discovery result, before Marmot reads it.
	MaxResultBytes int `json:"max_result_bytes" yaml:"max_result_bytes"`
	// RunTimeout caps how long one discovery may take, and MinInterval is the least time between the starts of two runs of one pipeline.
	RunTimeout  time.Duration `json:"run_timeout" yaml:"run_timeout"`
	MinInterval time.Duration `json:"min_interval" yaml:"min_interval"`
}

// Defaults are generous on purpose: they stop a plugin that floods the catalog, never one that describes a large estate.
const (
	DefaultMaxAssets        = 1_000_000
	DefaultMaxLineage       = 2_000_000
	DefaultMaxDocumentation = 200_000
	DefaultMaxStatistics    = 2_000_000
	DefaultMaxRunHistory    = 500_000
	DefaultMaxGlossaryTerms = 100_000
	DefaultMaxZoneBindings  = 10_000
	DefaultMaxStringBytes   = 4 << 10
	DefaultMaxTextBytes     = 1 << 20
	DefaultMaxMetadataKeys  = 2_000
	DefaultMaxColumns       = 20_000
	DefaultMaxQueryRows     = 1_000_000
	DefaultMaxQueryBytes    = 512 << 20
	DefaultMaxResultBytes   = 256 << 20
	DefaultRunTimeout       = 24 * time.Hour
	DefaultMinInterval      = 10 * time.Second
)

// maxDepth bounds how deep metadata may nest, so a value cannot make the walk over it run away.
const maxDepth = 32

// WithDefaults fills every zero field with its default.
func (l Limits) WithDefaults() Limits {
	setInt := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	setInt(&l.MaxAssets, DefaultMaxAssets)
	setInt(&l.MaxLineage, DefaultMaxLineage)
	setInt(&l.MaxDocumentation, DefaultMaxDocumentation)
	setInt(&l.MaxStatistics, DefaultMaxStatistics)
	setInt(&l.MaxRunHistory, DefaultMaxRunHistory)
	setInt(&l.MaxGlossaryTerms, DefaultMaxGlossaryTerms)
	setInt(&l.MaxZoneBindings, DefaultMaxZoneBindings)
	setInt(&l.MaxStringBytes, DefaultMaxStringBytes)
	setInt(&l.MaxTextBytes, DefaultMaxTextBytes)
	setInt(&l.MaxMetadataKeys, DefaultMaxMetadataKeys)
	setInt(&l.MaxColumns, DefaultMaxColumns)
	setInt(&l.MaxQueryRows, DefaultMaxQueryRows)
	setInt(&l.MaxResultBytes, DefaultMaxResultBytes)
	if l.MaxQueryBytes <= 0 {
		l.MaxQueryBytes = DefaultMaxQueryBytes
	}
	if l.RunTimeout <= 0 {
		l.RunTimeout = DefaultRunTimeout
	}
	if l.MinInterval <= 0 {
		l.MinInterval = DefaultMinInterval
	}
	return l
}

// overLimit is the error for a run past one cap: what went over, the cap and the setting that raises it.
func overLimit(pluginID, what string, got, limit int64, setting string) error {
	return fmt.Errorf("%w: plugin %s returned %s %d, more than the %d one run may return, so the run was refused as a whole and nothing was written. If the source really is that large, raise plugins.community.limits.%s (now %d)", ErrOverLimit, pluginID, what, got, limit, setting, limit)
}

// checker walks one result against the limits and stops at the first cap it passes.
type checker struct {
	pluginID string
	l        Limits
	err      error
}

func (c *checker) count(what string, n, limit int, setting string) {
	if c.err == nil && n > limit {
		c.err = overLimit(c.pluginID, "a count of "+what+" of", int64(n), int64(limit), setting)
	}
}

func (c *checker) str(what, s string) {
	if c.err == nil && len(s) > c.l.MaxStringBytes {
		c.err = overLimit(c.pluginID, what+" of length", int64(len(s)), int64(c.l.MaxStringBytes), "max_string_bytes")
	}
}

func (c *checker) text(what, s string) {
	if c.err == nil && len(s) > c.l.MaxTextBytes {
		c.err = overLimit(c.pluginID, what+" of length", int64(len(s)), int64(c.l.MaxTextBytes), "max_text_bytes")
	}
}

func (c *checker) strs(what string, values []string) {
	for _, v := range values {
		c.str(what, v)
	}
}

// metadata checks a metadata map: its keys, nesting and every value in it, counting keys through nested maps and lists.
func (c *checker) metadata(m map[string]any) {
	keys := 0
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if c.err != nil {
			return
		}
		if depth > maxDepth {
			c.err = fmt.Errorf("%w: plugin %s returned metadata nested more than %d levels deep, so the run was refused as a whole and nothing was written", ErrOverLimit, c.pluginID, maxDepth)
			return
		}
		switch t := v.(type) {
		case map[string]any:
			keys += len(t)
			c.count("metadata keys on one object", keys, c.l.MaxMetadataKeys, "max_metadata_keys")
			for k, inner := range t {
				c.str("a metadata key", k)
				walk(inner, depth+1)
			}
		case []any:
			keys += len(t)
			c.count("metadata keys on one object", keys, c.l.MaxMetadataKeys, "max_metadata_keys")
			for _, inner := range t {
				walk(inner, depth+1)
			}
		case string:
			c.text("a metadata value", t)
		}
	}
	walk(m, 0)
}

// CheckDiscovery refuses a discovery result that passes any cap. It never trims: a result past a cap fails the run as a whole, so a run is never written in part.
func CheckDiscovery(pluginID string, r *pluginsdk.DiscoveryResult, limits Limits) error {
	if r == nil {
		return nil
	}
	c := &checker{pluginID: pluginID, l: limits.WithDefaults()}
	l := c.l
	c.count("assets", len(r.Assets), l.MaxAssets, "max_assets")
	c.count("lineage edges", len(r.Lineage), l.MaxLineage, "max_lineage")
	c.count("documents", len(r.Documentation), l.MaxDocumentation, "max_documentation")
	c.count("statistics", len(r.Statistics), l.MaxStatistics, "max_statistics")
	c.count("glossary terms", len(r.GlossaryTerms), l.MaxGlossaryTerms, "max_glossary_terms")
	c.count("zone bindings", len(r.ZoneBindings), l.MaxZoneBindings, "max_zone_bindings")
	events := 0
	for _, h := range r.RunHistory {
		events += len(h.Runs)
	}
	c.count("run history events", events, l.MaxRunHistory, "max_run_history")

	for i := range r.Assets {
		a := &r.Assets[i]
		if c.err != nil {
			break
		}
		for _, p := range []*string{a.Name, a.MRN, a.ParentMRN} {
			if p != nil {
				c.str("an asset name or MRN", *p)
			}
		}
		if a.Description != nil {
			c.text("an asset description", *a.Description)
		}
		if a.Query != nil {
			c.text("an asset query", *a.Query)
		}
		c.str("an asset type", a.Type)
		c.strs("a provider", a.Providers)
		c.strs("a tag", a.Tags)
		c.strs("a glossary term name", a.Terms)
		c.strs("a previous MRN", a.PreviousMRNs)
		c.count("columns on one asset", len(a.Schema), l.MaxColumns, "max_columns")
		for k, v := range a.Schema {
			c.str("a column name", k)
			c.text("a column's schema", v)
		}
		c.metadata(a.Metadata)
		for _, link := range a.ExternalLinks {
			c.str("an external link", link.Name)
			c.str("an external link", link.URL)
		}
	}
	for _, e := range r.Lineage {
		if c.err != nil {
			break
		}
		c.str("a lineage MRN", e.Source)
		c.str("a lineage MRN", e.Target)
		c.str("a lineage MRN", e.JobMRN)
		c.str("a lineage type", e.Type)
		c.count("column edges on one lineage edge", len(e.ColumnLineage), l.MaxColumns, "max_columns")
		for _, col := range e.ColumnLineage {
			c.strs("a column name", col.FromColumns)
			c.str("a column name", col.ToColumn)
			c.text("a column transform", col.Transform)
		}
	}
	for _, d := range r.Documentation {
		c.str("a document's MRN", d.MRN)
		c.str("a document's source", d.Source)
		c.text("a document", d.Content)
	}
	for _, s := range r.Statistics {
		c.str("a statistic's MRN", s.AssetMRN)
		c.str("a statistic's name", s.MetricName)
	}
	for _, t := range r.GlossaryTerms {
		if c.err != nil {
			break
		}
		c.str("a glossary term name", t.Name)
		c.str("a glossary term parent", t.Parent)
		c.text("a glossary definition", t.Definition)
		c.text("a glossary description", t.Description)
		c.strs("a synonym", t.Synonyms)
		c.strs("a tag", t.Tags)
		c.metadata(t.Metadata)
	}
	for _, h := range r.RunHistory {
		if c.err != nil {
			break
		}
		c.str("a run history MRN", h.AssetMRN)
		for _, e := range h.Runs {
			c.str("a run history field", e.RunID)
			c.str("a run history field", e.JobNamespace)
			c.str("a run history field", e.JobName)
			c.str("a run history field", e.EventType)
			c.metadata(e.RunFacets)
			c.metadata(e.JobFacets)
		}
	}
	for _, z := range r.ZoneBindings {
		c.str("a zone binding", z.Provider)
		c.str("a zone binding", z.Host)
		c.str("a zone binding", z.Zone)
	}
	return c.err
}
