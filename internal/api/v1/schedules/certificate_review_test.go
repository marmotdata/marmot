package schedules

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// betweenReads lets something else happen right after the nth time a pipeline is read.
type betweenReads struct {
	runs.ScheduleRepository
	n    int
	then func()
}

func (b *betweenReads) GetSchedule(ctx context.Context, id string) (*runs.Schedule, error) {
	s, err := b.ScheduleRepository.GetSchedule(ctx, id)
	if b.n--; b.n == 0 {
		b.then()
	}
	return s, err
}

func putAs(h *Handler, id, name, credential, token, password, fingerprint string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(UpdateScheduleRequest{Name: "home", PluginID: "schedtest-guarded", Enabled: true, Config: map[string]interface{}{"host": "pve", "password": password, pluginsdk.CertificateFingerprintField: fingerprint}})
	ctx := context.WithValue(context.Background(), common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: "u-" + name, Username: strings.ToLower(name), Name: name, Active: true}))
	ctx = context.WithValue(ctx, common.ContextKey("credential"), auth.Credential{Type: credential})
	r := httptest.NewRequest(http.MethodPut, "/api/v1/ingestion/schedules/"+id, strings.NewReader(string(body))).WithContext(ctx)
	r.SetPathValue("id", id)
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.updateSchedule(rec, r)
	return rec
}

// An app may save a pipeline with the certificate it already trusts. When a person puts another one in its place while the app's save is under way, theirs has to stay, and the record must not name anybody for what the app sent.
func TestAnAppsSaveDoesNotBringAReplacedCertificateBack(t *testing.T) {
	registerGuardedPlugin(t)
	for n, when := range map[int]string{1: "after the check of who may trust", 2: "right before the write"} {
		t.Run(when, func(t *testing.T) {
			key, err := crypto.GenerateKey()
			require.NoError(t, err)
			enc, err := crypto.NewEncryptor(key)
			require.NoError(t, err)
			repo := runs.NewSchedulePostgresRepository(pgtest.TempDB(t))
			svc := runs.NewScheduleService(repo)
			person := NewHandler(svc, nil, nil, nil, enc, &config.Config{}, true)
			person.authSvc = appTokens{}

			made, err := svc.CreateSchedule(context.Background(), "home", "schedtest-guarded", map[string]interface{}{"host": "pve"}, "", true, false, false, nil)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, putAs(person, made.ID, "Bob", auth.CredentialSession, "own", "hunter2", trustedFingerprint).Code)

			app := NewHandler(runs.NewScheduleService(&betweenReads{ScheduleRepository: repo, n: n, then: func() {
				require.Equal(t, http.StatusOK, putAs(person, made.ID, "Bob", auth.CredentialSession, "own", "hunter2", shownFingerprint).Code)
			}}), nil, nil, nil, enc, &config.Config{}, true)
			app.authSvc = appTokens{}
			rec := putAs(app, made.ID, "Alice", auth.CredentialSession, "app", plugin.SensitiveMask, trustedFingerprint)
			assert.GreaterOrEqual(t, rec.Code, http.StatusBadRequest, "the app is told that its save did not go through")

			got, err := svc.GetSchedule(context.Background(), made.ID)
			require.NoError(t, err)
			assert.Equal(t, shownFingerprint, runs.CertificateFingerprint(got.Config), "the certificate Bob trusted last")
			assert.Equal(t, shownFingerprint, got.Certificate.Fingerprint)
			assert.Equal(t, "Bob", got.Certificate.TrustedBy, "Alice trusted nothing")
		})
	}
}

// A pipeline that ran without a trusted certificate met one an authority vouches for. A self-made one at the same settings is a changed one, so it is never offered in one step.
func TestASourceThatProvedItselfBeforeIsNoFirstLook(t *testing.T) {
	registerGuardedPlugin(t)
	ctx := context.Background()
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pgtest.TempDB(t)))
	h := NewHandler(svc, nil, nil, nil, nil, &config.Config{}, false)
	look := func(name string, ran bool) *runs.UntrustedCertificate {
		t.Helper()
		settings := map[string]interface{}{"host": "pve"}
		schedule, err := svc.CreateSchedule(ctx, name, "schedtest-guarded", settings, "", true, false, false, nil)
		require.NoError(t, err)
		for _, succeeded := range []bool{true, false} {
			run, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
			require.NoError(t, err)
			_, err = svc.ClaimJobRun(ctx, run.ID, "worker")
			require.NoError(t, err)
			require.NoError(t, svc.StartJobRun(ctx, run.ID))
			require.NoError(t, svc.CompleteJobRun(ctx, run.ID, ran && succeeded, nil, 0, 0, 0, 0, 0))
		}
		rec, resp := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-guarded", ScheduleID: schedule.ID, Config: map[string]interface{}{"host": "pve"}})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotNil(t, resp.Result.Certificate)
		return resp.Result.Certificate
	}
	assert.False(t, look("never ran well", false).Changed)
	assert.True(t, look("ran well before", true).Changed)
}

// The record says that an API key was used however long the name is.
func TestTheRecordSaysAnAPIKeyWasUsedForALongName(t *testing.T) {
	registerGuardedPlugin(t)
	h, repo, _ := newTestHandler(t, storedSchedule("schedtest-guarded"))
	name := strings.TrimSpace(strings.Repeat("महेन्द्र ", 8))
	require.Equal(t, http.StatusOK, putAs(h, "sched-1", name, auth.CredentialUserAPIKey, "", "hunter2", shownFingerprint).Code)
	assert.Contains(t, repo.schedules["sched-1"].Certificate.TrustedBy, "(API key)")
}

// Who may not see a pipeline's own settings does not get this one beside them.
func TestTheFingerprintIsWithheldWithTheSettings(t *testing.T) {
	registerGuardedPlugin(t)
	h, _, _ := newTestHandler(t, storedSchedule("schedtest-guarded"))
	require.Equal(t, http.StatusOK, putAs(h, "sched-1", "Alice", auth.CredentialUserAPIKey, "", "hunter2", shownFingerprint).Code)
	assert.Contains(t, doGetAs(h, "ingestion:view", "ingestion:manage").Body.String(), shownFingerprint)
	assert.NotContains(t, doGetAs(h, "ingestion:view").Body.String(), shownFingerprint)
}
