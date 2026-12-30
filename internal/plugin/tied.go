package plugin

import (
	"context"
	"crypto/subtle"
	"fmt"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/go-hclog"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// No core plugin runs on once allPlugins ends. started holds those that have come up, of which one that has ended is dropped when the next starts, and starting counts those that have not.
var (
	allPlugins, endAll = context.WithCancel(context.Background())
	started            sync.Map
	starting           atomic.Int32
)

// EndPlugins kills every core plugin that still runs and lets no more start, for a process about to exit. Whoever started one ends it otherwise. A plugin is not asked first, as one that hangs would never answer, and is given up on after a second.
func EndPlugins() {
	// That they were killed is no news here.
	pluginLogger.SetLevel(hclog.Off)
	endAll()
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline) && anyPlugin(); {
		time.Sleep(5 * time.Millisecond)
	}
}

func anyPlugin() bool {
	runs := starting.Load() > 0
	started.Range(func(p, _ any) bool {
		runs = runs || !p.(*pluginsdk.PluginProcess).Exited()
		return !runs
	})
	return runs
}

// tiedCommand is the command the SDK would build for the binary, with one thing added: on Linux the kernel ends the plugin when this process dies, however it dies. Elsewhere a plugin built with SDK v0.1.5 or later sees by itself that its host is gone, and an older one stays when the host is killed, or ends on a signal that it does not listen for, or not yet. A core plugin is not sandboxed: it runs as Marmot's own user, so one that has been taken over can change any file that user can, the local runner's policy file among them. Marmot's own approval rules still hold then. The SDK checks the checksum and leaves out Marmot's own settings only for a command it builds itself, so both are done here.
func (b Binary) tiedCommand() (*exec.Cmd, error) {
	sum, err := pluginsdk.HashBinary(b.Path)
	if err != nil {
		return nil, err
	}
	if len(b.SHA256) == 0 || subtle.ConstantTimeCompare(sum, b.SHA256) != 1 {
		return nil, fmt.Errorf("plugin binary %s changed since it was loaded", b.Path)
	}
	cmd := exec.CommandContext(allPlugins, b.Path) //nolint:gosec // G204: a binary Marmot registered, checked against its checksum above
	cmd.Env = environment()
	tieToParent(cmd)
	return cmd, nil
}
