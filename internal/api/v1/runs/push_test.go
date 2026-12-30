package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
)

func (e batchEnv) call(t *testing.T, as auth.Principal, handle http.HandlerFunc, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, as))
	rec := httptest.NewRecorder()
	handle(rec, req)
	return rec.Code, rec.Body.String()
}

func (e batchEnv) start(t *testing.T, as auth.Principal, config string) string {
	t.Helper()
	code, body := e.call(t, as, e.handler.startRun, `{"pipeline_name":"warehouse","source_name":"postgresql","config":`+config+`}`)
	require.Equal(t, http.StatusOK, code, body)
	var run plugin.Run
	require.NoError(t, json.Unmarshal([]byte(body), &run))
	return run.RunID
}

func pushOf(runID string) string {
	return fmt.Sprintf(`{"run_id":%q,"pipeline_name":"warehouse","source_name":"postgresql","assets":[{"name":"orders","mrn":%q,"type":"Table","providers":["PostgreSQL"]}],`+
		`"zone_bindings":[{"provider":"PostgreSQL","host":"db:5432","zone":"prod"}],"run_history":[{"asset_mrn":%q,"run_id":"r","job_name":"j","event_type":"COMPLETE","event_time":"2026-01-01T00:00:00Z"}]}`, runID, ordersMRN, ordersMRN)
}

// nothingWritten checks that a refused push left no asset, zone binding or run history behind.
func (e batchEnv) nothingWritten(t *testing.T) {
	t.Helper()
	assert.False(t, e.exists(t, ordersMRN))
	for _, table := range []string{"zone_bindings", "run_history"} {
		var n int
		require.NoError(t, e.pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n))
		assert.Zero(t, n, table)
	}
}

func person(id string) auth.Principal {
	return auth.NewUserPrincipal(&user.User{ID: id, Username: id, Name: id})
}

func account(id string, roles ...string) auth.Principal {
	return auth.NewServiceAccountPrincipal(id, id, roles, []string{"ingestion:manage"})
}

// The push is taken from the account that started the run, whichever object stands for it in the later request.
func TestPush_FromWhoeverStartedTheRun(t *testing.T) {
	for name, who := range map[string]func() auth.Principal{
		"a person":          func() auth.Principal { return person("ana") },
		"a service account": func() auth.Principal { return account("ci") },
		"an operator's pod": auth.NewOperatorPrincipal,
	} {
		for _, config := range []string{`{}`, `{"zone":"prod"}`} {
			t.Run(name+" "+config, func(t *testing.T) {
				e := newBatchEnv(t)
				run := e.start(t, who(), config)
				for range 2 {
					code, body := e.call(t, who(), e.handler.batchCreateAssets, pushOf(run))
					require.Equal(t, http.StatusOK, code, body)
				}
				assert.True(t, e.exists(t, ordersMRN))
				code, body := e.call(t, who(), e.handler.completeRun, `{"run_id":"`+run+`","status":"completed"}`)
				require.Equal(t, http.StatusOK, code, body)
			})
		}
	}
}

func TestPush_FromAnotherAccountIsRefused(t *testing.T) {
	e := newBatchEnv(t)
	run := e.start(t, person("ana"), `{"zone":"prod"}`)
	scheduled, err := e.runs.StartRunAs(t.Context(), "warehouse", "postgresql", "ana", "schedule:1", plugin.RawPluginConfig{})
	require.NoError(t, err)
	ownerless, err := e.runs.StartRun(t.Context(), "warehouse", "postgresql", "ana", plugin.RawPluginConfig{})
	require.NoError(t, err)
	for _, runID := range []string{run, scheduled.RunID, ownerless.RunID} {
		// A service account may have a person's id or name, and an administrator is another account too.
		for _, as := range []auth.Principal{person("bob"), person("an"), account("ana"), account("root", auth.AdminRoleName), auth.NewOperatorPrincipal()} {
			code, body := e.call(t, as, e.handler.batchCreateAssets, pushOf(runID))
			assert.Equal(t, http.StatusForbidden, code, body)
			assert.Contains(t, body, "Start a run of your own")
		}
	}
	e.nothingWritten(t)
}

func TestPush_AfterTheRunEndedIsRefused(t *testing.T) {
	for _, status := range []plugin.RunStatus{plugin.StatusCompleted, plugin.StatusFailed, plugin.StatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			e := newBatchEnv(t)
			run := e.start(t, person("ana"), `{}`)
			require.NoError(t, e.runs.CompleteRun(t.Context(), run, status, nil, ""))
			code, body := e.call(t, person("ana"), e.handler.batchCreateAssets, pushOf(run))
			assert.Equal(t, http.StatusConflict, code, body)
			assert.Contains(t, body, "Run it again")
			_, err := e.runs.ProcessEntities(t.Context(), run, nil, nil, nil, nil, nil, "warehouse", "postgresql")
			assert.Error(t, err)
			e.nothingWritten(t)
		})
	}
}

type failsToStore struct{ storeFailingRuns }

func (failsToStore) GetByRunID(context.Context, string) (*plugin.Run, error) {
	return &plugin.Run{Owner: "service_account:sa-1", Status: plugin.StatusRunning}, nil
}

func (failsToStore) WaitForRemoval(context.Context, string) error { return nil }

func TestPush_KeepsTheStoresErrorOutOfTheAnswer(t *testing.T) {
	code, body := serveRoute(t, &Handler{runService: failsToStore{}}, routeCall{"batch", http.MethodPost, "/", nil, `{"run_id":"r"}`, (*Handler).batchCreateAssets})
	assert.Equal(t, http.StatusInternalServerError, code)
	assert.NotContains(t, body.Error, "SQLSTATE")
}

// Renewing and completing are asked of the same account, also when another of its keys, or another pod of the operator, takes the run over.
func TestRenewAndComplete_OnlyByWhoeverStartedTheRun(t *testing.T) {
	for name, who := range map[string]func() auth.Principal{
		"a person":          func() auth.Principal { return person("ana") },
		"a service account": func() auth.Principal { return account("ci") },
		"an operator's pod": auth.NewOperatorPrincipal,
	} {
		t.Run(name, func(t *testing.T) {
			e := newBatchEnv(t)
			run := e.start(t, who(), `{"zone":"prod"}`)
			end := `{"run_id":"` + run + `","status":"failed"}`
			for _, as := range []auth.Principal{person("bob"), account("ana"), account("root", auth.AdminRoleName)} {
				code, body := e.call(t, as, e.handler.renewRun, `{"run_id":"`+run+`"}`)
				assert.Equal(t, http.StatusForbidden, code, body)
				code, body = e.call(t, as, e.handler.completeRun, end)
				assert.Equal(t, http.StatusForbidden, code, body)
				assert.Contains(t, body, "Start a run of your own")
			}
			got, err := e.runs.GetByRunID(t.Context(), run)
			require.NoError(t, err)
			assert.Equal(t, plugin.StatusRunning, got.Status)

			code, body := e.call(t, who(), e.handler.renewRun, `{"run_id":"`+run+`"}`)
			assert.Equal(t, http.StatusOK, code, body)
			code, body = e.call(t, who(), e.handler.completeRun, `{"run_id":"`+run+`","status":"completed"}`)
			assert.Equal(t, http.StatusOK, code, body)
			code, _ = e.call(t, who(), e.handler.renewRun, `{"run_id":"`+run+`"}`)
			assert.Equal(t, http.StatusConflict, code)
			code, _ = e.call(t, who(), e.handler.completeRun, `{"run_id":"`+run+`","status":"completed"}`)
			assert.Equal(t, http.StatusBadRequest, code)
		})
	}
}

// A client that is on its way out still ends its run.
func TestComplete_AfterTheCallerHasGone(t *testing.T) {
	e := newBatchEnv(t)
	run := e.start(t, person("ana"), `{}`)
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), common.PrincipalContextKey, person("ana")))
	cancel()
	rec := httptest.NewRecorder()
	e.handler.completeRun(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"run_id":"`+run+`","status":"cancelled"}`)).WithContext(ctx))
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}
