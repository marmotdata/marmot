package updates

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/install"
)

// Where a catalog entry comes from.
const (
	// CatalogRelease is a plugin this Marmot release pins.
	CatalogRelease = "release"
	// CatalogIndex is a plugin released after this Marmot that the signed index lists for it.
	CatalogIndex = "index"
)

// CatalogEntry is a core plugin Marmot can install, whether or not it is installed yet.
type CatalogEntry struct {
	ID string
	// Source is CatalogRelease or CatalogIndex.
	Source string
	// Summary is what the gallery shows; nil for a plugin from the index whose metadata has not been read yet.
	Summary *install.Summary
	// Installed reports whether the plugin is in the installed set.
	Installed bool
	// Unavailable says why this server cannot install the plugin, empty when it can.
	Unavailable string
	// Error is this replica's last failure installing or switching the plugin.
	Error string
}

// summaries caches the display data of plugins from the index, by image digest, which never changes for a digest.
type summaries struct {
	mu      sync.Mutex
	byDig   map[string]install.Summary
	pending map[string]bool
	failed  map[string]time.Time
}

// summaryRetry is how long a failed metadata fetch waits before it is tried again.
const summaryRetry = 10 * time.Minute

// Catalog lists every core plugin Marmot can install: those this release pins, with the summaries built into it, and those released since that the signed index lists for this Marmot, whose summaries are read from each release's attached metadata in the background.
func (m *Manager) Catalog(ctx context.Context) ([]CatalogEntry, error) {
	if err := m.Load(ctx); err != nil {
		return nil, err
	}
	host := plugin.HostVersion()
	opts := m.InstallOptions()

	m.mu.RLock()
	entries := make([]CatalogEntry, 0, len(m.manifest.Plugins))
	for name, pin := range m.manifest.Plugins {
		e := CatalogEntry{ID: name, Source: CatalogRelease, Summary: pin.Summary, Installed: m.installed[name], Error: m.errs[name]}
		want, _ := m.effectiveLocked(name)
		e.Unavailable = unavailable(opts, name, want.Version, pin.Version)
		entries = append(entries, e)
	}
	var fetch []indexPlugin
	if m.idx != nil {
		for name, p := range m.idx.Plugins {
			if _, pinned := m.manifest.Plugins[name]; pinned || plugin.ValidateCoreID(name) != nil {
				continue
			}
			latest, ok := p.Latest(host)
			if !ok {
				continue
			}
			e := CatalogEntry{ID: name, Source: CatalogIndex, Installed: m.installed[name], Error: m.errs[name]}
			want, _ := m.effectiveLocked(name)
			if want.Version == "" {
				want.Version = latest.Version
			}
			e.Unavailable = unavailable(opts, name, want.Version, "")
			if s, ok := m.cachedSummary(latest.Digest); ok {
				e.Summary = &s
			} else if !opts.Offline {
				fetch = append(fetch, indexPlugin{name: name, digest: latest.Digest})
			}
			entries = append(entries, e)
		}
	}
	m.mu.RUnlock()

	for _, f := range fetch {
		m.fetchSummary(f)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	return entries, nil
}

type indexPlugin struct{ name, digest string }

// unavailable says why a plugin cannot be installed here, which is only when downloads are off and neither the version it should run at nor the release's is cached.
func unavailable(opts install.Options, name, version, release string) string {
	if !opts.Offline || install.HasLocalOverride(name) || install.Cached(opts, name, version) || (release != "" && install.Cached(opts, name, release)) {
		return ""
	}
	return fmt.Sprintf("%s is not in the plugins directory or the cache, and this server does not download plugins", name)
}

func (m *Manager) cachedSummary(digest string) (install.Summary, bool) {
	m.sums.mu.Lock()
	defer m.sums.mu.Unlock()
	s, ok := m.sums.byDig[digest]
	return s, ok
}

// fetchSummary reads a plugin's summary from its release's metadata in the background, once at a time per digest, waiting a while after a failure.
func (m *Manager) fetchSummary(f indexPlugin) {
	m.sums.mu.Lock()
	if m.sums.byDig == nil {
		m.sums.byDig, m.sums.pending, m.sums.failed = map[string]install.Summary{}, map[string]bool{}, map[string]time.Time{}
	}
	if m.sums.pending[f.digest] || time.Since(m.sums.failed[f.digest]) < summaryRetry {
		m.sums.mu.Unlock()
		return
	}
	m.sums.pending[f.digest] = true
	m.sums.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		var s install.Summary
		err := fault.Try(fault.About{"plugin": f.name}, "Reading a plugin's metadata failed", func() (err error) {
			s, err = m.readSummary(ctx, m.InstallOptions(), f.name, f.digest)
			return err
		})
		m.sums.mu.Lock()
		defer m.sums.mu.Unlock()
		delete(m.sums.pending, f.digest)
		if err != nil {
			m.sums.failed[f.digest] = time.Now()
			log.Warn().Err(err).Str("plugin", f.name).Msg("Failed to read a plugin's metadata for the gallery")
			return
		}
		m.sums.byDig[f.digest] = s
	}()
}
