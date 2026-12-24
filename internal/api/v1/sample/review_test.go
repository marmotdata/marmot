package sample

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/sample"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// Who removed the sample is one of the two things kept about it, also when it was a service account.
func TestARemovalByAServiceAccountSaysWho(t *testing.T) {
	ctx := context.Background()
	db := pgtest.TempDB(t)
	users, accounts := user.NewService(user.NewPostgresRepository(db)), serviceaccount.NewService(serviceaccount.NewPostgresRepository(db))
	common.SetServiceAccountService(accounts)
	t.Cleanup(func() { common.SetServiceAccountService(nil) })
	var role string
	require.NoError(t, db.QueryRow(ctx, "SELECT id::text FROM roles WHERE name = 'admin'").Scan(&role))
	robot, err := accounts.Create(ctx, serviceaccount.CreateInput{Name: "terraform", RoleIDs: []string{role}}, nil)
	require.NoError(t, err)
	key, err := accounts.CreateAPIKey(ctx, robot.ID, "key", nil)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO instance_settings (key, value) VALUES ('sample', '{"state": "loaded"}')`)
	require.NoError(t, err)

	ready := make(chan struct{})
	close(ready)
	routes := NewHandler(sample.New(sample.Deps{DB: db, Ready: ready}), users, auth.NewService(auth.NewPostgresRepository(db), users), &config.Config{}).Routes()
	remove := routes[slices.IndexFunc(routes, func(r common.Route) bool { return r.Method == http.MethodDelete })]
	handler := remove.Handler
	for _, m := range slices.Backward(remove.Middleware) {
		handler = m(handler)
	}
	r, w := httptest.NewRequest(http.MethodDelete, "/api/v1/sample", nil), httptest.NewRecorder()
	r.Header.Set("X-API-Key", key.Key)
	handler(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var by string
	require.NoError(t, db.QueryRow(ctx, "SELECT coalesce(value ->> 'removed_by', '') FROM instance_settings WHERE key = 'sample'").Scan(&by))
	require.NotEmpty(t, by)
}
