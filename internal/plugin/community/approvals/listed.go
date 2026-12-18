package approvals

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/pkg/config"
)

// listingMaxAge is how long the public listing last fetched is used before it is read again for a report.
const listingMaxAge = 24 * time.Hour

// ListedPlugin is an enabled community plugin that the public registry lists, as anonymous telemetry reports it.
type ListedPlugin struct {
	ID string
	// Version is empty when the version this server runs is not one the listing offers.
	Version string
}

// publicRegistry reports whether the registry this server reads is the public one, whose listing anyone can read, so that naming a plugin from it says nothing private.
func (m *Manager) publicRegistry() bool {
	public := m.cfg.PublicRegistryURL
	if public == "" {
		public = config.DefaultCommunityRegistryURL
	}
	return strings.TrimSuffix(m.cfg.Settings.RegistryURL, "/") == strings.TrimSuffix(public, "/")
}

// remember keeps the listing last fetched from the public registry.
func (m *Manager) remember(entries []RegistryEntry) {
	if !m.publicRegistry() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listing = entries
	m.listingAt = time.Now()
	m.listingFetched = true
}

// publicListing returns the public listing last fetched, reading it again once it is older than a day; when that fails the older one is used.
func (m *Manager) publicListing(ctx context.Context) []RegistryEntry {
	m.mu.Lock()
	fresh := m.listingFetched && time.Since(m.listingAt) < listingMaxAge
	m.mu.Unlock()
	if !fresh {
		if _, err := m.Listing(ctx); err != nil {
			log.Debug().Err(err).Msg("Could not read the community plugin listing for the telemetry report")
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listing
}

// ListedPlugins returns the enabled community plugins on this server that the public registry's listing names, with the repository the listing names; a plugin approved from an image the listing does not name, or listed only by a registry the operator runs, is never among them.
func (m *Manager) ListedPlugins(ctx context.Context) []ListedPlugin {
	if !m.cfg.Settings.Enabled || !m.publicRegistry() {
		return nil
	}
	records, err := m.store.list(ctx)
	if err != nil || len(records) == 0 {
		return nil
	}
	return listedPlugins(records, m.publicListing(ctx))
}

// listedPlugins keeps the enabled records whose ID and repository match an entry in listing.
func listedPlugins(records []Record, listing []RegistryEntry) []ListedPlugin {
	byID := make(map[string]RegistryEntry, len(listing))
	for _, e := range listing {
		byID[e.ID()] = e
	}
	var out []ListedPlugin
	for _, r := range records {
		if !r.Enabled {
			continue
		}
		e, ok := byID[strings.ToLower(r.ID)]
		if !ok || r.RepositoryID == "" || e.Repository.ID.String() != r.RepositoryID {
			continue
		}
		p := ListedPlugin{ID: e.ID()}
		for _, v := range e.Versions {
			if v.Version == r.Version {
				p.Version = r.Version
				break
			}
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
