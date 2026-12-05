package plugin

import (
	"sync/atomic"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// FileGuard checks the local file paths in a config before a plugin running
// in this process's care reads them, returning pluginsdk.ValidationErrors
// for those it refuses.
type FileGuard func(meta pluginsdk.Meta, config map[string]any) error

var fileGuard atomic.Pointer[FileGuard]

// SetFileGuard makes every plugin call this process makes check its config
// with g first: Validate, Discover, queries, tools and triggers, whether the
// plugin is compiled in or a process. The server sets one, because its
// sources' settings come from other people and its plugins read files as the
// server; the CLI and runners leave it unset and read whatever their
// operator names. nil removes it.
func SetFileGuard(g FileGuard) {
	if g == nil {
		fileGuard.Store(nil)
		return
	}
	fileGuard.Store(&g)
}

// checkFiles runs the guard, if one is set.
func checkFiles(meta pluginsdk.Meta, config map[string]any) error {
	g := fileGuard.Load()
	if g == nil {
		return nil
	}
	return (*g)(meta, config)
}

// CheckConfigFiles checks a config for a registered plugin, so a source with
// a refused path is turned away when it is saved and not only when it runs.
func CheckConfigFiles(pluginID string, config map[string]any) error {
	if fileGuard.Load() == nil {
		return nil
	}
	entry, err := GetRegistry().Get(pluginID)
	if err != nil {
		return err
	}
	return checkFiles(entry.Meta, config)
}

// sourceMeta is the metadata a guarded call checks a config against.
func sourceMeta(source Source) pluginsdk.Meta {
	if m, ok := source.(interface{ Meta() pluginsdk.Meta }); ok {
		return m.Meta()
	}
	return pluginsdk.Meta{}
}

// checkPluginFiles checks a config for a registered plugin before a call on
// one of its processes.
func checkPluginFiles(pluginID string, config map[string]any) error {
	if fileGuard.Load() == nil {
		return nil
	}
	source, err := registeredSource(pluginID)
	if err != nil {
		return err
	}
	return checkFiles(sourceMeta(source), config)
}
