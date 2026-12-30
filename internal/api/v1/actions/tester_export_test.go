package actions

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// breaking calls then after the first write.
type breaking struct {
	http.ResponseWriter
	once *sync.Once
	then func()
}

func (b breaking) Write(p []byte) (int, error) {
	n, err := b.ResponseWriter.Write(p)
	b.once.Do(b.then)
	return n, err
}

func TestTesterAFailedExportDoesNotLookLikeAWholeOne(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	require.NoError(t, pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		// More than two batches
		for range 1100 {
			if err := core.Append(ctx, tx, time.Now(), core.Entry{Kind: core.EventRead, Actor: "user:alice", Detail: map[string]any{"said": strings.Repeat("x", 100)}}); err != nil {
				return err
			}
		}
		return nil
	}))
	h := &Handler{service: core.NewService(core.Config{}, core.Deps{DB: db}), db: db}
	admin := &user.User{ID: uuid.NewString(), Username: "admin", Active: true, Roles: []user.Role{{Name: "admin", Permissions: []user.Permission{{ResourceType: "tool", Action: "manage"}, {ResourceType: "assets", Action: "view"}}}}}
	rename := func(from, to string) {
		_, err := db.Exec(ctx, `ALTER TABLE `+from+` RENAME TO `+to)
		assert.NoError(t, err)
	}
	during := func() {}
	who := admin
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, auth.Principal(auth.NewUserPrincipal(who))))
		h.exportLog(breaking{w, &sync.Once{}, during}, r)
	}))
	defer srv.Close()
	get := func() (*http.Response, string, error) {
		res, err := http.Get(srv.URL) //nolint:gosec,noctx // the test's own server
		if err != nil {
			return nil, "", err
		}
		defer res.Body.Close() //nolint:errcheck // nothing to do about it in a test
		body, err := io.ReadAll(res.Body)
		return res, string(body), err
	}

	res, body, err := get()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode)
	v, err := core.VerifyExport(strings.NewReader(body), core.LogHead{})
	require.NoError(t, err)
	assert.True(t, v.Valid, v.Problem)
	assert.EqualValues(t, 1100, v.Entries)

	// Before the first byte
	rename("task_action_events", "gone")
	res, body, err = get()
	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, res.StatusCode)
	assert.Empty(t, res.Header.Get("Content-Disposition"))
	assert.Contains(t, res.Header.Get("Content-Type"), "application/json")
	assert.True(t, json.Valid([]byte(body)), body)
	assert.NotContains(t, body, "task_action_events")
	rename("gone", "task_action_events")

	// After it
	during = func() { rename("task_action_events", "gone") }
	_, body, err = get()
	require.Error(t, err, "the client must see that it was cut")
	v, err = core.VerifyExport(strings.NewReader(body), core.LogHead{})
	require.NoError(t, err)
	assert.False(t, v.Valid)
	during = func() {}
	rename("gone", "task_action_events")

	who = &user.User{ID: uuid.NewString(), Username: "bob", Active: true}
	res, _, err = get()
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, res.StatusCode)
}
