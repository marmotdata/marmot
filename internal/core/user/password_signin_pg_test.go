package user

import (
	"context"
	"testing"

	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// What a confirm-it's-you prompt offers must match what Authenticate accepts: someone created by single sign-on has no password, and password sign-in turned off leaves it only to administrators.
func TestPasswordSignInAvailable_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	store := settings.NewPostgresStore(db)
	svc := NewService(NewPostgresRepository(db), WithSettings(store))

	local, err := svc.Create(ctx, CreateUserInput{Username: "local@example.com", Name: "Local", Password: "a-long-password", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.Create(ctx, CreateUserInput{Username: "boss@example.com", Name: "Boss", Password: "a-long-password", RoleNames: []string{"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	sso, err := svc.Create(ctx, CreateUserInput{Username: "sso@example.com", Name: "SSO", OAuthProvider: "oidc", OAuthProviderID: "sub-1", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}

	check := func(when string, want map[string]bool) {
		t.Helper()
		for id, w := range want {
			got, err := svc.PasswordSignInAvailable(ctx, id)
			if err != nil || got != w {
				t.Fatalf("%s: PasswordSignInAvailable(%s) = %v, %v; want %v", when, id, got, err, w)
			}
		}
	}

	if err := store.Set(ctx, settings.KeySignIn, settings.SignIn{CreateOnFirstSSO: true, DefaultRole: "user", AllowPasswordSignIn: true}, ""); err != nil {
		t.Fatal(err)
	}
	check("password sign-in on", map[string]bool{local.ID: true, admin.ID: true, sso.ID: false})

	if err := store.Set(ctx, settings.KeySignIn, settings.SignIn{CreateOnFirstSSO: true, DefaultRole: "user", AllowPasswordSignIn: false}, ""); err != nil {
		t.Fatal(err)
	}
	check("password sign-in off", map[string]bool{local.ID: false, admin.ID: true, sso.ID: false})

	inactive := false
	if _, err := svc.Update(ctx, admin.ID, UpdateUserInput{Active: &inactive}); err != nil {
		t.Fatal(err)
	}
	check("deactivated", map[string]bool{admin.ID: false})

	if _, err := svc.PasswordSignInAvailable(ctx, "00000000-0000-0000-0000-000000000000"); err == nil {
		t.Fatal("an unknown user reported no error")
	}
}
