package user_test

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const chosen = "a password of my own"

func signIn(t *testing.T, db *pgxpool.Pool, password string) error {
	t.Helper()
	_, err := user.NewService(user.NewPostgresRepository(db)).Authenticate(t.Context(), "admin", password)
	return err
}

func TestSetupTakesTheSeededPasswordAwayUntilTheLinkIsUsed(t *testing.T) {
	db := pgtest.TempDB(t)
	require.NoError(t, signIn(t, db, "admin"), "without the setting the first sign-in is as it was")
	setup := user.NewSetup(db)
	require.NoError(t, setup.Prepare(t.Context()))
	require.ErrorIs(t, signIn(t, db, "admin"), user.ErrInvalidPassword)
	require.ErrorIs(t, signIn(t, db, ""), user.ErrInvalidPassword)
	pending, err := setup.Pending(t.Context())
	require.NoError(t, err)
	assert.True(t, pending)

	code, err := setup.NewCode(t.Context())
	require.NoError(t, err)
	var stored string
	require.NoError(t, db.QueryRow(t.Context(), `SELECT value FROM system_secrets WHERE key = 'setup_code'`).Scan(&stored))
	assert.NotContains(t, stored, code)

	for _, wrong := range []string{"", "guess", code[:len(code)-1], stored} {
		_, err = setup.Claim(t.Context(), wrong, chosen)
		require.ErrorIs(t, err, user.ErrSetupCode)
	}
	_, err = setup.Claim(t.Context(), code, "short")
	require.ErrorIs(t, err, user.ErrInvalidInput)

	id, err := setup.Claim(t.Context(), code, chosen)
	require.NoError(t, err, "a refused password leaves the code working")
	assert.NotEmpty(t, id)
	require.NoError(t, signIn(t, db, chosen))
	require.ErrorIs(t, signIn(t, db, "admin"), user.ErrInvalidPassword)

	_, err = setup.Claim(t.Context(), code, "another password")
	require.ErrorIs(t, err, user.ErrSetupDone)
	_, err = setup.NewCode(t.Context())
	require.ErrorIs(t, err, user.ErrSetupDone)
	require.NoError(t, setup.Prepare(t.Context()))
	require.NoError(t, signIn(t, db, chosen), "a restart leaves the chosen password alone")
}

func TestSetupCodesEnd(t *testing.T) {
	db := pgtest.TempDB(t)
	setup := user.NewSetup(db)
	require.NoError(t, setup.Prepare(t.Context()))
	first, err := setup.NewCode(t.Context())
	require.NoError(t, err)
	second, err := setup.NewCode(t.Context())
	require.NoError(t, err)
	_, err = setup.Claim(t.Context(), first, chosen)
	require.ErrorIs(t, err, user.ErrSetupCode, "a new link ends the one before it")

	_, err = db.Exec(t.Context(), `UPDATE system_secrets SET updated_at = NOW() - INTERVAL '15 minutes' WHERE key = 'setup_code'`)
	require.NoError(t, err)
	_, err = setup.Claim(t.Context(), second, chosen)
	require.ErrorIs(t, err, user.ErrSetupCode)
}

func TestSetupClaimedTogetherSetsOnePassword(t *testing.T) {
	db := pgtest.TempDB(t)
	setup := user.NewSetup(db)
	require.NoError(t, setup.Prepare(t.Context()))
	code, err := setup.NewCode(t.Context())
	require.NoError(t, err)
	var won atomic.Pointer[string]
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			password := chosen + strconv.Itoa(i)
			if _, err := setup.Claim(t.Context(), code, password); err == nil {
				wins.Add(1)
				won.Store(&password)
			}
		})
	}
	wg.Wait()
	require.Equal(t, int32(1), wins.Load())
	require.NoError(t, signIn(t, db, *won.Load()))
}

// Turning the setting on for a Marmot already in use changes nobody's password.
func TestSetupLeavesAnAdministratorWithAPasswordAlone(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := user.NewService(user.NewPostgresRepository(db))
	admin, err := svc.GetUserByUsername(t.Context(), "admin")
	require.NoError(t, err)
	_, err = svc.UpdatePassword(t.Context(), admin.ID, "", chosen, user.PasswordChangeOptions{})
	require.NoError(t, err)
	require.NoError(t, svc.RequirePasswordChange(t.Context(), admin.ID))

	setup := user.NewSetup(db)
	require.NoError(t, setup.Prepare(t.Context()))
	pending, err := setup.Pending(t.Context())
	require.NoError(t, err)
	assert.False(t, pending)
	require.NoError(t, signIn(t, db, chosen))
}

func TestSetupKnowsOtherAccounts(t *testing.T) {
	db := pgtest.TempDB(t)
	setup := user.NewSetup(db)
	alone, err := setup.Alone(t.Context())
	require.NoError(t, err)
	assert.True(t, alone)
	_, err = db.Exec(t.Context(), `INSERT INTO users (username, name) VALUES ('mary', 'Mary')`)
	require.NoError(t, err)
	alone, err = setup.Alone(t.Context())
	require.NoError(t, err)
	assert.False(t, alone, "a Marmot in use sends nobody to the setup page")
}
