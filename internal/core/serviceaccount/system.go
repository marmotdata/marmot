package serviceaccount

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// localRunnerName is what the local runner's account and role are called; a number is added when someone already has one of that name.
const localRunnerName = "local-runner"

// System manages Marmot's own accounts, which the Service hides and refuses to change. Only the code that needs one holds a System, and no route does.
type System struct {
	db   *pgxpool.Pool
	repo *PostgresRepository
}

func NewSystem(db *pgxpool.Pool) *System {
	return &System{db: db, repo: &PostgresRepository{db: db}}
}

// EnsureLocalRunner returns the id of the account the local runner serves as, creating it with a role that holds serve_ingestion and nothing else. An account whose role was changed behind Marmot's back gets it put right.
func (s *System) EnsureLocalRunner(ctx context.Context) (string, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('marmot-system-account'))`); err != nil {
		return "", fmt.Errorf("locking system accounts: %w", err)
	}

	const description = "Runs plugin tools inside Marmot. Marmot manages it."
	roleID, err := ensureNamed(ctx, tx,
		`SELECT id FROM roles WHERE is_system AND deleted_at IS NULL AND name LIKE $1 || '%' ORDER BY created_at LIMIT 1`,
		`INSERT INTO roles (name, description, is_system) VALUES ($1, $2, true) ON CONFLICT DO NOTHING RETURNING id`, description)
	if err != nil {
		return "", fmt.Errorf("ensuring the local runner's role: %w", err)
	}
	accountID, err := ensureNamed(ctx, tx,
		`SELECT id FROM service_accounts WHERE is_system AND deleted_at IS NULL AND name LIKE $1 || '%' ORDER BY created_at LIMIT 1`,
		`INSERT INTO service_accounts (name, description, is_system) VALUES ($1, $2, true) ON CONFLICT DO NOTHING RETURNING id`, description)
	if err != nil {
		return "", fmt.Errorf("ensuring the local runner's account: %w", err)
	}

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`DELETE FROM role_permissions WHERE role_id = $1 AND permission_id NOT IN (SELECT id FROM permissions WHERE name = 'serve_ingestion')`, []any{roleID}},
		{`INSERT INTO role_permissions (role_id, permission_id) SELECT $1, id FROM permissions WHERE name = 'serve_ingestion' ON CONFLICT DO NOTHING`, []any{roleID}},
		{`DELETE FROM service_account_roles WHERE service_account_id = $1 AND role_id <> $2`, []any{accountID, roleID}},
		{`INSERT INTO service_account_roles (service_account_id, role_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, []any{accountID, roleID}},
		{`UPDATE service_accounts SET active = true WHERE id = $1 AND NOT active`, []any{accountID}},
	} {
		if _, err := tx.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			return "", fmt.Errorf("setting the local runner's permissions: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("committing: %w", err)
	}
	return accountID, nil
}

// ensureNamed finds the row or inserts it under the first free name.
func ensureNamed(ctx context.Context, tx pgx.Tx, find, insert, description string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, find, localRunnerName).Scan(&id)
	if err == nil || !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	name := localRunnerName
	for n := 2; n < 100; n++ {
		err := tx.QueryRow(ctx, insert, name, description).Scan(&id)
		if err == nil || !errors.Is(err, pgx.ErrNoRows) {
			return id, err
		}
		name = fmt.Sprintf("%s-%d", localRunnerName, n)
	}
	return "", errors.New("no free name")
}

// RotateKey revokes every key the system account has and returns a new one, the only one that works from here on.
func (s *System) RotateKey(ctx context.Context, accountID string) (string, error) {
	key, hash, err := newAPIKeySecret()
	if err != nil {
		return "", err
	}
	if err := s.RevokeKeys(ctx, accountID); err != nil {
		return "", err
	}
	if err := s.repo.createAPIKey(ctx, accountID, &APIKey{Name: "start", Key: key, Prefix: displayPrefix(key), CreatedAt: time.Now()}, hash, true); err != nil {
		return "", err
	}
	return key, nil
}

// RevokeKeys removes every key a system account has. It leaves other accounts alone.
func (s *System) RevokeKeys(ctx context.Context, accountID string) error {
	if _, err := s.db.Exec(ctx, `
		DELETE FROM service_account_api_keys k USING service_accounts sa
		WHERE sa.id = k.service_account_id AND sa.is_system AND sa.id = $1`, accountID); err != nil {
		return fmt.Errorf("revoking keys: %w", err)
	}
	return nil
}

// ValidateKey returns the system account a key belongs to, and ErrKeyNotFound for anyone else's key.
func (s *System) ValidateKey(ctx context.Context, key string) (*ServiceAccount, error) {
	k, err := s.repo.GetAPIKeyByHash(ctx, key)
	if err != nil {
		return nil, err
	}
	sa, err := s.repo.Get(ctx, k.ServiceAccountID)
	if err != nil {
		return nil, err
	}
	if !sa.IsSystem || !sa.Active {
		return nil, ErrKeyNotFound
	}
	return sa, nil
}
