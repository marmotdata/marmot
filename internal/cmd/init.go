package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/marmotdata/marmot/internal/crypto"
)

// initCmd is what the quick-start Compose file runs before the database first starts, so nobody has to think of a password.
var initCmd = &cobra.Command{
	Use:    "init <database-password-file>",
	Short:  "Make the file with a random database password, unless it is there (used by the quick-start Compose file)",
	Args:   cobra.ExactArgs(1),
	Hidden: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		created, err := crypto.EnsureSecretFile(args[0])
		if err != nil {
			return fmt.Errorf("the database password: %w", err)
		}
		if created {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Made a database password in %s\n", args[0])
		}
		return err
	},
}

func init() {
	rootCmd.AddCommand(initCmd)
}
