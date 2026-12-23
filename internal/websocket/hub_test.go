package websocket

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type hubFixture struct {
	db      *pgxpool.Pool
	userSvc user.Service
	authSvc auth.Service
	saSvc   serviceaccount.Service
}

func newHubFixture(t *testing.T) *hubFixture {
	t.Helper()
	db := pgtest.TempDB(t)
	userSvc := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), userSvc,
		auth.WithRevocationStore(auth.NewPostgresRevocationStore(db)))
	saSvc := serviceaccount.NewService(serviceaccount.NewPostgresRepository(db))

	common.SetServiceAccountService(saSvc)
	t.Cleanup(func() { common.SetServiceAccountService(nil) })

	return &hubFixture{db: db, userSvc: userSvc, authSvc: authSvc, saSvc: saSvc}
}

func (f *hubFixture) hub(cfg *config.Config) *Hub {
	return NewHub(f.userSvc, f.authSvc, cfg)
}

// member creates a member with roleName who has already been through any forced password change.
func (f *hubFixture) member(t *testing.T, name, roleName string) *user.User {
	t.Helper()
	ctx := context.Background()
	u, err := f.userSvc.Create(ctx, user.CreateUserInput{Username: name + "@example.com", Name: name, Password: "a-long-enough-password", RoleNames: []string{roleName}})
	require.NoError(t, err)
	_, err = f.db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
	require.NoError(t, err)
	u, err = f.userSvc.Get(ctx, u.ID)
	require.NoError(t, err)
	return u
}

func (f *hubFixture) session(t *testing.T, u *user.User) string {
	t.Helper()
	token, err := f.authSvc.GenerateToken(context.Background(), u, nil)
	require.NoError(t, err)
	return token
}

func (f *hubFixture) apiKey(t *testing.T, u *user.User) string {
	t.Helper()
	key, err := f.userSvc.CreateAPIKey(context.Background(), u.ID, "ws-"+u.Name, nil)
	require.NoError(t, err)
	return key.Key
}

func (f *hubFixture) roleID(t *testing.T, name string) string {
	t.Helper()
	var id string
	require.NoError(t, f.db.QueryRow(context.Background(), `SELECT id FROM roles WHERE name = $1`, name).Scan(&id))
	return id
}

// restStatus is what the REST runs list, which needs ingestion:view, answers for a request carrying token as a bearer.
func restStatus(f *hubFixture, cfg *config.Config, token string) int {
	handler := common.WithAuth(f.userSvc, f.authSvc, cfg)(
		common.RequirePermission(f.userSvc, "ingestion", "view")(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec.Code
}

// The websocket admits exactly the credentials the REST API admits for the same data, so a credential REST has stopped accepting cannot keep streaming run events.
func TestConnectAdmitsWhatRESTAdmits(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	cfg := &config.Config{}

	_, err := f.db.Exec(ctx, `INSERT INTO roles (name, description) VALUES ('no-ingestion', 'Cannot see runs')`)
	require.NoError(t, err)

	active := f.member(t, "active", "user")
	pendingChange := f.member(t, "pending", "user")
	pendingKey := f.apiKey(t, pendingChange)
	pendingSession := f.session(t, pendingChange)
	_, err = f.db.Exec(ctx, `UPDATE users SET must_change_password = true WHERE id = $1`, pendingChange.ID)
	require.NoError(t, err)

	inactive := f.member(t, "inactive", "user")
	inactiveKey := f.apiKey(t, inactive)
	inactiveSession := f.session(t, inactive)
	_, err = f.db.Exec(ctx, `UPDATE users SET active = false WHERE id = $1`, inactive.ID)
	require.NoError(t, err)

	signedOut := f.member(t, "signed-out", "user")
	signedOutSession := f.session(t, signedOut)
	require.NoError(t, f.authSvc.RevokeToken(ctx, signedOutSession))

	everywhere := f.member(t, "everywhere", "user")
	everywhereSession := f.session(t, everywhere)
	_, err = f.db.Exec(ctx, `UPDATE users SET sessions_invalidated_at = now() + interval '2 seconds' WHERE id = $1`, everywhere.ID)
	require.NoError(t, err)

	expiring := f.member(t, "expiring", "user")
	expiredKey := f.apiKey(t, expiring)
	_, err = f.db.Exec(ctx, `UPDATE api_keys SET expires_at = now() - interval '1 minute' WHERE user_id = $1`, expiring.ID)
	require.NoError(t, err)

	noIngestion := f.member(t, "no-ingestion", "no-ingestion")

	reader, err := f.saSvc.Create(ctx, serviceaccount.CreateInput{Name: "run-reader", RoleIDs: []string{f.roleID(t, "user")}}, nil)
	require.NoError(t, err)
	readerKey, err := f.saSvc.CreateAPIKey(ctx, reader.ID, "ws", nil)
	require.NoError(t, err)
	blind, err := f.saSvc.Create(ctx, serviceaccount.CreateInput{Name: "blind", RoleIDs: []string{f.roleID(t, "no-ingestion")}}, nil)
	require.NoError(t, err)
	blindKey, err := f.saSvc.CreateAPIKey(ctx, blind.ID, "ws", nil)
	require.NoError(t, err)

	chatToken, err := f.authSvc.GenerateChatToken(ctx, active, "", time.Minute)
	require.NoError(t, err)

	cases := []struct {
		name  string
		token string
		admit bool
	}{
		{"token of a chat turn", chatToken, false},
		{"member session", f.session(t, active), true},
		{"member API key", f.apiKey(t, active), true},
		{"session of a member who must change their password", pendingSession, false},
		{"API key of a member who must change their password", pendingKey, false},
		{"session of an inactive member", inactiveSession, false},
		{"API key of an inactive member", inactiveKey, false},
		{"signed-out session", signedOutSession, false},
		{"session from before signing out everywhere", everywhereSession, false},
		{"expired API key", expiredKey, false},
		{"member whose role cannot see runs", f.session(t, noIngestion), false},
		{"service account key whose role can see runs", readerKey.Key, true},
		{"service account key whose role cannot see runs", blindKey.Key, false},
		{"unknown token", "not-a-token", false},
		{"no token without anonymous access", "", false},
	}

	h := f.hub(cfg)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reply, err := h.connecting(ctx, tc.token)
			rest := restStatus(f, cfg, tc.token)
			if tc.admit {
				require.NoError(t, err)
				require.NotNil(t, reply.Credentials)
				assert.NotEmpty(t, reply.Credentials.UserID)
				assert.Equal(t, http.StatusOK, rest, "REST admits it too")
			} else {
				assert.ErrorIs(t, err, centrifuge.ErrorPermissionDenied)
				assert.NotEqual(t, http.StatusOK, rest, "REST refuses it too")
			}
		})
	}
}

// Without a token the connection is the anonymous visitor, admitted only when anonymous access is on and its role can see runs, as on REST.
func TestConnectAnonymousFollowsTheAnonymousRole(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	_, err := f.db.Exec(ctx, `INSERT INTO roles (name, description) VALUES ('no-ingestion', 'Cannot see runs')`)
	require.NoError(t, err)

	for role, admit := range map[string]bool{"user": true, "no-ingestion": false} {
		t.Run(role, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Auth.Anonymous.Enabled = true
			cfg.Auth.Anonymous.Role = role

			_, err := f.hub(cfg).connecting(ctx, "")
			rest := restStatus(f, cfg, "")
			if admit {
				require.NoError(t, err)
				assert.Equal(t, http.StatusOK, rest)
			} else {
				assert.ErrorIs(t, err, centrifuge.ErrorPermissionDenied)
				assert.Equal(t, http.StatusForbidden, rest)
			}
		})
	}
}

// A sign-out state that cannot be read refuses the connection as a server error rather than admitting it.
func TestConnectFailsClosedWhenSignOutStateIsUnreadable(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	u := f.member(t, "kim", "user")
	token := f.session(t, u)

	broken := auth.NewService(auth.NewPostgresRepository(f.db), f.userSvc, auth.WithRevocationStore(unreadableRevocations{}))
	_, err := NewHub(f.userSvc, broken, &config.Config{}).connecting(ctx, token)
	assert.ErrorIs(t, err, centrifuge.ErrorInternal)
}

type unreadableRevocations struct{}

func (unreadableRevocations) Revoke(context.Context, []byte, time.Time) error {
	return errors.New("database down")
}

func (unreadableRevocations) Revoked(context.Context, []byte) (bool, error) {
	return false, errors.New("database down")
}

// Each channel is open only to connections whose role may read the same data over REST: run events need ingestion:view and search reindex progress needs users:manage, like the admin reindex status.
func TestSubscribeFollowsChannelPermissions(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()

	admin := f.member(t, "admin", "admin")
	member := f.member(t, "member", "user")

	anonCfg := &config.Config{}
	anonCfg.Auth.Anonymous.Enabled = true
	anonCfg.Auth.Anonymous.Role = "user"

	cases := []struct {
		name    string
		cfg     *config.Config
		token   string
		allowed map[string]bool
	}{
		{"admin", &config.Config{}, f.session(t, admin), map[string]bool{"job_runs": true, "search_reindex": true, "other": false}},
		{"member", &config.Config{}, f.session(t, member), map[string]bool{"job_runs": true, "search_reindex": false, "other": false}},
		{"anonymous visitor", anonCfg, "", map[string]bool{"job_runs": true, "search_reindex": false, "other": false}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := f.hub(tc.cfg)
			reply, err := h.connecting(ctx, tc.token)
			require.NoError(t, err)
			clientCtx := reply.Context
			if clientCtx == nil {
				clientCtx = ctx
			}
			for channel, allowed := range tc.allowed {
				err := h.subscribing(clientCtx, channel)
				if allowed {
					assert.NoError(t, err, channel)
				} else {
					assert.ErrorIs(t, err, centrifuge.ErrorPermissionDenied, channel)
				}
			}
		})
	}

	// Permissions are read when subscribing, so a role that loses ingestion:view stops an open connection from subscribing again.
	t.Run("role changed after connecting", func(t *testing.T) {
		_, err := f.db.Exec(ctx, `INSERT INTO roles (name, description) VALUES ('no-ingestion', 'Cannot see runs')`)
		require.NoError(t, err)
		demoted := f.member(t, "demoted", "user")
		h := f.hub(&config.Config{})
		reply, err := h.connecting(ctx, f.session(t, demoted))
		require.NoError(t, err)
		clientCtx := reply.Context
		if clientCtx == nil {
			clientCtx = ctx
		}

		_, err = f.db.Exec(ctx, `UPDATE user_roles SET role_id = $1 WHERE user_id = $2`, f.roleID(t, "no-ingestion"), demoted.ID)
		require.NoError(t, err)
		assert.ErrorIs(t, h.subscribing(clientCtx, "job_runs"), centrifuge.ErrorPermissionDenied)
	})
}

// sessionExpiringIn mints a session token for u, as a sign-in would, that expires after ttl.
func (f *hubFixture) sessionExpiringIn(t *testing.T, u *user.User, ttl time.Duration) (string, time.Time) {
	t.Helper()
	key, err := f.authSvc.GetSigningKey(context.Background())
	require.NoError(t, err)
	now := time.Now()
	expires := now.Add(ttl)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &auth.Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.New().String(),
			Subject:   u.ID,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expires),
		},
	}).SignedString(key)
	require.NoError(t, err)
	return token, expires
}

// A connection is due for a fresh check within a minute, or when its session token runs out if that is sooner, so a credential REST stops accepting does not keep an open socket.
func TestConnectionIsCheckedAgainBeforeLong(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	h := f.hub(&config.Config{})
	member := f.member(t, "member", "user")

	before := time.Now().Unix()
	reply, err := h.connecting(ctx, f.apiKey(t, member))
	require.NoError(t, err)
	assert.Greater(t, reply.Credentials.ExpireAt, before)
	assert.LessOrEqual(t, reply.Credentials.ExpireAt, time.Now().Add(refreshInterval).Unix())

	token, expires := f.sessionExpiringIn(t, member, 20*time.Second)
	reply, err = h.connecting(ctx, token)
	require.NoError(t, err)
	assert.Equal(t, expires.Unix(), reply.Credentials.ExpireAt)

	refreshed, lost, err := h.refreshing(reply.Context, []string{"job_runs"})
	require.NoError(t, err)
	assert.False(t, refreshed.Expired)
	assert.Empty(t, lost)
	assert.Equal(t, expires.Unix(), refreshed.ExpireAt)
}

// Whatever ends a credential on REST ends an open connection at its next check and refuses its next subscription, with the principal read afresh rather than taken from when it connected.
func TestOpenConnectionEndsWithItsCredential(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	h := f.hub(&config.Config{})
	_, err := f.db.Exec(ctx, `INSERT INTO roles (name, description) VALUES ('no-ingestion', 'Cannot see runs')`)
	require.NoError(t, err)
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		_, err := f.db.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}

	type credential struct {
		token string
		end   func(t *testing.T)
	}
	cases := map[string]func(t *testing.T) credential{
		"signed out": func(t *testing.T) credential {
			token := f.session(t, f.member(t, "signed-out", "user"))
			return credential{token, func(t *testing.T) { require.NoError(t, f.authSvc.RevokeToken(ctx, token)) }}
		},
		"signed out everywhere": func(t *testing.T) credential {
			u := f.member(t, "everywhere", "user")
			return credential{f.session(t, u), func(t *testing.T) {
				exec(t, `UPDATE users SET sessions_invalidated_at = now() + interval '2 seconds' WHERE id = $1`, u.ID)
			}}
		},
		"role can no longer see runs": func(t *testing.T) credential {
			u := f.member(t, "demoted", "user")
			return credential{f.session(t, u), func(t *testing.T) {
				exec(t, `UPDATE user_roles SET role_id = $1 WHERE user_id = $2`, f.roleID(t, "no-ingestion"), u.ID)
			}}
		},
		"deactivated": func(t *testing.T) credential {
			u := f.member(t, "deactivated", "user")
			return credential{f.session(t, u), func(t *testing.T) { exec(t, `UPDATE users SET active = false WHERE id = $1`, u.ID) }}
		},
		"API key deleted": func(t *testing.T) credential {
			u := f.member(t, "key-deleted", "user")
			return credential{f.apiKey(t, u), func(t *testing.T) { exec(t, `DELETE FROM api_keys WHERE user_id = $1`, u.ID) }}
		},
		"password reset by an admin": func(t *testing.T) credential {
			u := f.member(t, "reset", "user")
			return credential{f.apiKey(t, u), func(t *testing.T) {
				exec(t, `UPDATE users SET must_change_password = true WHERE id = $1`, u.ID)
			}}
		},
		"service account role can no longer see runs": func(t *testing.T) credential {
			sa, err := f.saSvc.Create(ctx, serviceaccount.CreateInput{Name: "reader", RoleIDs: []string{f.roleID(t, "user")}}, nil)
			require.NoError(t, err)
			key, err := f.saSvc.CreateAPIKey(ctx, sa.ID, "ws", nil)
			require.NoError(t, err)
			return credential{key.Key, func(t *testing.T) {
				exec(t, `UPDATE service_account_roles SET role_id = $1 WHERE service_account_id = $2`, f.roleID(t, "no-ingestion"), sa.ID)
			}}
		},
	}

	for name, newCredential := range cases {
		t.Run(name, func(t *testing.T) {
			c := newCredential(t)
			reply, err := h.connecting(ctx, c.token)
			require.NoError(t, err)

			refreshed, _, err := h.refreshing(reply.Context, []string{"job_runs"})
			require.NoError(t, err)
			require.False(t, refreshed.Expired, "still valid before the change")
			require.NoError(t, h.subscribing(reply.Context, "job_runs"))

			c.end(t)

			refreshed, _, err = h.refreshing(reply.Context, []string{"job_runs"})
			require.NoError(t, err)
			assert.True(t, refreshed.Expired, "the open connection ends")
			assert.ErrorIs(t, h.subscribing(reply.Context, "job_runs"), centrifuge.ErrorPermissionDenied, "and cannot subscribe again")
		})
	}

	// Losing only the permission for one channel leaves the connection open but drops that channel.
	t.Run("no longer allowed one channel", func(t *testing.T) {
		u := f.member(t, "former-admin", "admin")
		reply, err := h.connecting(ctx, f.session(t, u))
		require.NoError(t, err)
		require.NoError(t, h.subscribing(reply.Context, "search_reindex"))

		exec(t, `UPDATE user_roles SET role_id = $1 WHERE user_id = $2`, f.roleID(t, "user"), u.ID)

		refreshed, lost, err := h.refreshing(reply.Context, []string{"job_runs", "search_reindex"})
		require.NoError(t, err)
		assert.False(t, refreshed.Expired)
		assert.Equal(t, []string{"search_reindex"}, lost)
		assert.ErrorIs(t, h.subscribing(reply.Context, "search_reindex"), centrifuge.ErrorPermissionDenied)
	})
}

type countingToucher struct {
	mu      sync.Mutex
	touched map[string]int
}

func (c *countingToucher) Touch(userID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.touched[userID]++
}

func (c *countingToucher) count(userID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.touched[userID]
}

// Opening a connection is the member's activity, but its periodic check is not, so a tab left open does not keep the member looking active.
func TestPeriodicCheckIsNotActivity(t *testing.T) {
	f := newHubFixture(t)
	ctx := context.Background()
	toucher := &countingToucher{touched: map[string]int{}}
	common.SetLastSeenTracker(toucher)
	t.Cleanup(func() { common.SetLastSeenTracker(nil) })

	h := f.hub(&config.Config{})
	member := f.member(t, "idle", "user")
	reply, err := h.connecting(ctx, f.session(t, member))
	require.NoError(t, err)
	require.Equal(t, 1, toucher.count(member.ID), "connecting counts as activity")

	for range 3 {
		refreshed, _, err := h.refreshing(reply.Context, []string{"job_runs"})
		require.NoError(t, err)
		require.False(t, refreshed.Expired)
	}
	assert.Equal(t, 1, toucher.count(member.ID), "periodic checks do not")
}
