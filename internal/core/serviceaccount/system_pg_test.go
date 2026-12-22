package serviceaccount

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestTheLocalRunnersAccountIsOutOfReach(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	repo := NewPostgresRepository(db)
	svc := NewService(repo)
	system := NewSystem(db)

	// Somebody's own account and role of the same name are left alone.
	mine, err := svc.Create(ctx, CreateInput{Name: "local-runner"}, nil)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO roles (name, description) VALUES ('local-runner', '')`)
	require.NoError(t, err)

	id, err := system.EnsureLocalRunner(ctx)
	require.NoError(t, err)
	require.NotEqual(t, mine.ID, id)
	again, err := system.EnsureLocalRunner(ctx)
	require.NoError(t, err)
	require.Equal(t, id, again)

	account, err := svc.Get(ctx, id)
	require.NoError(t, err)
	require.True(t, account.IsSystem)
	require.Len(t, account.Roles, 1)
	assert.True(t, account.Roles[0].IsSystem, "nobody can edit its role")
	require.Len(t, account.Roles[0].Permissions, 1)
	assert.Equal(t, "ingestion:serve", account.Roles[0].Permissions[0].ResourceType+":"+account.Roles[0].Permissions[0].Action)

	first, err := system.RotateKey(ctx, id)
	require.NoError(t, err)
	sa, err := system.ValidateKey(ctx, first)
	require.NoError(t, err)
	assert.Equal(t, id, sa.ID)
	_, err = svc.ValidateAPIKey(ctx, first)
	require.ErrorIs(t, err, ErrKeyNotFound, "its key does not sign in")

	list, err := svc.List(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, mine.ID, list[0].ID)

	name, off := "taken-over", false
	_, err = svc.Update(ctx, id, UpdateInput{Name: &name, Active: &off})
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, svc.Delete(ctx, id), ErrNotFound)
	_, err = svc.CreateAPIKey(ctx, id, "mine", nil)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = svc.ListAPIKeys(ctx, id)
	require.ErrorIs(t, err, ErrNotFound)
	keys, err := repo.ListAPIKeys(ctx, id)
	require.NoError(t, err)
	require.Len(t, keys, 1)
	_, err = svc.RotateAPIKey(ctx, id, keys[0].ID)
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, svc.DeleteAPIKey(ctx, id, keys[0].ID), ErrNotFound)
	// Below the service too, for whatever else uses the repository.
	_, err = repo.Update(ctx, id, UpdateInput{Active: &off})
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, repo.SoftDelete(ctx, id), ErrNotFound)

	second, err := system.RotateKey(ctx, id)
	require.NoError(t, err)
	_, err = system.ValidateKey(ctx, first)
	require.ErrorIs(t, err, ErrKeyNotFound, "the next start revokes the last one's key")
	_, err = system.ValidateKey(ctx, second)
	require.NoError(t, err)

	// Only a system account's key passes here, and only a system account's keys are revoked here.
	other, err := svc.CreateAPIKey(ctx, mine.ID, "k", nil)
	require.NoError(t, err)
	_, err = system.ValidateKey(ctx, other.Key)
	require.ErrorIs(t, err, ErrKeyNotFound)
	require.NoError(t, system.RevokeKeys(ctx, mine.ID))
	_, err = svc.ValidateAPIKey(ctx, other.Key)
	require.NoError(t, err)

	// Rights given to the role behind Marmot's back are taken away again.
	_, err = db.Exec(ctx, `INSERT INTO role_permissions (role_id, permission_id) SELECT $1, id FROM permissions ON CONFLICT DO NOTHING`, account.Roles[0].ID)
	require.NoError(t, err)
	_, err = system.EnsureLocalRunner(ctx)
	require.NoError(t, err)
	account, err = svc.Get(ctx, id)
	require.NoError(t, err)
	assert.Len(t, account.Roles[0].Permissions, 1)
}
