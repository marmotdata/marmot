package user

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"golang.org/x/crypto/bcrypt"
)

// A failed sign-in takes about as long whatever the reason, so how quickly the answer comes back does not tell anyone whether the username exists, is deactivated or signs in with single sign-on only.
func TestAuthenticate_FailedSignInsTakeTheSameTime_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	svc := NewService(NewPostgresRepository(db))

	if _, err := svc.Create(ctx, CreateUserInput{Username: "known@example.com", Name: "Known", Password: "a-long-password", RoleNames: []string{"user"}}); err != nil {
		t.Fatal(err)
	}
	gone, err := svc.Create(ctx, CreateUserInput{Username: "gone@example.com", Name: "Gone", Password: "a-long-password", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}
	inactive := false
	if _, err := svc.Update(ctx, gone.ID, UpdateUserInput{Active: &inactive}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, CreateUserInput{Username: "sso@example.com", Name: "SSO", OAuthProvider: "oidc", OAuthProviderID: "sub-1", RoleNames: []string{"user"}}); err != nil {
		t.Fatal(err)
	}

	// Checking the password is nearly all of what a sign-in costs, so each does that work once and at the same cost.
	type check struct {
		password string
		cost     int
	}
	var checks []check
	real := comparePassword
	t.Cleanup(func() { comparePassword = real })
	comparePassword = func(hash, password []byte) error {
		cost, err := bcrypt.Cost(hash)
		if err != nil {
			t.Errorf("a hash that ends the comparison at once: %v", err)
		}
		checks = append(checks, check{string(password), cost})
		return real(hash, password)
	}
	want := []check{{"wrong-password", bcrypt.DefaultCost}}
	usernames := []string{"known@example.com", "nobody@example.com", "gone@example.com", "sso@example.com"}
	fastest := map[string]time.Duration{}
	refuse := func(username string) {
		t.Helper()
		checks = nil
		start := time.Now()
		_, err := svc.Authenticate(ctx, username, "wrong-password")
		took := time.Since(start)
		if !errors.Is(err, ErrInvalidPassword) && !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("Authenticate(%s) err = %v, want a refusal", username, err)
		}
		if !slices.Equal(checks, want) {
			t.Fatalf("Authenticate(%s) checked %v, want %v as for a wrong password", username, checks, want)
		}
		if best, ok := fastest[username]; !ok || took < best {
			fastest[username] = took
		}
	}

	// Whatever else a sign-in does shows only in its time. They take turns, and the fastest of each counts, so a busy machine costs more turns while a real difference stays however many there are.
	for turn := 1; ; turn++ {
		for _, username := range usernames {
			refuse(username)
		}
		times := slices.Collect(maps.Values(fastest))
		if turn >= 5 && slices.Max(times) < 2*slices.Min(times) {
			return
		}
		if turn == 60 {
			t.Fatalf("the fastest of %d refusals each: %v", turn, fastest)
		}
	}
}

// A password an administrator chose when creating the account is only a way in, so the member picks their own at the first sign-in, while someone who arrives by single sign-on or picks their own password on an invitation is not asked to.
func TestCreate_AdministratorChosenPasswordMustBeChanged_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	store := settings.NewPostgresStore(db)
	svc := NewService(NewPostgresRepository(db), WithSettings(store))
	if err := store.Set(ctx, settings.KeySignIn, settings.SignIn{CreateOnFirstSSO: true, DefaultRole: "user", AllowPasswordSignIn: true}, ""); err != nil {
		t.Fatal(err)
	}

	created, err := svc.Create(ctx, CreateUserInput{Username: "new@example.com", Name: "New", Password: "chosen-by-admin", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}
	if !created.MustChangePassword {
		t.Fatal("a member created with a password is not asked to change it")
	}
	signedIn, err := svc.Authenticate(ctx, "new@example.com", "chosen-by-admin")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if !signedIn.MustChangePassword {
		t.Fatal("the first sign-in does not ask for a new password")
	}
	changed, err := svc.UpdatePassword(ctx, created.ID, "", "chosen-by-member", PasswordChangeOptions{})
	if err != nil {
		t.Fatalf("UpdatePassword: %v", err)
	}
	if changed.MustChangePassword {
		t.Fatal("still asked for a new password after choosing one")
	}

	sso, err := svc.Create(ctx, CreateUserInput{Username: "sso@example.com", Name: "SSO", OAuthProvider: "oidc", OAuthProviderID: "sub-1", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}
	if sso.MustChangePassword {
		t.Fatal("a member created by single sign-on is asked to change a password they do not have")
	}

	inv, err := svc.Invite(ctx, InviteInput{Email: "invited@example.com", RoleNames: []string{"user"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := svc.AcceptInvite(ctx, inv.Token, "chosen-by-invitee", "")
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	if accepted.MustChangePassword {
		t.Fatal("a member who chose their own password on an invitation is asked to change it")
	}
}

// A sign-in names one account: the username matches exactly or, failing that, ignoring case, and characters that are wildcards in a SQL pattern match only themselves, so one guess cannot be tried against every account that starts the same way.
func TestAuthenticate_UsernameNamesOneAccount_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	svc := NewService(NewPostgresRepository(db))

	if _, err := svc.Create(ctx, CreateUserInput{Username: "alice-wild@example.com", Name: "Alice", Password: "a-long-password", RoleNames: []string{"user"}}); err != nil {
		t.Fatal(err)
	}

	if u, err := svc.Authenticate(ctx, "Alice-Wild@Example.com", "a-long-password"); err != nil || u.Username != "alice-wild@example.com" {
		t.Fatalf("a different case of the username: user=%v err=%v, want the account", u, err)
	}
	for _, spelling := range []string{"alice%", "%", "alice_wild@example.com", "alice-wild@example.co_", `alice\-wild@example.com`} {
		if u, err := svc.Authenticate(ctx, spelling, "a-long-password"); err == nil {
			t.Errorf("Authenticate(%q) signed in as %s", spelling, u.Username)
		}
		if u, err := svc.GetUserByUsername(ctx, spelling); err == nil {
			t.Errorf("GetUserByUsername(%q) found %s", spelling, u.Username)
		}
	}

	// Two accounts that differ only in case are both exact matches for themselves, and neither answers to a third spelling. Create refuses the second, so it is renamed in SQL, as on an install that predates that check.
	if _, err := svc.Create(ctx, CreateUserInput{Username: "Bob@example.com", Name: "Bob", Password: "a-long-password", RoleNames: []string{"user"}}); err != nil {
		t.Fatal(err)
	}
	other, err := svc.Create(ctx, CreateUserInput{Username: "other-bob@example.com", Name: "bob", Password: "a-long-password", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE users SET username = 'bob@example.com' WHERE id = $1", other.ID); err != nil {
		t.Fatal(err)
	}
	if u, err := svc.GetUserByUsername(ctx, "Bob@example.com"); err != nil || u.Username != "Bob@example.com" {
		t.Fatalf("exact match: user=%v err=%v", u, err)
	}
	if u, err := svc.GetUserByUsername(ctx, "BOB@example.com"); err == nil {
		t.Fatalf("a spelling that matches two accounts found %s", u.Username)
	}
}
