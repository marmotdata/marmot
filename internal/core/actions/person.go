package actions

import (
	"context"
	"slices"
	"time"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// Person is someone signed in to Marmot as themselves, the only one who decides an action. Its fields are private and SignedIn is all that fills them in, so holding one means the sign-in was checked here. The zero Person decides nothing.
type Person struct {
	userID          string
	username        string
	authenticatedAt time.Time
	// approves and views are whether they may approve tools and view assets, from the request they came with.
	approves bool
	views    bool
}

// ID is the person's user id.
func (p Person) ID() string { return p.userID }

func (p Person) subject() string { return userSubject(p.username) }

// SignIn is what a request authenticated with, from its context and Authorization header.
type SignIn struct {
	Principal  auth.Principal
	Credential auth.Credential
	// Token is the bearer token itself, which is validated again.
	Token string
}

// SignedIn returns the person behind a request, or ErrNotSignedIn for anything but their own session: an API key, a service account, a token issued to an app they connected or a request the assistant makes for them.
func (s *Service) SignedIn(ctx context.Context, in SignIn) (Person, error) {
	if s.assistantAsks(ctx) || s.deps.Tokens == nil || in.Principal == nil || in.Principal.Type() != auth.PrincipalTypeUser {
		return Person{}, ErrNotSignedIn
	}
	u := in.Principal.AsUser()
	if u == nil || u.ID == "" || slices.Contains(reservedUsernames, u.Username) || in.Credential.Type != auth.CredentialSession || in.Token == "" {
		return Person{}, ErrNotSignedIn
	}
	claims, err := s.deps.Tokens.ValidateToken(ctx, in.Token)
	if err != nil || claims == nil || claims.Subject != u.ID || claims.ClientID != "" || claims.GrantID != "" ||
		(claims.PrincipalType != "" && claims.PrincipalType != string(auth.PrincipalTypeUser)) {
		return Person{}, ErrNotSignedIn
	}
	// Every session token is minted by a sign-in and never by a refresh, so its issue time is when the person last proved who they are.
	at := claims.IssuedTime()
	if at.IsZero() {
		return Person{}, ErrNotSignedIn
	}
	return Person{userID: u.ID, username: u.Username, authenticatedAt: at, approves: in.Principal.HasPermission("tool", "approve"), views: in.Principal.HasPermission("assets", "view")}, nil
}

// assistantAsks reports whether the assistant made the request. With no way to tell, it did.
func (s *Service) assistantAsks(ctx context.Context) bool {
	return s.deps.OnBehalf == nil || s.deps.OnBehalf(ctx)
}

// deciding is checked again on every decision, since a Person may have been taken from a request the assistant then made calls under.
func (s *Service) deciding(ctx context.Context, who Person) error {
	if who.userID == "" || who.authenticatedAt.IsZero() || s.assistantAsks(ctx) {
		return ErrNotSignedIn
	}
	return nil
}
