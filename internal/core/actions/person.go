package actions

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// Person is someone signed in to Marmot as themselves, the only one who decides an action, or someone who pressed a button in chat, who may turn one down and give the only approval one needs. Its fields are private and SignedIn and ChatPerson are all that fill them in, so holding one means who it is was checked here. The zero Person decides nothing.
type Person struct {
	userID          string
	username        string
	authenticatedAt time.Time
	// approves and views are whether they may approve tools and view assets, from the request they came with.
	approves bool
	views    bool
	// chat is the platform a ChatPerson pressed on, and empty for a sign-in. Nobody in chat has an authenticatedAt, so none is ever recently signed in.
	chat string
	// direct is set for a press in a direct message, see Directly.
	direct bool
}

// ID is the person's user id.
func (p Person) ID() string { return p.userID }

func (p Person) subject() string { return userSubject(p.username) }

// via is where the person decided, for the log.
func (p Person) via() string {
	if p.chat != "" {
		return "chat:" + p.chat
	}
	return "marmot"
}

// Directly is the ChatPerson p for a press on a message only they read, which is the only kind that approves. The platform's own word for the message being direct is what to go by.
func (p Person) Directly() Person {
	p.direct = p.chat != ""
	return p
}

// signInOnRecord is when they signed in as an approval records it, which for someone in chat is the start of 1970: they did not.
func (p Person) signInOnRecord() time.Time {
	if p.chat != "" {
		return time.Unix(0, 0).UTC()
	}
	return p.authenticatedAt
}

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
	at := claims.SignInTime()
	if at.IsZero() {
		return Person{}, ErrNotSignedIn
	}
	return Person{userID: u.ID, username: u.Username, authenticatedAt: at, approves: in.Principal.HasPermission("tool", "approve"), views: in.Principal.HasPermission("assets", "view")}, nil
}

// approveInMarmot refuses an approval from chat that the same person may well give in Marmot. It is an ErrDecideInMarmot.
type approveInMarmot struct{ why string }

func (e *approveInMarmot) Error() string { return "approve this change in Marmot: " + e.why }
func (e *approveInMarmot) Unwrap() error { return ErrDecideInMarmot }

// chatPlatform is the shape of a chat platform's name.
var chatPlatform = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,19}$`)

// ChatPerson returns the person with an id as they stand now, for a button they pressed on a chat platform such as slack. The caller has checked the platform's signature on the press and which account its sender is linked to. ErrNotSignedIn is the answer for anyone who could not sign in to Marmot now: an account that is gone, deactivated, invited, has to choose a new password or is nobody's.
//
// It is no sign-in, so whatever asks for a recent one refuses it.
func (s *Service) ChatPerson(ctx context.Context, userID, platform string) (Person, error) {
	if userID == "" || !chatPlatform.MatchString(platform) || s.assistantAsks(ctx) {
		return Person{}, ErrNotSignedIn
	}
	who := Person{userID: userID, chat: platform}
	err := s.db.QueryRow(ctx, `
		SELECT u.username FROM users u WHERE u.id::text = $1 AND u.active AND NOT u.must_change_password AND u.username <> ALL($2)
			AND NOT EXISTS (SELECT 1 FROM user_invites ui WHERE ui.user_id = u.id)`, userID, reservedUsernames).Scan(&who.username)
	if errors.Is(err, pgx.ErrNoRows) {
		return Person{}, ErrNotSignedIn
	}
	if err != nil {
		return Person{}, fmt.Errorf("reading the person's account: %w", err)
	}
	if who.approves, err = s.deps.People.Holds(ctx, s.db, ApproverUser, userID, "tool", "approve"); err != nil {
		return Person{}, err
	}
	if who.views, err = s.deps.People.Holds(ctx, s.db, ApproverUser, userID, "assets", "view"); err != nil {
		return Person{}, err
	}
	return who, nil
}

// assistantAsks reports whether the assistant made the request. With no way to tell, it did.
func (s *Service) assistantAsks(ctx context.Context) bool {
	return s.deps.OnBehalf == nil || s.deps.OnBehalf(ctx)
}

// deciding is checked again on every decision, since a Person may have been taken from a request the assistant then made calls under.
func (s *Service) deciding(ctx context.Context, who Person) error {
	if err := s.stopping(ctx, who); err != nil {
		return err
	}
	if who.chat != "" {
		return ErrDecideInMarmot
	}
	return nil
}

// stopping is deciding for what someone in chat may do too, such as turning a change down.
func (s *Service) stopping(ctx context.Context, who Person) error {
	if who.userID == "" || (who.authenticatedAt.IsZero() && who.chat == "") || s.assistantAsks(ctx) {
		return ErrNotSignedIn
	}
	return nil
}
