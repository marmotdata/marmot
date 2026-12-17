package cmd

import (
	"errors"
	"os"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/spf13/cobra"
)

// sandboxCmd is the launcher of a confined plugin: Marmot starts itself under this name, and the process confines itself and then becomes the plugin. Execute hands over before any command runs, so the launcher reads no configuration and no environment of the host; the command is registered so the name is taken and says what it is when someone runs it by hand.
var sandboxCmd = &cobra.Command{
	Use:                sandbox.LauncherArg,
	Short:              "Start a confined plugin (used by Marmot itself)",
	Hidden:             true,
	DisableFlagParsing: true,
	RunE: func(*cobra.Command, []string) error {
		return errors.New("this command is how Marmot starts a confined plugin and is not meant to be run directly")
	},
}

func init() {
	rootCmd.AddCommand(sandboxCmd)
}

// runSandboxLauncher turns this process into the launcher of a confined plugin when it was started as one. It does not return in that case.
func runSandboxLauncher() {
	if sandbox.IsLauncher(os.Args) {
		sandbox.RunLauncher()
	}
}
