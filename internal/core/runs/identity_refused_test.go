package runs

import (
	"testing"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// What sources and the token services in front of them answer to an identity they do not trust, and what they answer when something else is wrong.
func TestIdentityRefusedOnlyWhenTheSourceDoesNotTrustThePipeline(t *testing.T) {
	for _, message := range []string{
		"listing dashboards: /api/search: Unauthorized: Invalid API key or JWT",
		"listing namespaces: Unauthorized",
		`listing catalogs: HTTP 401: {"error_code":"TOKEN_INVALID"}`,
		"GET /_apis/projects: unexpected status code: 401",
		"operation error STS: AssumeRoleWithWebIdentity, https response error StatusCode: 403, api error AccessDenied: Not authorized to perform sts:AssumeRoleWithWebIdentity",
		"operation error STS: AssumeRoleWithWebIdentity, https response error StatusCode: 400, InvalidIdentityToken: No OpenIDConnect provider found in your account for https://marmot.example.com",
		"AADSTS70021: No matching federated identity record found for presented assertion.",
		"AADSTS700213: No matching federated identity record found for presented assertion subject 'pipeline:x'.",
		`oauth2/google: status code 400: {"error":"unauthorized_client","error_description":"The given credential is rejected by the attribute condition."}`,
		`oauth2/google: status code 400: {"error":"invalid_grant","error_description":"The audience in ID Token does not match the expected audience."}`,
		"Permission 'iam.serviceAccounts.getAccessToken' denied on resource (or it may not exist).",
		`failed to connect: FATAL: PAM authentication failed for user "marmot" (SQLSTATE 28P01)`,
		"Error 1045 (28000): Access denied for user 'marmot'@'10.0.0.1' (using password: YES)",
		"operation error STS: AssumeRoleWithWebIdentity, https response error StatusCode: 400, InvalidIdentityToken: Incorrect token audience",
	} {
		assert.True(t, IdentityRefused(message), message)
	}
	for _, message := range []string{
		"",
		"dial tcp 10.0.0.1:443: connect: connection refused",
		"dial tcp: lookup grafana.example.com: no such host",
		"listing dashboards: /api/search: Forbidden: You'll need additional permissions",
		`namespaces is forbidden: User "marmot:pipeline:x" cannot list resource "namespaces"`,
		"api error AccessDenied: User: arn:aws:sts::1:assumed-role/m/x is not authorized to perform: s3:ListAllMyBuckets",
		"api error AccessDenied: User: arn:aws:sts::1:assumed-role/m/x is not authorized to perform: sts:AssumeRole on resource: arn:aws:iam::2:role/y",
		"api error UnauthorizedOperation: You are not authorized to perform this operation",
		"AADSTS90002: Tenant 'x' not found. unauthorized_client",
		`AADSTS700016: Application with identifier 'x' was not found in the directory. {"error":"unauthorized_client"}`,
		"dashboard 401: HTTP 500",
		"Error 1044 (42000): Access denied for user 'marmot'@'10.0.0.1' to database 'sales'",
		// The driver gives only the last error, so a login the server knows but that may not open the database reads like this too
		"login error: Login failed for user '<token-identified principal>'.",
		`Cannot open database "sales" requested by the login. The login failed. Login failed for user 'marmot'.`,
		"operation error STS: AssumeRoleWithWebIdentity, https response error StatusCode: 400, InvalidIdentityToken: Couldn't retrieve verification key from your identity provider, please reference AssumeRoleWithWebIdentity documentation for requirements",
		"tls: failed to verify certificate: x509: certificate signed by unknown authority",
		"minting workload identity token: this server names pipelines by id in identity tokens, so save the pipeline first",
	} {
		assert.False(t, IdentityRefused(message), message)
	}
}

// A run is told apart by what it signed in with then, whatever its pipeline has been changed to since.
func TestARunSaysThatTheSourceDoesNotTrustThePipeline(t *testing.T) {
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	pluginID := "test-refused-" + uuid.NewString()[:8]
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: pluginID, ConfigSpec: []pluginsdk.ConfigField{{Name: "audience", Hidden: true}}}, homeServer(t))
	runs := NewService(NewPostgresRepository(repo.db), nil, nil, nil, nil, nil)
	for _, c := range []struct {
		name    string
		config  map[string]any
		message string
		want    bool
	}{
		{"refused", map[string]any{"audience": "https://grafana.example.com"}, "Unauthorized: Invalid API key or JWT", true},
		{"unreachable", map[string]any{"audience": "https://grafana.example.com"}, "connection refused", false},
		{"with-a-token", map[string]any{}, "Unauthorized: Invalid API key or JWT", false},
	} {
		schedule, err := svc.CreateSchedule(ctx, c.name, pluginID, map[string]any{"audience": "marmot"}, "", true, false, false, nil)
		require.NoError(t, err)
		job, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
		require.NoError(t, err)
		run, err := runs.StartRunAs(ctx, c.name, pluginID, "scheduler", "schedule:"+schedule.ID, c.config)
		require.NoError(t, err)
		require.NoError(t, svc.SetJobRunPluginRunID(ctx, job.ID, run.ID))
		require.NoError(t, svc.CompleteJobRun(ctx, job.ID, false, &c.message, 0, 0, 0, 0, 0))

		got, err := svc.GetJobRun(ctx, job.ID)
		require.NoError(t, err)
		assert.Equal(t, c.want, got.IdentityRefused, c.name)
		byRun, err := repo.GetJobRunByPluginRunID(ctx, run.ID)
		require.NoError(t, err)
		assert.Equal(t, c.want, byRun.IdentityRefused, c.name)
		listed, _, err := svc.ListJobRuns(ctx, &schedule.ID, nil, 10, 0)
		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Equal(t, c.want, listed[0].IdentityRefused, c.name)
	}
}
