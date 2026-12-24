package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

var setupLinkCmd = &cobra.Command{
	Use:   "setup-link",
	Short: "Print a link that sets the first administrator's password",
	Long: `Print a link that sets the first administrator's password. It works once, for 15 minutes, and
ends any link printed before it. Once the password is set, it prints Marmot's address instead.

Run it where the server runs, with the server's configuration. For the quick start:

  ` + user.SetupLinkCommand,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		config.Quiet = true
		cfg, err := config.Load(cfgFile)
		if err != nil {
			return fmt.Errorf("loading the server's configuration: %w", err)
		}
		if !cfg.Auth.SetupLink {
			return errors.New("this Marmot does not use setup links (auth.setup_link is off): sign in as admin instead")
		}
		db, err := pgxpool.New(cmd.Context(), cfg.BuildDSN())
		if err != nil {
			return fmt.Errorf("connecting to Marmot's database: %w", err)
		}
		defer db.Close()
		line, err := setupLink(cmd.Context(), cfg, user.NewSetup(db))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), line)
		return err
	},
}

func init() {
	rootCmd.AddCommand(setupLinkCmd)
}

// setupLink is the one line to print: the link, or where to sign in once the password is set.
func setupLink(ctx context.Context, cfg *config.Config, setup *user.Setup) (string, error) {
	address := strings.TrimRight(cmp.Or(cfg.Server.RootURL, fmt.Sprintf("http://localhost:%d", cfg.Server.Port)), "/")
	code, err := setup.NewCode(ctx)
	if errors.Is(err, user.ErrSetupDone) {
		return "Marmot is set up. Sign in at " + address, nil
	}
	if err != nil {
		return "", err
	}
	// In the fragment, which browsers do not send, so no server or proxy logs the code.
	return "Open this link to choose your password: " + address + "/setup#" + code, nil
}

// prepareSetup readies a server that is set up with a link. Without the setting it does nothing.
func prepareSetup(ctx context.Context, cfg *config.Config, db *pgxpool.Pool) error {
	if !cfg.Auth.SetupLink {
		return nil
	}
	setup := user.NewSetup(db)
	if err := setup.Prepare(ctx); err != nil {
		return err
	}
	pending, err := setup.Pending(ctx)
	if pending {
		log.Info().Msg("Marmot has no password yet. For a link to choose one, run: " + user.SetupLinkCommand)
	}
	return err
}
