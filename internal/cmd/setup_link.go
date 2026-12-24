package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/pkg/config"
)

var setupLinkCmd = &cobra.Command{
	Use:   "setup-link",
	Short: "Print a link that sets the first administrator's password",
	Long: `Print a link that sets the first administrator's password. It works once, for 15 minutes, and
ends any link printed before it. Once the password is set, it prints Marmot's address instead.

Run it where the server runs, with the server's configuration.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		config.Quiet = true
		cfg, err := config.Load(cfgFile)
		if err != nil {
			return fmt.Errorf("loading the server's configuration: %w", err)
		}
		db, err := pgxpool.New(cmd.Context(), cfg.BuildDSN())
		if err != nil {
			return fmt.Errorf("connecting to Marmot's database: %w", err)
		}
		defer db.Close()
		line, err := setupLink(cmd.Context(), cfg, db)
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
func setupLink(ctx context.Context, cfg *config.Config, db *pgxpool.Pool) (string, error) {
	setup := user.NewSetup(db)
	if !cfg.SetupLinks() {
		pending, err := setup.Pending(ctx)
		if pending {
			return "", errors.New(setupTurnedOff)
		}
		if err != nil {
			return "", err
		}
		return "", errors.New("this Marmot does not use setup links (auth.setup_link is off): sign in as admin instead")
	}
	// Not localhost, which browsers may take for ::1, where another account on the machine can listen and read the code.
	scheme := "http"
	if cfg.Server.TLS != nil {
		scheme = "https"
	}
	address := strings.TrimRight(cmp.Or(cfg.Server.RootURL, fmt.Sprintf("%s://127.0.0.1:%d", scheme, cfg.Server.Port)), "/")
	code, err := newSetupCode(ctx, setup, cfg.Auth.SetupLink != nil)
	if errors.Is(err, user.ErrSetupDone) {
		return "Marmot is set up. Sign in at " + address, nil
	}
	if err != nil {
		return "", err
	}
	// In the fragment, which browsers do not send, so no server or proxy logs the code.
	return "Open this link to choose your password: " + address + "/setup#" + code, nil
}

const adminFileUnused = "auth.admin_password_file was not used, because it counts only for a new database and this one is already in use"

const setupTurnedOff = "admin has no password, because auth.setup_link was turned off before anyone chose one. Turn it on again and restart Marmot"

const (
	pgUndefinedTable  = "42P01"
	pgUndefinedColumn = "42703"
)

// newSetupCode makes a code. With prepare it first readies the account as the server does when it starts, because someone may ask for a link sooner.
func newSetupCode(ctx context.Context, setup *user.Setup, prepare bool) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		var code string
		var err error
		if prepare {
			err = setup.Prepare(ctx)
		}
		if err == nil {
			code, err = setup.NewCode(ctx)
		}
		var pgErr *pgconn.PgError
		// Until the server has made its tables, which it does in steps
		if !errors.As(err, &pgErr) || (pgErr.Code != pgUndefinedTable && pgErr.Code != pgUndefinedColumn) {
			return code, err
		}
		select {
		case <-ctx.Done():
			return "", errors.New("Marmot has not finished starting. Try again in a moment") //nolint:staticcheck // ST1005: a name
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// prepareSetup readies a server for its first administrator. Only auth.setup_link set to true takes a password away, as nobody asked for that otherwise.
func prepareSetup(ctx context.Context, cfg *config.Config, db *pgxpool.Pool) error {
	setup := user.NewSetup(db)
	if !cfg.SetupLinks() {
		pending, err := setup.Pending(ctx)
		if pending {
			log.Warn().Msg(setupTurnedOff)
		}
		return err
	}
	if cfg.Auth.SetupLink != nil {
		if err := setup.Prepare(ctx); err != nil {
			return err
		}
	}
	pending, err := setup.Pending(ctx)
	if pending {
		log.Info().Msg("Marmot has no password yet. For a link to choose one, run: " + cfg.Auth.SetupLinkCommand)
	}
	return err
}

// hashAdminPassword is the hash of the password in auth.admin_password_file. No error quotes the password.
func hashAdminPassword(file string) (string, error) {
	password, err := crypto.ReadSecretFile(file)
	if err != nil {
		return "", fmt.Errorf("auth.admin_password_file: %w", err)
	}
	if password == "" {
		return "", fmt.Errorf("auth.admin_password_file: the file %s is empty: put the password for admin in it", file)
	}
	// What Windows PowerShell writes, for one, is not what the person would type to sign in.
	if !utf8.ValidString(password) || strings.ContainsFunc(password, func(r rune) bool { return unicode.IsControl(r) || r == '\uFEFF' }) {
		return "", fmt.Errorf("auth.admin_password_file: the file %s is not plain text: save the password on one line without tabs, as UTF-8 without a byte order mark", file)
	}
	hash, err := user.HashFirstPassword(password)
	var invalid *user.InvalidInputError
	if errors.As(err, &invalid) {
		return "", fmt.Errorf("auth.admin_password_file: the password in %s %s", file, invalid.Fields[0].Message)
	}
	return hash, err
}
