package runs

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// homeSource reads a server at home whose certificate it only trusts by its fingerprint.
type homeSource struct{ url string }

func (homeSource) Validate(config plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return config, nil
}

func (s homeSource) Discover(ctx context.Context, config plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	fingerprint, _ := config[pluginsdk.CertificateFingerprintField].(string)
	trust := pluginsdk.CertificateTrust{Product: "home server", Where: "the one it shows under Settings", Fingerprint: fingerprint}
	transport := pluginsdk.HTTPTransport(ctx)
	transport.TLSClientConfig = trust.TLSConfig()
	defer transport.CloseIdleConnections()
	resp, err := (&http.Client{Transport: transport}).Get(s.url)
	if err != nil {
		return nil, trust.Explain(err)
	}
	return &plugin.DiscoveryResult{}, resp.Body.Close()
}

func homeServer(t *testing.T) homeSource {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	return homeSource{url: server.URL}
}

// Fingerprints of no certificate in these tests.
var (
	oneFingerprint     = strings.TrimSuffix(strings.Repeat("AA:", 32), ":")
	anotherFingerprint = strings.TrimSuffix(strings.Repeat("BB:", 32), ":")
)

func TestConnectionStopsAtACertificate(t *testing.T) {
	t.Parallel()
	source, ctx := homeServer(t), context.Background()
	config := plugin.RawPluginConfig{}

	first := TestConnection(ctx, pluginsdk.Meta{}, source, config, time.Minute)
	require.NotNil(t, first.Certificate)
	assert.False(t, first.Succeeded)
	assert.False(t, first.Certificate.Changed)
	assert.Equal(t, "home server", first.Certificate.Product)
	assert.Equal(t, "the one it shows under Settings", first.Certificate.Where)

	config[pluginsdk.CertificateFingerprintField] = first.Certificate.Fingerprint
	trusted := TestConnection(ctx, pluginsdk.Meta{}, source, config, time.Minute)
	assert.True(t, trusted.Succeeded, trusted.Error)
	assert.Nil(t, trusted.Certificate)

	config[pluginsdk.CertificateFingerprintField] = oneFingerprint
	changed := TestConnection(ctx, pluginsdk.Meta{}, source, config, time.Minute)
	require.NotNil(t, changed.Certificate)
	assert.True(t, changed.Certificate.Changed)
	assert.Equal(t, first.Certificate.Fingerprint, changed.Certificate.Fingerprint)
}

func TestCompareCertificate(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	config := func(fingerprint string) map[string]interface{} {
		return map[string]interface{}{pluginsdk.CertificateFingerprintField: fingerprint}
	}
	stored := &Schedule{Config: config(oneFingerprint), Certificate: &TrustedCertificate{Fingerprint: oneFingerprint, TrustedBy: "Alice", TrustedAt: &at}}

	first := UntrustedCertificate{Fingerprint: anotherFingerprint}
	first.Compare(nil, nil)
	assert.Equal(t, UntrustedCertificate{Fingerprint: anotherFingerprint}, first)
	first.Compare(nil, &Schedule{Config: config("")})
	assert.Equal(t, UntrustedCertificate{Fingerprint: anotherFingerprint}, first)

	saved := UntrustedCertificate{Fingerprint: anotherFingerprint, Changed: true}
	saved.Compare(config(strings.ToLower(oneFingerprint)), stored)
	assert.Equal(t, UntrustedCertificate{Fingerprint: anotherFingerprint, Changed: true, TrustedFingerprint: oneFingerprint, TrustedBy: "Alice", TrustedAt: &at}, saved)

	// Emptying the setting in the form does not make a changed certificate a first one.
	emptied := UntrustedCertificate{Fingerprint: anotherFingerprint}
	emptied.Compare(config(""), stored)
	assert.Equal(t, saved, emptied)

	// Nor does saving it emptied.
	savedEmpty := UntrustedCertificate{Fingerprint: anotherFingerprint}
	savedEmpty.Compare(config(""), &Schedule{Config: config(""), Certificate: stored.Certificate})
	assert.Equal(t, saved, savedEmpty)

	// Marmot does not depend on the plugin to say that it changed.
	unsaid := UntrustedCertificate{Fingerprint: anotherFingerprint}
	unsaid.Compare(config(oneFingerprint), nil)
	assert.Equal(t, UntrustedCertificate{Fingerprint: anotherFingerprint, Changed: true, TrustedFingerprint: oneFingerprint}, unsaid)

	// The certificate the saved pipeline trusts is no other one.
	same := UntrustedCertificate{Fingerprint: oneFingerprint}
	same.Compare(config(""), stored)
	assert.Equal(t, UntrustedCertificate{Fingerprint: oneFingerprint}, same)
}

// A release before this one kept only the setting, so what was trusted then is known, though not who trusted it.
func TestEmptyingKeepsWhatAnOlderReleaseTrusted(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	empty := map[string]interface{}{pluginsdk.CertificateFingerprintField: ""}
	for name, before := range map[string]string{"no record": "NULL", "a record of another": "'" + anotherFingerprint + "'"} {
		schedule, err := svc.CreateScheduleWithDetails(ctx, name, "home", empty, "", true, false, false, nil, ScheduleDetails{})
		require.NoError(t, err)
		_, err = repo.db.Exec(ctx, `UPDATE ingestion_schedules SET config = $1, certificate_fingerprint = `+before+`, certificate_trusted_by = 'Alice', certificate_trusted_at = NOW() WHERE id = $2`, `{"certificate_fingerprint": "`+oneFingerprint+`"}`, schedule.ID)
		require.NoError(t, err)

		_, err = svc.UpdateScheduleWithDetails(ctx, schedule.ID, name, "home", empty, "", true, false, false, ScheduleDetails{ChangedBy: "Bob"})
		require.NoError(t, err)
		stored, err := svc.GetSchedule(ctx, schedule.ID)
		require.NoError(t, err)
		assert.Equal(t, &TrustedCertificate{Fingerprint: oneFingerprint}, stored.Certificate, name)

		shown := UntrustedCertificate{Fingerprint: anotherFingerprint}
		shown.Compare(empty, stored)
		assert.True(t, shown.Changed, name)
	}
}

func TestCheckCertificateField(t *testing.T) {
	t.Parallel()
	for _, value := range []interface{}{nil, "", oneFingerprint, strings.ToLower(oneFingerprint)} {
		assert.NoError(t, CheckCertificateField(map[string]interface{}{pluginsdk.CertificateFingerprintField: value}), "%q", value)
	}
	for _, value := range []interface{}{" ", "\u00a0" + oneFingerprint, oneFingerprint + "\u3000", "AA", 7.0, true, []interface{}{oneFingerprint}} {
		assert.Error(t, CheckCertificateField(map[string]interface{}{pluginsdk.CertificateFingerprintField: value}), "%q", value)
	}
}

func TestAPipelineSaysWhoTrustedItsCertificate(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	config := func(fingerprint string) map[string]interface{} {
		return map[string]interface{}{"host": "pve", pluginsdk.CertificateFingerprintField: fingerprint}
	}
	by := func(id string) string {
		t.Helper()
		schedule, err := svc.GetSchedule(ctx, id)
		require.NoError(t, err)
		if schedule.Certificate == nil || !schedule.Certificate.InUse {
			return ""
		}
		require.NotNil(t, schedule.Certificate.TrustedAt)
		assert.WithinDuration(t, time.Now(), *schedule.Certificate.TrustedAt, time.Minute)
		return schedule.Certificate.TrustedBy
	}

	schedule, err := svc.CreateScheduleWithDetails(ctx, "home", "home", config(""), "", true, false, false, nil, ScheduleDetails{ChangedBy: "Alice"})
	require.NoError(t, err)
	assert.Empty(t, by(schedule.ID))
	for _, step := range []struct{ fingerprint, who, says string }{
		{oneFingerprint, "Alice", "Alice"},
		{strings.ToLower(oneFingerprint), "Bob", "Alice"},
		{anotherFingerprint, "Bob", "Bob"},
		{"", "Alice", ""},
		{"no fingerprint", "Alice", ""},
	} {
		_, err := svc.UpdateScheduleWithDetails(ctx, schedule.ID, "home", "home", config(step.fingerprint), "", true, false, false, ScheduleDetails{ChangedBy: step.who})
		require.NoError(t, err)
		assert.Equal(t, step.says, by(schedule.ID), step.fingerprint)
	}

	// The last one it trusted is kept though its settings name none.
	emptied, err := svc.GetSchedule(ctx, schedule.ID)
	require.NoError(t, err)
	assert.Equal(t, anotherFingerprint, emptied.Certificate.Fingerprint)

	made, err := svc.CreateScheduleWithDetails(ctx, "made", "home", config(oneFingerprint), "", true, false, false, nil, ScheduleDetails{ChangedBy: "Alice"})
	require.NoError(t, err)
	assert.Equal(t, "Alice", by(made.ID))

	// A pipeline kept in Kubernetes names what keeps it, and says when it began and not when it was last synced.
	kept, err := svc.SyncSchedule(ctx, "kept", "home", config(oneFingerprint), "", "marmot-operator")
	require.NoError(t, err)
	first, err := svc.GetSchedule(ctx, kept.ID)
	require.NoError(t, err)
	_, err = svc.SyncSchedule(ctx, "kept", "home", config(oneFingerprint), "", "marmot-operator")
	require.NoError(t, err)
	again, err := svc.GetSchedule(ctx, kept.ID)
	require.NoError(t, err)
	assert.Equal(t, "marmot-operator", again.Certificate.TrustedBy)
	assert.Equal(t, first.Certificate.TrustedAt, again.Certificate.TrustedAt)
	_, err = svc.SyncSchedule(ctx, "kept", "home", config(anotherFingerprint), "", "marmot-operator")
	require.NoError(t, err)
	renewed, err := svc.GetSchedule(ctx, kept.ID)
	require.NoError(t, err)
	assert.Equal(t, anotherFingerprint, renewed.Certificate.Fingerprint)
	assert.True(t, renewed.Certificate.InUse)
	assert.True(t, renewed.Certificate.TrustedAt.After(*first.Certificate.TrustedAt))
}

func TestARunStopsAtACertificateAndTrustsNothing(t *testing.T) {
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	pluginID := "test-home-" + uuid.NewString()[:8]
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: pluginID, ConfigSpec: []pluginsdk.ConfigField{{Name: pluginsdk.CertificateFingerprintField}}}, homeServer(t))
	schedule, err := svc.CreateSchedule(ctx, "home", pluginID, map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	run, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)

	require.Error(t, newWorker(svc, &recordingRuns{}, nil, plugin.GetRegistry(), false).executeJob(ctx, run))

	got, err := svc.GetJobRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Equal(t, JobStatusFailed, got.Status)
	assert.True(t, got.CertificateNotTrusted)
	listed, _, err := svc.ListJobRuns(ctx, &schedule.ID, nil, 10, 0)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.True(t, listed[0].CertificateNotTrusted)

	after, err := svc.GetSchedule(ctx, schedule.ID)
	require.NoError(t, err)
	assert.Empty(t, after.Config)
	assert.Nil(t, after.Certificate)
}
