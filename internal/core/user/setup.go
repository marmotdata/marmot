package user

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/marmotdata/marmot/internal/store/postgres"
)

// SetupCodeTTL is how long a setup link works.
const SetupCodeTTL = 15 * time.Minute

// SetupOpenFor is how long after its database was made a new Marmot lets whoever opens it first set the first administrator's password without a link.
const SetupOpenFor = 30 * time.Minute

const (
	setupUsername = "admin"
	// setupCodeKey is the system_secrets row holding the hash of the one code that works. Its updated_at is when the code was made.
	setupCodeKey = "setup_code"
	// seededPasswordHash is what the migration that made the first administrator gave it: the hash of a password printed in the docs.
	seededPasswordHash = "$2a$10$x1SOwsT4cwN5NFOnZMri3Ox2RKpdPa/zA8UHUzsFw0X5BHjHVZK22" //nolint:gosec // G101: public since the first release
	// waitingAdmin is the first administrator nobody has set a password for since Prepare.
	waitingAdmin = `username = '` + setupUsername + `' AND active AND must_change_password AND COALESCE(password_hash, '') = ''`
	// otherAdmin is an active administrator who came in another way, such as single sign-on.
	otherAdmin = `SELECT 1 FROM users u JOIN user_roles ur ON ur.user_id = u.id JOIN roles r ON r.id = ur.role_id
		WHERE u.active AND u.username <> '` + setupUsername + `' AND r.name = 'admin'`
)

var (
	// ErrSetupDone means there is nothing to set up: the first administrator has a password.
	ErrSetupDone = errors.New("Marmot is already set up") //nolint:staticcheck // ST1005: a name
	// ErrSetupOtherAdmin means the first administrator still has no password, but somebody else administers Marmot by now, which takes a link too.
	ErrSetupOtherAdmin = errors.New("someone else is an administrator now")
	// ErrSetupCode covers a code that is wrong, used, replaced or too old, without saying which.
	ErrSetupCode = errors.New("the setup link does not work")
	// ErrSetupClosed means the first password can be set only with a link, because the time to do without one is over or never was.
	ErrSetupClosed = errors.New("the first password needs a setup link")
)

// Setup lets whoever opens a new Marmot first, or holds a one-time link, set the first administrator's password, which it starts without unless auth.setup_link is false or a password was given.
type Setup struct {
	db *pgxpool.Pool
}

func NewSetup(db *pgxpool.Pool) *Setup {
	return &Setup{db: db}
}

// Prepare takes the seeded password away, whatever else the account says as nobody chose it, so nobody can sign in before the link is used. Call it before the server listens.
func (s *Setup) Prepare(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `UPDATE users SET password_hash = NULL, must_change_password = true, sessions_invalidated_at = NOW(), updated_at = NOW()
		WHERE username = $1 AND password_hash = $2`, setupUsername, seededPasswordHash)
	if err != nil {
		return fmt.Errorf("removing the first password: %w", err)
	}
	return nil
}

// Pending reports whether the first administrator still has no password.
func (s *Setup) Pending(ctx context.Context) (bool, error) {
	var pending bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE `+waitingAdmin+`)`).Scan(&pending); err != nil {
		return false, fmt.Errorf("checking for the first administrator: %w", err)
	}
	return pending, nil
}

// Alone reports whether the first administrator is the only account that could sign in.
func (s *Setup) Alone(ctx context.Context) (bool, error) {
	var alone bool
	if err := s.db.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM users WHERE active AND username <> $1)`, setupUsername).Scan(&alone); err != nil {
		return false, fmt.Errorf("checking for other accounts: %w", err)
	}
	return alone, nil
}

// AdminMissing reports whether nobody can administer this Marmot yet: the first administrator has no password and no other active account is an administrator.
func (s *Setup) AdminMissing(ctx context.Context) (bool, error) {
	var missing bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE `+waitingAdmin+`) AND NOT EXISTS (`+otherAdmin+`)`).Scan(&missing); err != nil {
		return false, fmt.Errorf("checking for an administrator: %w", err)
	}
	return missing, nil
}

// Open reports how much longer the first password can be set without a link, which is nothing or less once that time is over. known is false when there is no such time: the database is older than this, or somebody administers Marmot already, which ends it for good.
func (s *Setup) Open(ctx context.Context) (left time.Duration, known bool, err error) {
	missing, err := s.AdminMissing(ctx)
	if err != nil {
		return 0, false, err
	}
	if !missing {
		if _, err := s.db.Exec(ctx, `DELETE FROM system_secrets WHERE key = $1`, postgres.SetupOpenKey); err != nil {
			return 0, false, fmt.Errorf("closing the setup page: %w", err)
		}
		return 0, false, nil
	}
	// A time that is still to come was written by a clock that ran ahead, which would keep the page open until then.
	var seconds float64
	err = s.db.QueryRow(ctx, `SELECT CASE WHEN created_at <= NOW() THEN extract(epoch FROM created_at + make_interval(secs => $2) - NOW())::float8 ELSE 0 END FROM system_secrets WHERE key = $1`,
		postgres.SetupOpenKey, SetupOpenFor.Seconds()).Scan(&seconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("checking how long ago the database was made: %w", err)
	}
	return time.Duration(seconds * float64(time.Second)), true, nil
}

// ClaimOpen sets the first administrator's password without a link while Open has time left, and returns the administrator's id. Of two at once one gets ErrSetupDone.
func (s *Setup) ClaimOpen(ctx context.Context, password string) (string, error) {
	// Asked before the password is hashed, which is slow.
	if err := s.whyNotOpen(ctx); err != nil {
		return "", err
	}
	hash, err := HashFirstPassword(password)
	if err != nil {
		return "", err
	}
	var id string
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		spent, err := tx.Exec(ctx, `DELETE FROM system_secrets WHERE key = $1 AND created_at <= NOW() AND created_at > NOW() - make_interval(secs => $2)`, postgres.SetupOpenKey, SetupOpenFor.Seconds())
		if err != nil {
			return fmt.Errorf("closing the setup page: %w", err)
		}
		if spent.RowsAffected() == 0 {
			return ErrSetupClosed
		}
		id, err = setFirstPassword(ctx, tx, hash, waitingAdmin+` AND NOT EXISTS (`+otherAdmin+`)`)
		return err
	})
	// Whether somebody chose the password meanwhile or came in as another administrator
	if errors.Is(err, ErrSetupClosed) || errors.Is(err, ErrSetupDone) {
		if why := s.whyNotOpen(ctx); why != nil {
			return "", why
		}
	}
	return id, err
}

// whyNotOpen is nil while the first password can be set without a link.
func (s *Setup) whyNotOpen(ctx context.Context) error {
	left, _, err := s.Open(ctx)
	if err != nil || left > 0 {
		return err
	}
	missing, err := s.AdminMissing(ctx)
	if err != nil {
		return err
	}
	if missing {
		return ErrSetupClosed
	}
	pending, err := s.Pending(ctx)
	if err != nil {
		return err
	}
	if pending {
		return ErrSetupOtherAdmin
	}
	return ErrSetupDone
}

// givenCounts is a first administrator whose password whoever runs Marmot may still give: one with the documented password, which everybody knows, or one without any while nobody else is an administrator.
const givenCounts = `username = '` + setupUsername + `' AND active AND (password_hash = '` + seededPasswordHash + `' OR (` + waitingAdmin + ` AND NOT EXISTS (` + otherAdmin + `)))`

// Given is what became of the password that whoever runs Marmot gave.
type Given int

const (
	// GivenSet means that the first administrator had no password.
	GivenSet Given = iota + 1
	// GivenOverDocumented means that they still had the one in the docs.
	GivenOverDocumented
	// GivenHasPassword means that it was left out, because somebody chose one.
	GivenHasPassword
	// GivenOtherAdmin means that it was left out, because somebody else is an administrator.
	GivenOtherAdmin
	// GivenNoAccount means that it was left out, because there is no active account of that name.
	GivenNoAccount
)

// SetGiven sets the password that whoever runs Marmot gave, whose hash is asked for only when it counts, which it never does over a password somebody chose.
func (s *Setup) SetGiven(ctx context.Context, hash func() (string, error)) (Given, error) {
	var documented bool
	err := s.db.QueryRow(ctx, `SELECT COALESCE(password_hash, '') <> '' FROM users WHERE `+givenCounts).Scan(&documented)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.whyNotGiven(ctx)
	}
	if err != nil {
		return 0, fmt.Errorf("checking for the first administrator: %w", err)
	}
	given, err := hash()
	if err != nil {
		return 0, err
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Before the account, as ClaimOpen does.
		if _, err := tx.Exec(ctx, `DELETE FROM system_secrets WHERE key = $1`, postgres.SetupOpenKey); err != nil {
			return fmt.Errorf("closing the setup page: %w", err)
		}
		_, err := setFirstPassword(ctx, tx, given, givenCounts)
		return err
	})
	switch {
	case errors.Is(err, ErrSetupDone):
		return s.whyNotGiven(ctx)
	case err != nil:
		return 0, err
	case documented:
		return GivenOverDocumented, nil
	}
	return GivenSet, nil
}

func (s *Setup) whyNotGiven(ctx context.Context) (Given, error) {
	var hasPassword bool
	err := s.db.QueryRow(ctx, `SELECT COALESCE(password_hash, '') <> '' FROM users WHERE username = $1 AND active`, setupUsername).Scan(&hasPassword)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return GivenNoAccount, nil
	case err != nil:
		return 0, fmt.Errorf("checking for the first administrator: %w", err)
	case hasPassword:
		return GivenHasPassword, nil
	}
	return GivenOtherAdmin, nil
}

// setFirstPassword gives the first administrator a password if they still match where, and returns their id.
func setFirstPassword(ctx context.Context, tx pgx.Tx, hash, where string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `UPDATE users SET password_hash = $1, must_change_password = false, sessions_invalidated_at = $2, updated_at = $2
		WHERE `+where+` RETURNING id`, hash, time.Now()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrSetupDone
	}
	if err != nil {
		return "", fmt.Errorf("setting the first password: %w", err)
	}
	return id, nil
}

// NewCode makes a code that works once within SetupCodeTTL and ends the one before it. Only its hash is stored.
func (s *Setup) NewCode(ctx context.Context) (string, error) {
	pending, err := s.Pending(ctx)
	if err != nil {
		return "", err
	}
	if !pending {
		return "", ErrSetupDone
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", fmt.Errorf("making a setup code: %w", err)
	}
	code := base64.RawURLEncoding.EncodeToString(secret)
	if _, err := s.db.Exec(ctx, `INSERT INTO system_secrets (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, setupCodeKey, hashSetupCode(code)); err != nil {
		return "", fmt.Errorf("saving the setup code: %w", err)
	}
	return code, nil
}

// codeWorks matches the row of a code that can still be used, given the row's key, the code's hash and SetupCodeTTL in seconds.
const codeWorks = `key = $1 AND value = $2 AND updated_at > NOW() - make_interval(secs => $3)`

// Claim sets the first administrator's password and spends the code, and returns the administrator's id. A password that is refused leaves the code working.
func (s *Setup) Claim(ctx context.Context, code, password string) (string, error) {
	pending, err := s.Pending(ctx)
	if err != nil {
		return "", err
	}
	if !pending {
		return "", ErrSetupDone
	}
	args := []any{setupCodeKey, hashSetupCode(code), SetupCodeTTL.Seconds()}
	var works bool
	// Asked before the password is hashed, which is slow, so that wrong codes cost the server next to nothing.
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM system_secrets WHERE `+codeWorks+`)`, args...).Scan(&works); err != nil {
		return "", fmt.Errorf("checking the setup code: %w", err)
	}
	if !works {
		return "", ErrSetupCode
	}
	hash, err := HashFirstPassword(password)
	if err != nil {
		return "", err
	}

	var id string
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Of two claims at once the second waits here and then finds the row gone.
		spent, err := tx.Exec(ctx, `DELETE FROM system_secrets WHERE `+codeWorks, args...)
		if err != nil {
			return fmt.Errorf("spending the setup code: %w", err)
		}
		if spent.RowsAffected() == 0 {
			return ErrSetupCode
		}
		// Before the account, in the order ClaimOpen takes them, so that the two cannot block each other.
		if _, err := tx.Exec(ctx, `DELETE FROM system_secrets WHERE key = $1`, postgres.SetupOpenKey); err != nil {
			return fmt.Errorf("closing the setup page: %w", err)
		}
		id, err = setFirstPassword(ctx, tx, hash, waitingAdmin)
		return err
	})
	return id, err
}

func hashSetupCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// HashFirstPassword is the hash to store for the first administrator's password, or an InvalidInputError for one that cannot be used.
func HashFirstPassword(password string) (string, error) {
	if len([]rune(password)) < 8 {
		return "", &InvalidInputError{Fields: []FieldError{{Field: "new_password", Message: "must be at least 8 characters"}}}
	}
	// All that bcrypt takes. A letter with an accent counts for two or more.
	if len(password) > 72 {
		return "", &InvalidInputError{Fields: []FieldError{{Field: "new_password", Message: "must be at most 72 bytes"}}}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hashing password: %w", err)
	}
	return string(hash), nil
}
