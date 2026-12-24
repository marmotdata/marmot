package sample

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/sample"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func TestWhoMayDoWhat(t *testing.T) {
	ctx := context.Background()
	db := pgtest.TempDB(t)
	users := user.NewService(user.NewPostgresRepository(db))
	tokens := auth.NewService(auth.NewPostgresRepository(db), users)
	common.SetAudienceResolver(auth.NewFlatAudience(db))
	person := func(name, role string) string {
		u, err := users.Create(ctx, user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		_, err = db.Exec(ctx, "UPDATE users SET must_change_password = false WHERE id = $1", u.ID)
		require.NoError(t, err)
		token, err := tokens.GenerateToken(ctx, u, nil)
		require.NoError(t, err)
		return token
	}
	ana, ben := person("ana", "admin"), person("ben", "user")
	ready := make(chan struct{})
	close(ready)
	on := sample.New(sample.Deps{DB: db, Ready: ready})
	call := func(s *sample.Sample, token, method string) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		for _, rt := range NewHandler(s, users, tokens, &config.Config{}).Routes() {
			handler := rt.Handler
			for _, m := range slices.Backward(rt.Middleware) {
				handler = m(handler)
			}
			mux.HandleFunc(rt.Method+" "+rt.Path, handler)
		}
		r, w := httptest.NewRequest(method, "/api/v1/sample", nil), httptest.NewRecorder()
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		mux.ServeHTTP(w, r)
		return w
	}

	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		require.Equal(t, http.StatusUnauthorized, call(on, "", method).Code, method)
		require.Equal(t, http.StatusForbidden, call(on, ben, method).Code, method)
		require.Equal(t, http.StatusNotFound, call(nil, ana, method).Code, "%s where it is switched off", method)
	}

	var st sample.Status
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		w := call(on, ana, method)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &st))
		require.Equal(t, sample.Status{State: sample.Absent, Source: sample.Source, Questions: []sample.Question{}, Ties: []sample.Tie{}}, st)
	}
	pgtest.SeedAsset(t, db)
	require.Equal(t, http.StatusConflict, call(on, ana, http.MethodPost).Code, "a catalog that holds something")
}
