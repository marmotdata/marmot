package user

import (
	"context"
	"errors"
	"testing"

	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Single sign-on claims an invitation, and the role on it, only when the identity provider says it verified the address, only while the invitation is live and only for the same address once case and spaces are set aside.
func TestProvisionSSOClaimsOnlyAVerifiedLiveInvitation(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	store := settings.NewPostgresStore(db)
	svc := NewService(NewPostgresRepository(db), WithSettings(store))
	if err := store.Set(ctx, settings.KeySignIn, settings.SignIn{CreateOnFirstSSO: false, DefaultRole: "user", AllowPasswordSignIn: true}, ""); err != nil {
		t.Fatal(err)
	}

	invite := func(email string) *Invitation {
		t.Helper()
		inv, err := svc.Invite(ctx, InviteInput{Email: email, RoleNames: []string{"admin"}}, "")
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	claim := func(email, sub string, data map[string]interface{}) (*User, error) {
		u, _, err := svc.ProvisionSSO(ctx, CreateUserInput{Username: email, Name: "Someone", OAuthProvider: "okta", OAuthProviderID: sub, OAuthProviderData: data})
		return u, err
	}

	for _, tc := range []struct {
		name, email string
		data        map[string]interface{}
	}{
		{"email_verified missing", "pending-a@example.com", map[string]interface{}{}},
		{"email_verified the string false", "pending-b@example.com", map[string]interface{}{"email_verified": "false"}},
		{"email_verified false", "pending-c@example.com", map[string]interface{}{"email_verified": false}},
		{"email_verified a number", "pending-d@example.com", map[string]interface{}{"email_verified": 1}},
	} {
		invite(tc.email)
		if _, err := claim(tc.email, "sub-"+tc.email, tc.data); !errors.Is(err, ErrUnverifiedInvitedEmail) {
			t.Errorf("%s: err = %v, want ErrUnverifiedInvitedEmail", tc.name, err)
		}
	}

	expired := invite("expired@example.com")
	if _, err := db.Exec(ctx, `UPDATE user_invites SET expires_at = NOW() - interval '1 day' WHERE user_id = $1`, expired.User.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := claim("expired@example.com", "sub-expired", map[string]interface{}{"email_verified": true}); !errors.Is(err, ErrInviteExpired) {
		t.Errorf("expired invitation: err = %v, want ErrInviteExpired", err)
	}

	for _, tc := range []struct {
		name, invited, signedIn string
		verified                interface{}
	}{
		{"true", "verified-a@Example.com", "  VERIFIED-A@example.COM ", true},
		{"the string true", "verified-b@example.com", "verified-b@example.com", "True"},
	} {
		inv := invite(tc.invited)
		u, err := claim(tc.signedIn, "sub-"+tc.invited, map[string]interface{}{"email_verified": tc.verified})
		if err != nil || u.ID != inv.User.ID || u.Status != StatusActive {
			t.Errorf("email_verified %s: got %+v, %v; want the invited member", tc.name, u, err)
		}
	}
}

// A new account from single sign-on is named by the address the provider gave, normalised, and something that is not an address is refused rather than becoming a username like ADMIN.
func TestProvisionSSONewAccountsAreNamedByANormalisedAddress(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	store := settings.NewPostgresStore(db)
	svc := NewService(NewPostgresRepository(db), WithSettings(store))
	if err := store.Set(ctx, settings.KeySignIn, settings.SignIn{CreateOnFirstSSO: true, DefaultRole: "user", AllowPasswordSignIn: true}, ""); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"ADMIN", "admin ", "", "two@at@example.com", "Name <x@example.com>"} {
		if _, _, err := svc.ProvisionSSO(ctx, CreateUserInput{Username: bad, Name: "X", OAuthProvider: "okta", OAuthProviderID: "sub-" + bad}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%q: err = %v, want ErrInvalidInput", bad, err)
		}
	}
	u, created, err := svc.ProvisionSSO(ctx, CreateUserInput{Username: " New.Person@Example.COM ", Name: "New", OAuthProvider: "okta", OAuthProviderID: "sub-new"})
	if err != nil || !created || u.Username != "new.person@example.com" {
		t.Fatalf("got %+v, %v, %v; want new.person@example.com", u, created, err)
	}
}

// An existing account whose username is the same address in other letter case is not duplicated by single sign-on: the sign-in is refused, as it always was, rather than creating a second lower-cased account beside it.
func TestProvisionSSODoesNotDuplicateAMixedCaseAccount(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	store := settings.NewPostgresStore(db)
	svc := NewService(NewPostgresRepository(db), WithSettings(store))
	if err := store.Set(ctx, settings.KeySignIn, settings.SignIn{CreateOnFirstSSO: true, DefaultRole: "user", AllowPasswordSignIn: true}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, CreateUserInput{Username: "Mixed.Case@Corp.test", Name: "Mixed", Password: "a-long-password", RoleNames: []string{"admin"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ProvisionSSO(ctx, CreateUserInput{Username: "mixed.case@corp.test", Name: "Mixed", OAuthProvider: "okta", OAuthProviderID: "sub-mixed"}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("err = %v, want ErrAlreadyExists", err)
	}
	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM users WHERE lower(username) = 'mixed.case@corp.test'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("%d accounts for the address, want 1", n)
	}
}
