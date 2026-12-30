package sight

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// visitor is the principal of a request without credentials: a role by its name and none of what it holds.
func visitor(role string) auth.Principal {
	return auth.NewUserPrincipal(&user.User{ID: "anonymous", Username: "anonymous", Roles: []user.Role{{Name: role}}})
}

type unreadable struct{}

func (unreadable) GetPermissionsByRoleName(context.Context, string) ([]user.Permission, error) {
	return nil, errors.New("no database")
}

func TestAVisitorSeesWhatTheirRoleMay(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, created_by) VALUES ('a', 'a', 'mrn://asset/table/test/a', 'Table', 't')`)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO roles (name, description) VALUES ('nothing', 'holds nothing')`)
	require.NoError(t, err)
	roles := user.NewPostgresRepository(db)
	s := ByPermission(roles)
	for _, c := range []struct {
		name   string
		viewer auth.Principal
		sees   bool
	}{
		{"a visitor with the role that visitors have", visitor("user"), true},
		{"a visitor whose role holds nothing", visitor("nothing"), false},
		{"a visitor with a role that isn't there", visitor("gone"), false},
		{"somebody who may view assets", auth.NewServiceAccountPrincipal("s", "s", nil, []string{"assets:view"}), true},
		{"somebody who may not", auth.NewServiceAccountPrincipal("s", "s", nil, []string{"ingestion:manage"}), false},
		{"nobody", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			all, err := s.SeesEverything(t.Context(), c.viewer)
			require.NoError(t, err)
			assert.Equal(t, c.sees, all)
			seen, err := s.Sees(t.Context(), c.viewer, []string{"a"})
			require.NoError(t, err)
			assert.Equal(t, c.sees, seen["a"])
			byMRN, err := ByMRN(db, s, c.viewer)(t.Context(), []string{"mrn://asset/table/test/a", "mrn://asset/table/test/gone"})
			require.NoError(t, err)
			assert.Equal(t, c.sees, byMRN["mrn://asset/table/test/a"])
			assert.False(t, byMRN["mrn://asset/table/test/gone"])
		})
	}

	_, err = ByPermission(unreadable{}).Sees(t.Context(), visitor("user"), []string{"a"})
	assert.Error(t, err, "what can't be read is not taken for a yes")
	seen, err := ByPermission(nil).Sees(t.Context(), visitor("user"), []string{"a"})
	require.NoError(t, err)
	assert.False(t, seen["a"])
}
