package role_test

import (
	"context"
	"errors"
	"testing"

	"github.com/marmotdata/marmot/internal/core/role"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMembersOfARoleAreCounted_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	svc := role.NewService(role.NewPostgresStore(db))
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users (username, name) VALUES ('ada', 'Ada'), ('bo', 'Bo')`)
	exec(`INSERT INTO service_accounts (name, deleted_at) VALUES ('reports', NULL), ('gone', NOW())`)
	for name, holders := range map[string]struct {
		people, accounts []string
		want             int
	}{
		"nobody":            {nil, nil, 0},
		"people":            {[]string{"ada", "bo"}, nil, 2},
		"account":           {nil, []string{"reports"}, 1},
		"both":              {[]string{"ada", "bo"}, []string{"reports", "gone"}, 3},
		"a deleted account": {nil, []string{"gone"}, 0},
	} {
		made, err := svc.Create(ctx, role.CreateInput{Name: name, PermissionKeys: []string{"assets:view", "assets:query", "glossary:view"}})
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO user_roles (user_id, role_id) SELECT id, $1 FROM users WHERE username = ANY($2)`, made.ID, holders.people)
		exec(`INSERT INTO service_account_roles (service_account_id, role_id) SELECT id, $1 FROM service_accounts WHERE name = ANY($2)`, made.ID, holders.accounts)

		got, err := svc.Get(ctx, made.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.UserCount != holders.want {
			t.Errorf("%s: %d members, want %d", name, got.UserCount, holders.want)
		}
		if err := svc.Delete(ctx, made.ID); errors.Is(err, role.ErrRoleInUse) != (holders.want > 0) {
			t.Errorf("%s: deleting it = %v", name, err)
		}
	}
}
