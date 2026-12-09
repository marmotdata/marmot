package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository interface {
	GetSigningKey(ctx context.Context, key string) (string, error)
	StoreSigningKey(ctx context.Context, key, value string) error
}

type repository struct {
	db *pgxpool.Pool
}

var (
	ErrNotFound = errors.New("key not found")
	ErrDB       = errors.New("database error")
)

func NewPostgresRepository(db *pgxpool.Pool) Repository {
	return &repository{db: db}
}

func (r *repository) GetSigningKey(ctx context.Context, key string) (string, error) {
	var value string
	err := r.db.QueryRow(ctx,
		"SELECT value FROM system_secrets WHERE key = $1",
		key).Scan(&value)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", ErrDB
	}

	return value, nil
}

func (r *repository) StoreSigningKey(ctx context.Context, key, value string) error {
	now := time.Now()
	_, err := r.db.Exec(ctx,
		`INSERT INTO system_secrets (key, value, created_at, updated_at) 
		 VALUES ($1, $2, $3, $3)
		 ON CONFLICT (key) DO UPDATE SET
			 value = EXCLUDED.value,
			 updated_at = EXCLUDED.updated_at`,
		key, value, now)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			return ErrDB
		}
		return ErrDB
	}

	return nil
}

// CreateSigningKey stores a key only if none is stored under that name, and
// reports whether it did. Replicas starting together then agree on the
// first key written instead of each overwriting the last.
func (r *repository) CreateSigningKey(ctx context.Context, key, value string) (bool, error) {
	now := time.Now()
	tag, err := r.db.Exec(ctx,
		`INSERT INTO system_secrets (key, value, created_at, updated_at)
		 VALUES ($1, $2, $3, $3)
		 ON CONFLICT (key) DO NOTHING`,
		key, value, now)
	if err != nil {
		return false, ErrDB
	}
	return tag.RowsAffected() == 1, nil
}

// ReplaceSigningKey replaces a stored key only while it still holds old, and reports whether it did, so replicas rewriting the same key at once do not undo one another.
func (r *repository) ReplaceSigningKey(ctx context.Context, key, old, value string) (bool, error) {
	tag, err := r.db.Exec(ctx,
		`UPDATE system_secrets SET value = $3, updated_at = $4
		 WHERE key = $1 AND value = $2`,
		key, old, value, time.Now())
	if err != nil {
		return false, ErrDB
	}
	return tag.RowsAffected() == 1, nil
}
