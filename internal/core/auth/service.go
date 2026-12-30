package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
)

const JWTSigningKeyID = "jwt_signing_key"

// TokenTTL is how long an access token stays valid. The OAuth token endpoint
// reports it as expires_in.
const TokenTTL = 24 * time.Hour

type Claims struct {
	SessionEpoch string                 `json:"session_epoch,omitempty"`
	AuthMethod   string                 `json:"auth_method,omitempty"`
	Roles        []string               `json:"roles"`
	Permissions  []string               `json:"permissions"`
	Preferences  map[string]interface{} `json:"preferences,omitempty"`
	// Omitted for user principals; consumers must treat "" as PrincipalTypeUser.
	PrincipalType string `json:"principal_type,omitempty"`
	// ClientID and GrantID are set on tokens issued to an OAuth client, so the person can revoke that client's access from their account.
	ClientID string `json:"client_id,omitempty"`
	GrantID  string `json:"grant_id,omitempty"`
	// AuthTime is when the person last proved who they are, on a session made from a sign-in older than the session itself. Without it the session was made by the sign-in, at its issue time. Read it through SignInTime.
	AuthTime *jwt.NumericDate `json:"auth_time,omitempty"`
	// ChatAudience is set on a chat token only: the team it is narrowed to, or empty for a turn only its person reads. A chat token without it is refused.
	ChatAudience *string `json:"chat_audience,omitempty"`
	jwt.RegisteredClaims
}

// IssuedTime returns the token's iat, or the zero time when it has none so that it fails any revocation check
func (c *Claims) IssuedTime() time.Time {
	if c.IssuedAt == nil {
		return time.Time{}
	}
	return c.IssuedAt.Time
}

// SignInTime is when the person behind a session last proved who they are, which every check for a recent sign-in measures from: the token's issue time, or its auth_time where that is earlier. It is zero, and so never recent, for a token with no issue time or whose auth_time is more than a minute after it, since nobody signs in after the session their sign-in made.
func (c *Claims) SignInTime() time.Time {
	issued := c.IssuedTime()
	if c.AuthTime == nil || issued.IsZero() {
		return issued
	}
	switch at := c.AuthTime.Time; {
	case at.After(issued.Add(time.Minute)):
		return time.Time{}
	case at.Before(issued):
		return at
	}
	return issued
}

type Service interface {
	// GenerateToken issues a person's session. Among the claims, auth_method is how they signed in, and auth_time, a time.Time, is when, for a session made from a sign-in that is older than it. A zero auth_time says that it is not known, and the session then never counts as a recent sign-in.
	GenerateToken(ctx context.Context, user *user.User, preferencesClaims map[string]interface{}) (string, error)
	GenerateTokenForPrincipal(ctx context.Context, p Principal, preferencesClaims map[string]interface{}) (string, error)
	// GenerateTokenForClient issues a user token on behalf of an OAuth client, tied to the grant the person gave it so revoking the grant ends the token.
	GenerateTokenForClient(ctx context.Context, u *user.User, clientID, grantID string, preferencesClaims map[string]interface{}) (string, error)
	// GenerateChatToken issues the token one chat turn acts with, which works only in calls the assistant makes inside the process and never counts as a sign-in.
	GenerateChatToken(ctx context.Context, u *user.User, audienceTeamID string, ttl time.Duration) (string, error)
	ValidateToken(ctx context.Context, tokenString string) (*Claims, error)
	// RevokeToken signs one token out before it expires, leaving the person's other sessions alone. A token that does not verify returns ErrInvalidToken and is not recorded.
	RevokeToken(ctx context.Context, tokenString string) error
	GetSigningKey(ctx context.Context) ([]byte, error)
}

// GrantChecker answers whether an OAuth grant a token was issued under still stands.
type GrantChecker interface {
	GrantValid(ctx context.Context, userID, grantID string) (bool, error)
}

// ErrGrantRevoked is returned for a token whose OAuth grant has been revoked.
var ErrGrantRevoked = errors.New("oauth grant revoked")

type service struct {
	repo        Repository
	userService user.Service
	grants      GrantChecker
	revocations RevocationStore
	encryptor   *crypto.Encryptor
}

// ServiceOption configures the auth service.
type ServiceOption func(*service)

// WithGrantChecker makes ValidateToken refuse client tokens whose grant was revoked. Without it such tokens are accepted until they expire, which is what tests and tools without a database get.
func WithGrantChecker(g GrantChecker) ServiceOption {
	return func(s *service) { s.grants = g }
}

func NewService(repo Repository, userService user.Service, opts ...ServiceOption) Service {
	s := &service{
		repo:        repo,
		userService: userService,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// GetSigningKey returns the JWT signing key, creating it on first use; a key stored in the clear is read as it is, so sessions survive a restart before PrepareSigningKey has encrypted it.
func (s *service) GetSigningKey(ctx context.Context) ([]byte, error) {
	key, _, err := loadSigningKey(ctx, s.repo, s.encryptor)
	return key, err
}

// GenerateToken is a BC shim; use GenerateTokenForPrincipal for new callers.
func (s *service) GenerateToken(ctx context.Context, u *user.User, preferencesClaims map[string]interface{}) (string, error) {
	if u == nil || u.ID == "" {
		return "", fmt.Errorf("cannot generate token for nil user")
	}
	p := NewUserPrincipal(u)
	return s.GenerateTokenForPrincipal(ctx, p, preferencesClaims)
}

func (s *service) GenerateTokenForClient(ctx context.Context, u *user.User, clientID, grantID string, preferencesClaims map[string]interface{}) (string, error) {
	if u == nil || u.ID == "" {
		return "", fmt.Errorf("cannot generate token for nil user")
	}
	return s.generate(ctx, NewUserPrincipal(u), preferencesClaims, func(c *Claims) {
		c.ClientID = clientID
		c.GrantID = grantID
	})
}

func (s *service) GenerateTokenForPrincipal(ctx context.Context, p Principal, preferencesClaims map[string]interface{}) (string, error) {
	return s.generate(ctx, p, preferencesClaims, nil)
}

func (s *service) generate(ctx context.Context, p Principal, preferencesClaims map[string]interface{}, extra func(*Claims)) (string, error) {
	signingKey, err := s.GetSigningKey(ctx)
	if err != nil {
		return "", fmt.Errorf("getting signing key: %w", err)
	}

	claims := &Claims{
		Roles:       p.Roles(),
		Permissions: p.Permissions(),
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.New().String(),
			Subject:   p.ID(),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(TokenTTL)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			NotBefore: jwt.NewNumericDate(time.Now()),
		},
	}
	for key, value := range preferencesClaims {
		switch key {
		case "auth_method":
			claims.AuthMethod, _ = value.(string)
		case "auth_time":
			at, ok := value.(time.Time)
			if !ok {
				return "", fmt.Errorf("auth_time is a %T, not a time", value)
			}
			if at.Unix() < 0 {
				at = time.Unix(0, 0)
			}
			claims.AuthTime = jwt.NewNumericDate(at)
		default:
			if claims.Preferences == nil {
				claims.Preferences = make(map[string]interface{}, len(preferencesClaims))
			}
			claims.Preferences[key] = value
		}
	}

	if u := p.AsUser(); u != nil {
		claims.SessionEpoch = sessionEpoch(u)
	}

	if p.Type() != PrincipalTypeUser {
		claims.PrincipalType = string(p.Type())
	}
	if extra != nil {
		extra(claims)
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(signingKey)
}

// ValidateToken validates the given JWT token and returns the claims. A signed-out token returns ErrTokenRevoked, one whose sign-out state could not be read returns ErrTokenCheck, and a chat token returns ErrChatToken anywhere but in a call the assistant makes inside the process.
func (s *service) ValidateToken(ctx context.Context, tokenString string) (*Claims, error) {
	claims, err := s.parse(ctx, tokenString)
	if err != nil {
		return nil, err
	}

	if err := checkChat(ctx, claims); err != nil {
		return nil, err
	}

	if err := s.checkRevoked(ctx, claims, tokenString); err != nil {
		return nil, err
	}

	// Only client tokens pay for this lookup; a failed lookup refuses the token rather than letting a revoked client back in.
	if claims.GrantID != "" && s.grants != nil {
		ok, err := s.grants.GrantValid(ctx, claims.Subject, claims.GrantID)
		if err != nil {
			return nil, fmt.Errorf("checking oauth grant: %w", err)
		}
		if !ok {
			return nil, ErrGrantRevoked
		}
	}

	return claims, nil
}

// parse checks the token's signature, algorithm and time claims and nothing that needs the database beyond the signing key.
func (s *service) parse(ctx context.Context, tokenString string) (*Claims, error) {
	signingKey, err := s.GetSigningKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting signing key: %w", err)
	}

	claims := &Claims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return signingKey, nil
	})

	if err != nil || !token.Valid {
		return nil, ErrInvalidToken
	}
	return claims, nil
}
