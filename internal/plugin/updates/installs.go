package updates

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/install"
)

// PreinstallAll in plugins.preinstall installs every plugin this release pins.
const PreinstallAll = "all"

// InstalledNames returns the core plugins this Marmot has installed, sorted.
func (m *Manager) InstalledNames() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.installed))
	for name := range m.installed {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Installed reports whether a core plugin is in the installed set, as this replica last read it.
func (m *Manager) Installed(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.installed[name]
}

// Preinstall adds the plugins plugins.preinstall names to the installed set, so every replica downloads them at startup; "all" names every plugin this release pins. Call it after Load and before plugins are installed.
func (m *Manager) Preinstall(ctx context.Context, ids []string) error {
	var names []string
	for _, id := range ids {
		if id == PreinstallAll {
			names = append(names, install.CoreNames()...)
			continue
		}
		names = append(names, id)
	}
	var errs []error
	for _, name := range names {
		m.mu.RLock()
		done := m.installed[name]
		known := m.knownLocked(name)
		m.mu.RUnlock()
		if done {
			continue
		}
		if !known {
			errs = append(errs, fmt.Errorf("plugins.preinstall names %q: %w", name, ErrUnknownPlugin))
			continue
		}
		if _, err := m.store.addInstall(ctx, name, SourcePreinstall, "config"); err != nil {
			return err
		}
		m.mu.Lock()
		m.installed[name] = true
		m.mu.Unlock()
	}
	return errors.Join(errs...)
}

// knownLocked reports whether name is a core plugin Marmot can install: one this release pins, or one the signed index lists with a version for this Marmot.
func (m *Manager) knownLocked(name string) bool {
	if plugin.IsCommunityID(name) || plugin.ValidateCoreID(name) != nil {
		return false
	}
	if _, ok := m.manifest.Plugins[name]; ok {
		return true
	}
	if m.idx == nil {
		return false
	}
	_, ok := m.idx.Plugins[name].Latest(plugin.HostVersion())
	return ok
}

// compiledIn reports whether a plugin is compiled into this Marmot binary rather than installed from a plugin binary: registered with a source of its own, not pinned by this release and not a community plugin. Such a plugin is always installed, never downloaded or recorded, and cannot be removed.
func (m *Manager) compiledIn(name string) bool {
	if plugin.IsCommunityID(name) || plugin.ValidateCoreID(name) != nil {
		return false
	}
	if _, pinned := m.manifest.Plugins[name]; pinned {
		return false
	}
	entry, err := plugin.GetRegistry().Get(name)
	if err != nil {
		return false
	}
	_, external := entry.Source.(*plugin.ExternalSource)
	return !external
}

// EnsureInstalled makes sure a core plugin is installed and registered on this replica, recording it in the installed set so every replica has it. It is the one path every install takes: saving, validating or testing a pipeline, a scheduled run, the operator and the install route. Calling it again, or on several replicas at once, is safe. A plugin in the local plugins directory or compiled into Marmot always counts as installed. With downloads turned off it succeeds only for a cached plugin and otherwise returns an error wrapping install.ErrNotCached.
func (m *Manager) EnsureInstalled(ctx context.Context, name, source, by string) error {
	if plugin.IsCommunityID(name) || plugin.ValidateCoreID(name) != nil {
		return ErrUnknownPlugin
	}
	if install.HasLocalOverride(name) || m.compiledIn(name) {
		return nil
	}
	m.mu.RLock()
	done := m.installed[name] && m.loaded[name] != ""
	m.mu.RUnlock()
	if done {
		if _, err := plugin.GetRegistry().Get(name); err == nil {
			return nil
		}
	}

	lock := m.lockFor(name)
	lock.Lock()
	defer lock.Unlock()

	// Fresh rows and index, since another replica may have installed the plugin or moved its version.
	if err := m.Load(ctx); err != nil {
		return err
	}
	m.mu.RLock()
	known := m.knownLocked(name)
	_, pinned := m.manifest.Plugins[name]
	_, chosen := m.desired[name]
	idx := m.idx
	m.mu.RUnlock()
	if !known {
		return ErrUnknownPlugin
	}
	// A plugin released after this Marmot has no pin of its own, so it runs the newest version the signed index offers this Marmot, kept like any version chosen since.
	if !pinned && !chosen {
		v, _ := idx.Plugins[name].Latest(plugin.HostVersion())
		if err := m.put(ctx, name, v, OriginAuto, by); err != nil {
			return err
		}
	}

	added, err := m.store.addInstall(ctx, name, source, by)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.installed[name] = true
	m.mu.Unlock()

	if err := m.switchLocked(ctx, name); err != nil {
		// An install that never worked is not kept, so other replicas do not keep trying it; one another caller recorded stays for them to retry.
		if added {
			if rmErr := m.store.removeInstall(ctx, name, true); rmErr != nil {
				log.Warn().Err(rmErr).Str("plugin", name).Msg("Failed to forget a plugin that could not be installed")
			}
			m.mu.Lock()
			delete(m.installed, name)
			m.mu.Unlock()
		}
		return err
	}
	if added {
		log.Info().Str("plugin", name).Str("source", source).Str("by", by).Msg("Plugin installed")
	}
	return nil
}

// Remove takes a core plugin out of the installed set, unregisters it and deletes its cached binaries, so replicas stop downloading it. It fails with ErrInUse while a pipeline uses the plugin. A plugin that plugins.preinstall names is installed again at the next start.
func (m *Manager) Remove(ctx context.Context, name, by string) error {
	if plugin.IsCommunityID(name) || plugin.ValidateCoreID(name) != nil {
		return ErrUnknownPlugin
	}
	if install.HasLocalOverride(name) {
		return ErrLocalOverride
	}
	if m.compiledIn(name) {
		return ErrCompiledIn
	}
	m.mu.RLock()
	known := m.installed[name] || m.knownLocked(name)
	m.mu.RUnlock()
	if !known {
		return ErrUnknownPlugin
	}
	lock := m.lockFor(name)
	lock.Lock()
	defer lock.Unlock()

	if err := m.store.removeInstall(ctx, name, false); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.installed, name)
	m.mu.Unlock()
	m.unload(name)
	log.Info().Str("plugin", name).Str("by", by).Msg("Plugin removed")
	return nil
}

// drop unloads a plugin another replica removed, once the installed set confirms it is gone.
func (m *Manager) drop(ctx context.Context, name string) {
	lock := m.lockFor(name)
	lock.Lock()
	defer lock.Unlock()
	still, err := m.store.installed(ctx, name)
	if err != nil || still {
		return
	}
	m.unload(name)
}

// unload unregisters a core plugin on this replica and deletes its cached binaries. The plugin's lock must be held.
func (m *Manager) unload(name string) {
	plugin.GetRegistry().RemoveCore(name)
	m.mu.Lock()
	delete(m.loaded, name)
	delete(m.errs, name)
	m.mu.Unlock()
	if err := install.RemoveCached(m.InstallOptions(), name); err != nil {
		log.Warn().Err(err).Str("plugin", name).Msg("Failed to delete a removed plugin's cached binaries")
	}
}
