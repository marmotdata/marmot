package user

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Deleting a role keeps its row, so nothing that gives out roles by name may find it again.
func TestADeletedRoleIsGivenToNobody_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	repo := NewPostgresRepository(db)
	store := settings.NewPostgresStore(db)
	svc := NewService(repo, WithSettings(store))
	ctx := context.Background()

	var logged bytes.Buffer
	usual := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = usual })

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	addRole := func(name string) {
		t.Helper()
		exec(`INSERT INTO roles (name, description) VALUES ($1, '')`, name)
		exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = $1 AND r.deleted_at IS NULL`, name)
	}
	deleteRole := func(name string) {
		t.Helper()
		exec(`UPDATE roles SET deleted_at = NOW() WHERE name = $1`, name)
	}
	signUp := func(email string) *User {
		t.Helper()
		logged.Reset()
		u, created, err := svc.ProvisionSSO(ctx, CreateUserInput{Username: email, Name: "Someone", OAuthProvider: "oidc", OAuthProviderID: email, RoleNames: []string{"user"}})
		if err != nil || !created {
			t.Fatalf("signing up %s: created %v, err %v", email, created, err)
		}
		return u
	}
	roleNames := func(u *User) (names []string) {
		for _, r := range u.Roles {
			names = append(names, r.Name)
		}
		slices.Sort(names)
		return names
	}
	setDefault := func(name string) {
		t.Helper()
		if err := store.Set(ctx, settings.KeySignIn, settings.SignIn{CreateOnFirstSSO: true, DefaultRole: name, AllowPasswordSignIn: true}, ""); err != nil {
			t.Fatal(err)
		}
	}

	addRole("analyst")
	setDefault("analyst")
	if got := roleNames(signUp("ana@example.com")); !slices.Equal(got, []string{"analyst"}) || strings.Contains(logged.String(), "warn") {
		t.Errorf("with the default role there: roles %v, logged %s", got, logged.String())
	}

	if perms, err := svc.GetPermissionsByRoleName(ctx, "analyst"); err != nil || len(perms) == 0 {
		t.Errorf("visitors who are not signed in may do %v (%v) with their role there", perms, err)
	}

	deleteRole("analyst")
	if perms, err := svc.GetPermissionsByRoleName(ctx, "analyst"); err != nil || len(perms) != 0 {
		t.Errorf("visitors who are not signed in may do %v (%v) with their role deleted, want nothing", perms, err)
	}
	bo := signUp("bo@example.com")
	if len(bo.Roles) != 0 {
		t.Errorf("with the default role deleted: roles %v, want none", roleNames(bo))
	}
	if ok, err := svc.HasPermission(ctx, bo.ID, "assets", "view"); err != nil || ok {
		t.Errorf("someone with no role may view assets: %v, %v", ok, err)
	}
	if got := logged.String(); !strings.Contains(got, `"level":"warn"`) || !strings.Contains(got, "analyst") || !strings.Contains(got, bo.ID) {
		t.Errorf("the log does not say why: %s", got)
	}

	if _, err := svc.Create(ctx, CreateUserInput{Username: "cy@example.com", Name: "Cy", Password: "a-long-password", RoleNames: []string{"analyst"}}); !isInvalidRole(err) {
		t.Errorf("adding a member with a deleted role = %v", err)
	}
	if _, err := svc.Invite(ctx, InviteInput{Email: "cy@example.com", RoleNames: []string{"analyst"}}, ""); !isInvalidRole(err) {
		t.Errorf("inviting with a deleted role = %v", err)
	}

	// A role made again under the name is the only one given
	exec(`INSERT INTO roles (name, description) VALUES ('analyst', '')`)
	if got := signUp("di@example.com"); len(got.Roles) != 1 || len(got.Roles[0].Permissions) != 0 {
		t.Errorf("with the role made again: %+v", got.Roles)
	}

	// Groups mapped to a role that is there and one that is not give the first, and to deleted roles alone give none
	deleteRole("analyst")
	logged.Reset()
	for _, c := range []struct{ mapped, want []string }{
		{[]string{"admin", "analyst"}, []string{"admin"}},
		{[]string{"analyst"}, nil},
	} {
		if err := svc.SetRolesFromSSO(ctx, bo.ID, c.mapped); err != nil {
			t.Fatal(err)
		}
		got, err := svc.Get(ctx, bo.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(roleNames(got), c.want) {
			t.Errorf("groups mapped to %v: roles %v, want %v", c.mapped, roleNames(got), c.want)
		}
		if !strings.Contains(logged.String(), "analyst") {
			t.Errorf("groups mapped to %v: the log does not name the deleted role", c.mapped)
		}
		logged.Reset()
	}

	// With no default role set, nobody chose one, so none is given
	setDefault("")
	if u := signUp("ed@example.com"); len(u.Roles) != 0 {
		t.Errorf("with no default role: roles %v, want none", roleNames(u))
	}
}

// unreadable is a settings store whose rows cannot be read.
type unreadable struct{ settings.Store }

func (unreadable) Get(context.Context, string, any) (bool, error) {
	return false, errors.New("connection refused")
}

// The defaults admit everyone as "user", which may be more than the settings that could not be read allow.
func TestNobodyIsAddedWhileTheSignInSettingsCannotBeRead_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db), WithSettings(unreadable{}))
	if _, created, err := svc.ProvisionSSO(t.Context(), CreateUserInput{Username: "ana@example.com", Name: "Ana", OAuthProvider: "oidc", OAuthProviderID: "sub-1"}); err == nil || created {
		t.Errorf("created %v, err %v, want a refusal", created, err)
	}
	if _, err := svc.GetUserByUsername(t.Context(), "ana@example.com"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("looking the account up = %v, want none", err)
	}
}

func isInvalidRole(err error) bool {
	var invalid *InvalidInputError
	return errors.As(err, &invalid) && len(invalid.Fields) == 1 && invalid.Fields[0].Field == "role_names"
}
