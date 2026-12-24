// Package install downloads external Marmot plugins from an OCI
// registry and caches them on disk, where the plugin loader picks them
// up alongside locally installed plugins.
package install

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

// coreManifestJSON pins the core plugin set for this Marmot release. It
// is updated by release tooling when core plugin versions are bumped.
//
//go:embed core_plugins.json
var coreManifestJSON []byte

// Manifest describes a set of plugins and the registry they are
// distributed from.
type Manifest struct {
	// Registry is the OCI registry namespace plugins live under,
	// e.g. ghcr.io/marmotdata/plugins. A plugin's repository is
	// <registry>/<name>.
	Registry string                    `json:"registry"`
	Plugins  map[string]ManifestPlugin `json:"plugins"`
}

// ManifestPlugin pins a single plugin.
type ManifestPlugin struct {
	Version string `json:"version"`
	// Digest is the digest of the plugin's OCI image index for this
	// version (sha256:...). The plugin is always resolved by it, so a
	// re-tagged registry artifact cannot change what runs; a plugin
	// without one is not installed.
	Digest string `json:"digest"`
	// Summary is what the gallery shows of the plugin before it is installed, written from the pinned binary's own metadata by tools/plugin-pin.
	Summary *Summary `json:"summary,omitempty"`
	// Connects names the settings that say where the plugin's source is and who signs in, written with the summary.
	Connects *Connects `json:"connects,omitempty"`
	// Recognises is what the plugin's source is recognised by, copied from plugins/<name>/recognises.json by tools/plugin-pin.
	Recognises *recognise.Declaration `json:"recognises,omitempty"`
}

// Declarations returns what each core plugin is recognised by, by plugin ID. A declaration that breaks the rules is left out alone, so one bad entry never costs the others.
func (m *Manifest) Declarations() map[string]*recognise.Declaration {
	out := map[string]*recognise.Declaration{}
	for name, pin := range m.Plugins {
		if pin.Recognises == nil {
			continue
		}
		if err := pin.Recognises.Check(name); err != nil {
			log.Warn().Err(err).Str("plugin", name).Msg("Nothing is recognised by this plugin's declaration")
			continue
		}
		out[name] = pin.Recognises
	}
	return out
}

// CoreManifest returns the core plugin manifest embedded in this build.
func CoreManifest() (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(coreManifestJSON, &m); err != nil {
		return nil, fmt.Errorf("parsing embedded core plugin manifest: %w", err)
	}
	if m.Registry == "" {
		return nil, fmt.Errorf("embedded core plugin manifest has no registry")
	}
	return &m, nil
}

// CoreNames returns the IDs of every core plugin this release pins, sorted.
func CoreNames() []string {
	m, err := CoreManifest()
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(m.Plugins))
	for name := range m.Plugins {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
