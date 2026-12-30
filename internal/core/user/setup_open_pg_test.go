package user_test

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// start does to the database what a server that starts does.
func start(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	require.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
	require.NoError(t, user.NewSetup(db).Prepare(t.Context()))
}

func newDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db := pgtest.EmptyDB(t)
	start(t, db)
	return db
}

// madeAgo has the database made longer ago.
func madeAgo(t *testing.T, db *pgxpool.Pool, ago time.Duration) {
	t.Helper()
	is, err := db.Exec(t.Context(), `UPDATE system_secrets SET created_at = NOW() - make_interval(secs => $1) WHERE key = 'setup_open'`, ago.Seconds())
	require.NoError(t, err)
	require.Equal(t, int64(1), is.RowsAffected())
}

func openFor(t *testing.T, db *pgxpool.Pool) (time.Duration, bool) {
	t.Helper()
	left, known, err := user.NewSetup(db).Open(t.Context())
	require.NoError(t, err)
	return left, known
}

func addAdmin(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	_, err := db.Exec(t.Context(), `WITH u AS (INSERT INTO users (username, name) VALUES ('mary', 'Mary') RETURNING id)
		INSERT INTO user_roles (user_id, role_id) SELECT u.id, r.id FROM u, roles r WHERE r.name = 'admin'`)
	require.NoError(t, err)
}

func TestTheFirstVisitorSetsThePasswordOnce(t *testing.T) {
	db := newDatabase(t)
	setup := user.NewSetup(db)
	left, known := openFor(t, db)
	assert.True(t, known)
	assert.InDelta(t, 30*time.Minute, left, float64(time.Minute))

	for _, refused := range []string{"", "short", string(make([]byte, 73))} {
		_, err := setup.ClaimOpen(t.Context(), refused)
		require.ErrorIs(t, err, user.ErrInvalidInput)
	}
	id, err := setup.ClaimOpen(t.Context(), chosen)
	require.NoError(t, err, "a refused password leaves the page open")
	assert.NotEmpty(t, id)
	require.NoError(t, signIn(t, db, chosen))

	_, err = setup.ClaimOpen(t.Context(), "another password")
	require.ErrorIs(t, err, user.ErrSetupDone)
	start(t, db)
	_, err = setup.ClaimOpen(t.Context(), "another password")
	require.ErrorIs(t, err, user.ErrSetupDone)
	require.NoError(t, signIn(t, db, chosen))
}

func TestTheSetupPageClosesByTheAgeOfTheDatabase(t *testing.T) {
	db := newDatabase(t)
	setup := user.NewSetup(db)
	madeAgo(t, db, 20*time.Minute)
	start(t, db)
	left, known := openFor(t, db)
	assert.True(t, known)
	assert.InDelta(t, 10*time.Minute, left, float64(time.Minute), "a restart does not prolong it")

	madeAgo(t, db, 30*time.Minute)
	start(t, db)
	left, known = openFor(t, db)
	assert.True(t, known)
	assert.LessOrEqual(t, left, time.Duration(0), "a restart does not open it again")
	_, err := setup.ClaimOpen(t.Context(), chosen)
	require.ErrorIs(t, err, user.ErrSetupClosed)

	code, err := setup.NewCode(t.Context())
	require.NoError(t, err)
	_, err = setup.Claim(t.Context(), code, chosen)
	require.NoError(t, err, "the link works all the time")
}

func TestAClockThatWasAheadDoesNotKeepTheSetupPageOpen(t *testing.T) {
	db := newDatabase(t)
	setup := user.NewSetup(db)
	madeAgo(t, db, -48*time.Hour)
	left, known := openFor(t, db)
	assert.True(t, known)
	assert.LessOrEqual(t, left, time.Duration(0))
	_, err := setup.ClaimOpen(t.Context(), chosen)
	require.ErrorIs(t, err, user.ErrSetupClosed)
}

// One an earlier release made, whether or not it is told to use setup links now.
func TestAnOlderDatabaseNeverOpensTheSetupPage(t *testing.T) {
	db := pgtest.TempDB(t)
	start(t, db)
	_, known := openFor(t, db)
	assert.False(t, known)
	_, err := user.NewSetup(db).ClaimOpen(t.Context(), chosen)
	require.ErrorIs(t, err, user.ErrSetupClosed)
}

func TestAnAdministratorClosesTheSetupPageForGood(t *testing.T) {
	db := newDatabase(t)
	setup := user.NewSetup(db)
	addAdmin(t, db)
	_, err := setup.ClaimOpen(t.Context(), chosen)
	require.ErrorIs(t, err, user.ErrSetupOtherAdmin, "admin has no password, so it is not set up either")
	_, err = db.Exec(t.Context(), `UPDATE users SET active = false WHERE username = 'mary'`)
	require.NoError(t, err)
	_, known := openFor(t, db)
	assert.False(t, known)
	_, err = setup.ClaimOpen(t.Context(), chosen)
	require.ErrorIs(t, err, user.ErrSetupClosed)
}

func TestALinkClosesTheSetupPage(t *testing.T) {
	db := newDatabase(t)
	setup := user.NewSetup(db)
	code, err := setup.NewCode(t.Context())
	require.NoError(t, err)
	_, err = setup.Claim(t.Context(), code, chosen)
	require.NoError(t, err)
	_, err = setup.ClaimOpen(t.Context(), "another password")
	require.ErrorIs(t, err, user.ErrSetupDone)
	require.NoError(t, signIn(t, db, chosen))
}

func TestOneOfManyFirstVisitorsWins(t *testing.T) {
	db := newDatabase(t)
	setup := user.NewSetup(db)
	code, err := setup.NewCode(t.Context())
	require.NoError(t, err)
	var won atomic.Pointer[string]
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			password := chosen + strconv.Itoa(i)
			var err error
			if i == 0 {
				_, err = setup.Claim(t.Context(), code, password)
			} else {
				_, err = setup.ClaimOpen(t.Context(), password)
			}
			if err != nil {
				assert.ErrorIs(t, err, user.ErrSetupDone)
				return
			}
			wins.Add(1)
			won.Store(&password)
		})
	}
	wg.Wait()
	require.Equal(t, int32(1), wins.Load())
	require.NoError(t, signIn(t, db, *won.Load()))
}

func TestServersThatStartTogetherOpenTheSetupPageOnce(t *testing.T) {
	db := pgtest.EmptyDB(t)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			assert.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
		})
	}
	wg.Wait()
	_, known := openFor(t, db)
	assert.True(t, known)
}

func TestAGivenPasswordCountsUntilSomeoneAdministersMarmot(t *testing.T) {
	hash := func() (string, error) { return user.HashFirstPassword(chosen) }
	never := func() (string, error) {
		t.Error("the password was asked for")
		return "", nil
	}
	seeded := func(db *pgxpool.Pool) *pgxpool.Pool {
		require.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
		return db
	}
	stored := func(db *pgxpool.Pool) (is *string) {
		require.NoError(t, db.QueryRow(t.Context(), `SELECT password_hash FROM users WHERE username = 'admin'`).Scan(&is))
		return is
	}
	exec := func(db *pgxpool.Pool, sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}

	for name, late := range map[string]func(*pgxpool.Pool){
		"in the first minutes": func(*pgxpool.Pool) {},
		"after them":           func(db *pgxpool.Pool) { madeAgo(t, db, time.Hour) },
		"with other people": func(db *pgxpool.Pool) {
			exec(db, `INSERT INTO users (username, name) VALUES ('john', 'John')`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			db := newDatabase(t)
			late(db)
			given, err := user.NewSetup(db).SetGiven(t.Context(), hash)
			require.NoError(t, err)
			assert.Equal(t, user.GivenSet, given)
			require.NoError(t, signIn(t, db, chosen))
			_, known := openFor(t, db)
			assert.False(t, known)
			given, err = user.NewSetup(db).SetGiven(t.Context(), never)
			require.NoError(t, err)
			assert.Equal(t, user.GivenHasPassword, given, "only once")
		})
	}

	for name, c := range map[string]struct {
		why  user.Given
		make func() *pgxpool.Pool
	}{
		"a chosen password": {user.GivenHasPassword, func() *pgxpool.Pool {
			db := newDatabase(t)
			_, err := user.NewSetup(db).ClaimOpen(t.Context(), "a password of my own")
			require.NoError(t, err)
			return db
		}},
		"an administrator from single sign-on": {user.GivenOtherAdmin, func() *pgxpool.Pool {
			db := newDatabase(t)
			addAdmin(t, db)
			return db
		}},
		"an older database whose first administrator was switched off": {user.GivenNoAccount, func() *pgxpool.Pool {
			db := pgtest.TempDB(t)
			exec(db, `UPDATE users SET active = false WHERE username = 'admin'`)
			return seeded(db)
		}},
		"an older database with a chosen password": {user.GivenHasPassword, func() *pgxpool.Pool {
			db := pgtest.TempDB(t)
			exec(db, `UPDATE users SET password_hash = 'chosen', must_change_password = false WHERE username = 'admin'`)
			return seeded(db)
		}},
		"an older database whose first password was taken away, with an administrator from single sign-on": {user.GivenOtherAdmin, func() *pgxpool.Pool {
			db := pgtest.TempDB(t)
			addAdmin(t, db)
			start(t, db)
			return db
		}},
		"a password that was reset": {user.GivenHasPassword, func() *pgxpool.Pool {
			db := newDatabase(t)
			exec(db, `UPDATE users SET password_hash = 'chosen' WHERE username = 'admin'`)
			return db
		}},
		"an administrator who was switched off": {user.GivenNoAccount, func() *pgxpool.Pool {
			db := newDatabase(t)
			exec(db, `UPDATE users SET active = false WHERE username = 'admin'`)
			return db
		}},
	} {
		t.Run(name, func(t *testing.T) {
			db := c.make()
			before := stored(db)
			given, err := user.NewSetup(db).SetGiven(t.Context(), never)
			require.NoError(t, err)
			assert.Equal(t, c.why, given)
			assert.Equal(t, before, stored(db))
		})
	}
}

// The password that every release up to 0.16 gave admin is in the docs, so the given one replaces it wherever it is left.
func TestAGivenPasswordReplacesTheDocumentedOne(t *testing.T) {
	for name, more := range map[string]string{
		"alone":                       `SELECT 1`,
		"no longer asked to change":   `UPDATE users SET must_change_password = false WHERE username = 'admin'`,
		"beside other administrators": `WITH u AS (INSERT INTO users (username, name) VALUES ('mary', 'Mary') RETURNING id) INSERT INTO user_roles (user_id, role_id) SELECT u.id, r.id FROM u, roles r WHERE r.name = 'admin'`,
	} {
		t.Run(name, func(t *testing.T) {
			db := pgtest.TempDB(t)
			require.NoError(t, signIn(t, db, "admin"))
			_, err := db.Exec(t.Context(), more)
			require.NoError(t, err)
			given, err := user.NewSetup(db).SetGiven(t.Context(), func() (string, error) { return user.HashFirstPassword(chosen) })
			require.NoError(t, err)
			assert.Equal(t, user.GivenOverDocumented, given)
			require.NoError(t, signIn(t, db, chosen))
			require.Error(t, signIn(t, db, "admin"))
			var change, invalidated bool
			require.NoError(t, db.QueryRow(t.Context(), `SELECT must_change_password, sessions_invalidated_at IS NOT NULL FROM users WHERE username = 'admin'`).Scan(&change, &invalidated))
			assert.False(t, change)
			assert.True(t, invalidated, "whoever came in with the known password is out")
		})
	}
}
