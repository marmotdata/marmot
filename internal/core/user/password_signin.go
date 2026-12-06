package user

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PasswordSignInAvailable reports whether the person can sign in with a password today: they are active, have a password, and password sign-in is on for them. It is what a confirm-it's-you prompt offers, so it follows Authenticate's rules exactly.
func (s *service) PasswordSignInAvailable(ctx context.Context, userID string) (bool, error) {
	u, err := s.repo.GetUser(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("getting user: %w", err)
	}
	if !u.Active {
		return false, nil
	}
	has, err := s.repo.HasPassword(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("checking password: %w", err)
	}
	if !has {
		return false, nil
	}
	return s.SignInSettings(ctx).AllowPasswordSignIn || isAdmin(u), nil
}

// HasPassword reports whether the user has a password set. Someone created by single sign-on has none.
func (r *PostgresRepository) HasPassword(ctx context.Context, userID string) (bool, error) {
	var has bool
	err := r.db.QueryRow(ctx,
		"SELECT COALESCE(password_hash, '') <> '' FROM users WHERE id = $1",
		userID,
	).Scan(&has)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrUserNotFound
	}
	if err != nil {
		return false, fmt.Errorf("reading password: %w", err)
	}
	return has, nil
}
