package user

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

// placeholderHash stands in for a stored password hash, made once at the cost real hashes use, so that a sign-in with no password to check still pays for one comparison.
var placeholderHash = sync.OnceValue(func() []byte {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	hash, err := bcrypt.GenerateFromPassword(secret, bcrypt.DefaultCost)
	if err != nil {
		panic(fmt.Sprintf("hashing placeholder password: %v", err))
	}
	return hash
})

// comparePassword checks a password against a hash. Every sign-in goes through it, so that a test can count what each one costs.
var comparePassword = bcrypt.CompareHashAndPassword

// comparePlaceholder does the work of checking a password without anything to check it against, so a sign-in for an unknown, deactivated or password-less account takes as long as a wrong password does.
func comparePlaceholder(password string) {
	_ = comparePassword(placeholderHash(), []byte(password))
}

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
