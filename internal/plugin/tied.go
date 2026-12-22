package plugin

import (
	"crypto/subtle"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// tiePluginsToProcess is set by TiePluginsToProcess.
var tiePluginsToProcess atomic.Bool

// TiePluginsToProcess makes every core plugin this process starts from here on die with it, even when it is killed outright and can stop nothing itself. Only Linux can do that for a single process; elsewhere it changes nothing about when a plugin ends, and whoever supervises this process stops its process group instead.
func TiePluginsToProcess() { tiePluginsToProcess.Store(true) }

// tiedCommand is the command the SDK would build for the binary, with the tie added. The SDK checks the checksum and leaves out Marmot's own settings only for a command it builds itself, so both are done here.
func (b Binary) tiedCommand() (*exec.Cmd, error) {
	sum, err := pluginsdk.HashBinary(b.Path)
	if err != nil {
		return nil, err
	}
	if len(b.SHA256) == 0 || subtle.ConstantTimeCompare(sum, b.SHA256) != 1 {
		return nil, fmt.Errorf("plugin binary %s changed since it was loaded", b.Path)
	}
	cmd := exec.Command(b.Path) //nolint:gosec // G204: a binary Marmot registered, checked against its checksum above
	cmd.Env = WithoutMarmotEnv(os.Environ())
	tieToParent(cmd)
	return cmd, nil
}

// WithoutMarmotEnv drops MARMOT_ variables from env: they configure the server, such as its encryption key and database password, and nothing it starts has any business reading them. This only keeps them from being handed over: what stops a plugin looking for them in the server itself is sandbox.HideMemory, on Linux.
func WithoutMarmotEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(strings.ToUpper(kv), "MARMOT_") {
			out = append(out, kv)
		}
	}
	return out
}
