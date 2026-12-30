package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/marmotdata/marmot/internal/core/user"
)

var ErrUserInactive = errors.New("user account is inactive")

var ErrSessionRevoked = errors.New("session revoked")

// Resolver converts validated JWT claims to a Principal.
type Resolver interface {
	Resolve(ctx context.Context, claims *Claims) (Principal, error)
}

type userResolver struct {
	users    user.Service
	audience AudienceResolver
}

// ResolverOption configures a Resolver.
type ResolverOption func(*userResolver)

// WithAudience says what a channel's audience may do. Without it a chat token for a channel is refused.
func WithAudience(a AudienceResolver) ResolverOption {
	return func(r *userResolver) { r.audience = a }
}

func NewResolver(users user.Service, opts ...ResolverOption) Resolver {
	r := &userResolver{users: users}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

func (r *userResolver) Resolve(ctx context.Context, claims *Claims) (Principal, error) {
	teamID, isChat, err := claims.chat()
	if err != nil {
		return nil, err
	}
	p, err := r.resolve(ctx, claims)
	if err != nil || !isChat || teamID == "" {
		return p, err
	}
	if r.audience == nil {
		return nil, ErrAudience
	}
	audience, err := r.audience.Audience(ctx, teamID)
	if err != nil {
		return nil, fmt.Errorf("resolving the audience: %w", err)
	}
	if audience == nil {
		return nil, ErrAudience
	}
	return Narrow(p, audience), nil
}

func (r *userResolver) resolve(ctx context.Context, claims *Claims) (Principal, error) {
	switch PrincipalType(claims.PrincipalType) {
	case PrincipalTypeOperator:
		return NewOperatorPrincipal(), nil
	case PrincipalTypeUser, "":
		u, err := r.users.Get(ctx, claims.Subject)
		if err != nil {
			return nil, fmt.Errorf("resolving user: %w", err)
		}
		if !u.Active {
			return nil, ErrUserInactive
		}
		if claims.SessionEpoch != "" {
			if claims.SessionEpoch != sessionEpoch(u) {
				return nil, ErrSessionRevoked
			}
		} else if u.SessionsInvalidatedAt != nil {
			// Legacy JWTs cannot distinguish issuance and revocation within the same second.
			cutoff := u.SessionsInvalidatedAt.Truncate(time.Second)
			if claims.IssuedAt == nil || !claims.IssuedAt.Time.After(cutoff) {
				return nil, ErrSessionRevoked
			}
		}
		return NewUserPrincipal(u), nil
	default:
		return nil, fmt.Errorf("unknown principal_type %q", claims.PrincipalType)
	}
}

func sessionEpoch(u *user.User) string {
	if u.SessionsInvalidatedAt == nil {
		return "0"
	}
	return u.SessionsInvalidatedAt.UTC().Format(time.RFC3339Nano)
}

// CheckUserSession reports whether a credential issued at issuedAt may still act for u, failing if the account is inactive or its sessions were revoked after issue; every path that turns a credential into a user must call it
func CheckUserSession(u *user.User, issuedAt time.Time) error {
	if !u.Active {
		return ErrUserInactive
	}
	if u.SessionsInvalidatedAt != nil && issuedAt.Before(u.SessionsInvalidatedAt.Truncate(time.Second)) {
		return ErrSessionRevoked
	}
	return nil
}
