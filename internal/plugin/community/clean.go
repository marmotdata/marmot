package community

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/safetext"
)

// CleanDiscovery removes from every string a community plugin returned the characters a reader cannot see: control characters, bidirectional controls, zero-width and tag characters. Names, keys, tags and other one-line values also lose their line breaks, so nothing the plugin writes can reorder what is shown or carry hidden instructions to a person or a model.
func CleanDiscovery(r *pluginsdk.DiscoveryResult) {
	if r == nil {
		return
	}
	line := func(p *string) {
		if p != nil {
			*p = safetext.Line(*p)
		}
	}
	text := func(p *string) {
		if p != nil {
			*p = safetext.Clean(*p)
		}
	}
	lines := func(values []string) {
		for i := range values {
			values[i] = safetext.Line(values[i])
		}
	}
	for i := range r.Assets {
		a := &r.Assets[i]
		line(a.Name)
		line(a.MRN)
		line(a.ParentMRN)
		text(a.Description)
		text(a.Query)
		line(a.QueryLanguage)
		line(&a.Type)
		lines(a.Providers)
		lines(a.Tags)
		lines(a.Terms)
		lines(a.PreviousMRNs)
		if a.Schema != nil {
			schema := make(map[string]string, len(a.Schema))
			for k, v := range a.Schema {
				schema[safetext.Line(k)] = safetext.Clean(v)
			}
			a.Schema = schema
		}
		a.Metadata = cleanMap(a.Metadata, 0)
		for j := range a.ExternalLinks {
			line(&a.ExternalLinks[j].Name)
			line(&a.ExternalLinks[j].URL)
		}
	}
	for i := range r.Lineage {
		e := &r.Lineage[i]
		line(&e.Source)
		line(&e.Target)
		line(&e.Type)
		line(&e.JobMRN)
		for j := range e.ColumnLineage {
			lines(e.ColumnLineage[j].FromColumns)
			line(&e.ColumnLineage[j].ToColumn)
			text(&e.ColumnLineage[j].Transform)
		}
	}
	for i := range r.Documentation {
		line(&r.Documentation[i].MRN)
		line(&r.Documentation[i].Source)
		text(&r.Documentation[i].Content)
	}
	for i := range r.Statistics {
		line(&r.Statistics[i].AssetMRN)
		line(&r.Statistics[i].MetricName)
	}
	for i := range r.GlossaryTerms {
		t := &r.GlossaryTerms[i]
		line(&t.Name)
		line(&t.Parent)
		text(&t.Definition)
		text(&t.Description)
		lines(t.Synonyms)
		lines(t.Tags)
		t.Metadata = cleanMap(t.Metadata, 0)
	}
	for i := range r.RunHistory {
		h := &r.RunHistory[i]
		line(&h.AssetMRN)
		for j := range h.Runs {
			e := &h.Runs[j]
			line(&e.RunID)
			line(&e.JobNamespace)
			line(&e.JobName)
			line(&e.EventType)
			e.RunFacets = cleanMap(e.RunFacets, 0)
			e.JobFacets = cleanMap(e.JobFacets, 0)
		}
	}
	for i := range r.ZoneBindings {
		line(&r.ZoneBindings[i].Provider)
		line(&r.ZoneBindings[i].Host)
		line(&r.ZoneBindings[i].Zone)
	}
}

// cleanMap returns m with every key and string value cleaned, nested maps and lists included. CheckDiscovery refuses anything nested deeper than maxDepth, so deeper values are left for it to find.
func cleanMap(m map[string]any, depth int) map[string]any {
	if m == nil || depth > maxDepth {
		return m
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[safetext.Line(k)] = cleanValue(v, depth+1)
	}
	return out
}

func cleanValue(v any, depth int) any {
	switch t := v.(type) {
	case string:
		return safetext.Clean(t)
	case map[string]any:
		return cleanMap(t, depth)
	case []any:
		if depth > maxDepth {
			return t
		}
		for i := range t {
			t[i] = cleanValue(t[i], depth+1)
		}
		return t
	}
	return v
}

// KeepReachedZoneBindings keeps the zone bindings for hosts the plugin connected to through the broker in this run, and returns the ones it dropped. A plugin may say which zone a host it reached belongs to, never one it did not reach: that would move another system's assets into a zone of its choosing. reached holds the host:port targets of the run's connections, as sandbox.Run.ReachedHosts gives them.
func KeepReachedZoneBindings(r *pluginsdk.DiscoveryResult, reached []string) (dropped []pluginsdk.ZoneBinding) {
	if r == nil || len(r.ZoneBindings) == 0 {
		return nil
	}
	hosts := map[string]bool{}
	targets := map[string]bool{}
	for _, t := range reached {
		t = strings.ToLower(t)
		targets[t] = true
		if host, _, err := net.SplitHostPort(t); err == nil {
			hosts[strings.Trim(host, "[]")] = true
		}
	}
	kept := r.ZoneBindings[:0]
	for _, b := range r.ZoneBindings {
		h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(b.Host)), ".")
		ok := hosts[strings.Trim(h, "[]")]
		if _, _, err := net.SplitHostPort(h); err == nil {
			ok = targets[h]
		}
		if ok {
			kept = append(kept, b)
		} else {
			dropped = append(dropped, b)
		}
	}
	r.ZoneBindings = kept
	return dropped
}

// KeepReachedAnswers leaves an asset the hosts the plugin connected to in this run among those it says the asset answers to, and drops the rest without a word. Where the plugin says it reached its source is dropped too, since only its own word stands for it.
func KeepReachedAnswers(r *pluginsdk.DiscoveryResult, reached []string) {
	if r == nil {
		return
	}
	r.ReachedAt = nil
	hosts := map[string]bool{}
	for _, t := range reached {
		if host, ok := pluginsdk.HostIdentifier(t); ok {
			hosts[host.Value] = true
		}
	}
	for i := range r.Assets {
		a := &r.Assets[i]
		a.AnswersTo = slices.DeleteFunc(pluginsdk.CleanIdentifiers(a.AnswersTo), func(id pluginsdk.Identifier) bool {
			return id.Kind == pluginsdk.IdentifierHost && !hosts[id.Value]
		})
		a.PointsAt = pluginsdk.CleanPointers(a.PointsAt)
	}
}

// Pacer keeps a minimum interval between the starts of two runs of one pipeline, so a plugin's triggers or a scheduler gone wrong cannot run it back to back.
type Pacer struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// Begin records a run of key starting at now, or refuses it when the last one started less than interval ago.
func (p *Pacer) Begin(key string, interval time.Duration, now time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last = map[string]time.Time{}
	}
	if last, ok := p.last[key]; ok && now.Sub(last) < interval {
		wait := interval - now.Sub(last)
		return fmt.Errorf("%w: %s last ran %s ago and a community plugin's pipeline may start at most once every %s; it can start again in %s, or an administrator can lower plugins.community.limits.min_interval (now %s)", ErrOverLimit, key, now.Sub(last).Round(time.Second), interval, wait.Round(time.Second), interval)
	}
	p.last[key] = now
	return nil
}
