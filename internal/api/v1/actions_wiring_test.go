package v1

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

type noNotices struct{}

func (noNotices) Create(context.Context, notification.CreateNotificationInput) error { return nil }

// wired is what New joins together for changes, without the rest of a server, so that a test can have several.
func wired(t *testing.T, db *pgxpool.Pool, runnerEnabled bool) (*actionsSetup, *localrunner.Runner) {
	t.Helper()
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	conn := db.Config().ConnConfig
	cfg := &config.Config{}
	cfg.Plugins.LocalRunner.Enabled = runnerEnabled
	cfg.Database.Host, cfg.Database.Port, cfg.Database.Name = conn.Host, int(conn.Port), conn.Database
	cfg.Database.User, cfg.Database.Password, cfg.Database.SSLMode = conn.User, conn.Password, "disable"
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	users := user.NewService(user.NewPostgresRepository(db))
	runner := newLocalRunner(cfg, db, schedules, nil, pluginserve.Principals{Users: users}, nil, nil).runner
	s := newActions(db, runner, toolHub(runner, runnerEnabled, nil), auth.NewService(auth.NewPostgresRepository(db), users), actions.NewAnnouncer(noNotices{}), nil)
	t.Cleanup(func() {
		s.stop()
		runner.Stop()
	})
	runner.Start()
	return s, runner
}

func seededAdmin(t *testing.T, db *pgxpool.Pool) auth.Principal {
	t.Helper()
	u := &user.User{Username: "admin", Active: true, Roles: []user.Role{{Name: auth.AdminRoleName}}}
	require.NoError(t, db.QueryRow(context.Background(), `SELECT id::text FROM users WHERE username = 'admin'`).Scan(&u.ID))
	return auth.NewUserPrincipal(u)
}

func TestActionsWithTheRunnerSwitchedOff(t *testing.T) {
	db := pgtest.TempDB(t)
	s, runner := wired(t, db, false)
	ctx := context.Background()
	assert.Equal(t, localrunner.StatusDisabled, runner.State().Status)
	assert.Nil(t, s.hub)
	by := seededAdmin(t, db)
	for _, kind := range []actions.OriginKind{actions.OriginChatTurn, actions.OriginMCPCall} {
		_, err := s.service.Propose(ctx, actions.Request{By: by, Origin: actions.Origin(kind, uuid.NewString()), Pipeline: "p", Tool: "t"})
		require.ErrorIs(t, err, actions.ErrUnavailable)
	}
	set, err := s.service.Settings(ctx)
	require.NoError(t, err)
	assert.False(t, set.Paused)
	_, total, err := s.service.List(ctx, by, actions.Filter{})
	require.NoError(t, err)
	assert.Zero(t, total)
}

func TestActionsWithNoEncryptionKey(t *testing.T) {
	db := pgtest.TempDB(t)
	s, runner := wired(t, db, true)
	_, _, err := s.service.List(context.Background(), seededAdmin(t, db), actions.Filter{})
	require.NoError(t, err)
	_, _, err = s.hub.ServedTools(context.Background(), "p")
	require.ErrorIs(t, err, pluginserve.ErrNotConnected)
	assert.False(t, runner.State().Healthy)
}

// Each server of an instance has its own service on the one database: what one records the other reads, and neither sweep gets in the other's way.
func TestTwoServersShareTheirActions(t *testing.T) {
	db := pgtest.TempDB(t)
	one, _ := wired(t, db, true)
	two, _ := wired(t, db, true)
	ctx, by := context.Background(), seededAdmin(t, db)
	_, err := one.service.Pause(ctx, by, "an incident")
	require.NoError(t, err)
	set, err := two.service.Settings(ctx)
	require.NoError(t, err)
	assert.True(t, set.Paused)
	assert.Equal(t, "an incident", set.Reason)

	done := make(chan error, 8)
	for i := range cap(done) {
		s := one.service
		if i%2 == 1 {
			s = two.service
		}
		go func() {
			if err := s.Sweep(ctx); err != nil {
				done <- err
				return
			}
			_, err := s.Pause(ctx, by, "again")
			done <- err
		}()
	}
	for range cap(done) {
		require.NoError(t, <-done)
	}
	v, err := two.service.VerifyLog(ctx, actions.LogHead{})
	require.NoError(t, err)
	assert.True(t, v.Valid, v.Problem)

	stopped := make(chan struct{})
	go func() { one.stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the service did not stop with its server")
	}
}
