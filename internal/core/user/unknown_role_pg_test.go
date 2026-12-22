package user

import (
	"context"
	"errors"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestAnUnknownRoleIsRefused_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db))
	ctx := context.Background()

	refused := func(what string, err error) {
		t.Helper()
		var invalid *InvalidInputError
		if !errors.As(err, &invalid) || len(invalid.Fields) != 1 || invalid.Fields[0].Field != "role_names" {
			t.Errorf("%s: err = %v, want role_names refused", what, err)
		}
	}
	count := func() (n int) {
		t.Helper()
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	before := count()
	_, err := svc.Create(ctx, CreateUserInput{Username: "ana@example.com", Name: "Ana", Password: "a-long-password", RoleNames: []string{"user", "editer"}})
	refused("create", err)
	_, err = svc.Create(ctx, CreateUserInput{Username: "ana@example.com", Name: "Ana", OAuthProvider: "oidc", OAuthProviderID: "sub-1", RoleNames: []string{"editer"}})
	refused("create for single sign-on", err)
	_, err = svc.Invite(ctx, InviteInput{Email: "ana@example.com", RoleNames: []string{"editer"}}, "")
	refused("invite", err)
	if n := count(); n != before {
		t.Errorf("%d users were created", n-before)
	}

	ana, err := svc.Create(ctx, CreateUserInput{Username: "ana@example.com", Name: "Ana", Password: "a-long-password", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}
	name := "Changed"
	_, err = svc.Update(ctx, ana.ID, UpdateUserInput{Name: &name, RoleNames: []string{"editer"}})
	refused("update", err)
	got, err := svc.Get(ctx, ana.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Ana" || len(got.Roles) != 1 || got.Roles[0].Name != "user" {
		t.Errorf("a refused update changed the user: %+v", got)
	}

	// Signing in must not break because the role new people get was deleted
	if _, err := svc.AuthenticateOAuth(ctx, "oidc", "sub-2", map[string]interface{}{"email": "bo@example.com", "name": "Bo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `DELETE FROM user_roles`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `DELETE FROM roles WHERE name = 'user'`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AuthenticateOAuth(ctx, "oidc", "sub-3", map[string]interface{}{"email": "cy@example.com", "name": "Cy"}); err != nil {
		t.Errorf("single sign-on without its default role = %v", err)
	}
}
