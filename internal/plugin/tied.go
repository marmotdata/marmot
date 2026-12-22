package plugin

import (
	"crypto/subtle"
	"fmt"
	"os"
	"os/exec"
	"sync/atomic"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// tiePluginsToProcess is set by TiePluginsToProcess.
var tiePluginsToProcess atomic.Bool

// TiePluginsToProcess makes every core plugin this process starts from here on die with it, even when it is killed outright and can stop nothing itself. Only Linux can do that for a single process; elsewhere it changes nothing about when a plugin ends, and whoever supervises this process stops its process group instead.
func TiePluginsToProcess() { tiePluginsToProcess.Store(true) }

// tiedCommand is the command the SDK would build for the binary, with the tie added. A core plugin is not sandboxed: it runs as Marmot's own user, so one that has been taken over can change any file that user can, the local runner's policy file among them. Marmot's own approval rules still hold then. The SDK checks the checksum and leaves out Marmot's own settings only for a command it builds itself, so both are done here.
func (b Binary) tiedCommand() (*exec.Cmd, error) {
	sum, err := pluginsdk.HashBinary(b.Path)
	if err != nil {
		return nil, err
	}
	if len(b.SHA256) == 0 || subtle.ConstantTimeCompare(sum, b.SHA256) != 1 {
		return nil, fmt.Errorf("plugin binary %s changed since it was loaded", b.Path)
	}
	cmd := exec.Command(b.Path) //nolint:gosec // G204: a binary Marmot registered, checked against its checksum above
	cmd.Env = EnvForPlugins(os.Environ())
	tieToParent(cmd)
	return cmd, nil
}
