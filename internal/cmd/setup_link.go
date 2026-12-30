package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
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

// These follow the name of the setting.
const (
	passwordUnusedHas   = " was not used, because admin already has a password"                          //nolint:gosec // G101: a sentence, not a credential
	passwordUnusedOther = " was not used, because somebody else is an administrator already"             //nolint:gosec // G101: a sentence, not a credential
	passwordUnusedNone  = " was not used, because there is no active user admin to give the password to" //nolint:gosec // G101: a sentence, not a credential
)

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

// setGivenPassword takes a password that was given only after the database was made. setting names it in the log.
func setGivenPassword(ctx context.Context, db *pgxpool.Pool, setting string, hash func() (string, error)) error {
	given, err := user.NewSetup(db).SetGiven(ctx, hash)
	if err != nil {
		return err
	}
	switch given {
	case user.GivenOverDocumented:
		log.Warn().Msg("admin still had the password from the documentation and now has the one in " + setting + ". Whoever was signed in as admin has to sign in again")
	case user.GivenSet:
		log.Info().Msg("admin had no password yet and now has the one in " + setting)
	case user.GivenHasPassword:
		log.Info().Msg(setting + passwordUnusedHas)
	case user.GivenOtherAdmin:
		log.Info().Msg(setting + passwordUnusedOther)
	case user.GivenNoAccount:
		log.Info().Msg(setting + passwordUnusedNone)
	}
	return nil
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
	if err != nil || !pending {
		return err
	}
	if cfg.FirstVisitorSetup() {
		left, _, err := setup.Open(ctx)
		if err != nil {
			return err
		}
		if left > 0 {
			log.Warn().Msgf("Marmot has no password yet. For the next %s whoever opens it first chooses the password of admin, without a link", minutes(left))
		}
	}
	log.Info().Msg("Marmot has no password yet. For a link to choose one, run: " + cfg.Auth.SetupLinkCommand)
	return nil
}

const passwordVariable = "MARMOT_AUTH_ADMIN_PASSWORD" //nolint:gosec // G101: the name of a variable, not a credential

// firstPassword is the setting that gives the first administrator's password and what hashes it, or nil when none does.
func firstPassword(cfg *config.Config) (setting string, hash func() (string, error)) {
	if value, set := os.LookupEnv(passwordVariable); set && strings.TrimRight(value, "\r\n") == "" {
		log.Warn().Msg(passwordVariable + " is empty, which counts as not set")
	}
	if file := cfg.Auth.AdminPasswordFile; file != "" {
		return "auth.admin_password_file", func() (string, error) { return hashAdminPassword(file) }
	}
	if cfg.Auth.AdminPassword != "" {
		const setting = "auth.admin_password"
		return setting, func() (string, error) {
			if !plainText(cfg.Auth.AdminPassword) {
				return "", errors.New(setting + ": the password is not plain text: put it on one line without tabs")
			}
			return hashChosenPassword(cfg.Auth.AdminPassword, setting+": the password")
		}
	}
	return "", nil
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
	if !plainText(password) {
		return "", fmt.Errorf("auth.admin_password_file: the file %s is not plain text: save the password on one line without tabs, as UTF-8 without a byte order mark", file)
	}
	return hashChosenPassword(password, "auth.admin_password_file: the password in "+file)
}

// plainText reports whether a password is what the person would type to sign in, which what Windows PowerShell writes to a file, for one, is not.
func plainText(password string) bool {
	return utf8.ValidString(password) && !strings.ContainsFunc(password, func(r rune) bool { return unicode.IsControl(r) || r == '\uFEFF' })
}

// hashChosenPassword hashes a password. what names it in an error, which never quotes it.
func hashChosenPassword(password, what string) (string, error) {
	hash, err := user.HashFirstPassword(password)
	var invalid *user.InvalidInputError
	if errors.As(err, &invalid) {
		return "", fmt.Errorf("%s %s", what, invalid.Fields[0].Message)
	}
	return hash, err
}

// minutes rounds up, in words.
func minutes(d time.Duration) string {
	if n := int(math.Ceil(d.Minutes())); n > 1 {
		return fmt.Sprintf("%d minutes", n)
	}
	return "minute"
}
