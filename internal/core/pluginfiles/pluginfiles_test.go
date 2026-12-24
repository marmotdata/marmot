package pluginfiles

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// grafanaMeta is a plugin with file settings of each kind the guard knows.
var grafanaMeta = pluginsdk.Meta{
	ID: "grafana",
	ConfigSpec: []pluginsdk.ConfigField{
		{Name: "url", Type: pluginsdk.FieldTypeString},
		{Name: "token_file", Type: pluginsdk.FieldTypeString, File: true, Label: "Token file", Hidden: true},
		{Name: "ca_cert", Type: pluginsdk.FieldTypeString, File: true, Label: "CA certificate"},
		{Name: "tls", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{
			{Name: "ca_cert_path", Type: pluginsdk.FieldTypeString, Description: "Path to TLS CA certificate file"},
		}},
		{Name: "table_paths", Type: pluginsdk.FieldTypeMultiselect, Description: "Paths to tables (local paths, s3://bucket/prefix or git::url)"},
	},
}

func write(t *testing.T, path string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
	return path
}

func refusedFields(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	var verrs pluginsdk.ValidationErrors
	require.True(t, errors.As(err, &verrs), "want ValidationErrors, got %v", err)
	var fields []string
	for _, e := range verrs.Errors {
		fields = append(fields, e.Field)
	}
	return fields
}

// withDeniedDir adds a directory standing in for /var/run/secrets, which a
// test cannot write to.
func withDeniedDir(t *testing.T, dir string) {
	t.Helper()
	saved := deniedDirs
	deniedDirs = append(append([]string{}, saved...), dir)
	t.Cleanup(func() { deniedDirs = saved })
}

// An admin may allow a file under a denied directory by naming it, and a
// file Kubernetes projects is a symlink into a timestamped directory.
func TestAllowedFileUnderADeniedDirectory(t *testing.T) {
	dir := t.TempDir()
	secrets := filepath.Join(dir, "secrets")
	withDeniedDir(t, secrets)
	cert := write(t, filepath.Join(secrets, "grafana", "ca.pem"))
	p := Policy{Allowed: []string{filepath.Join(secrets, "grafana")}}

	require.NoError(t, p.CheckConfig(grafanaMeta, map[string]any{"ca_cert": cert}))
	link := filepath.Join(dir, "cert-link")
	require.NoError(t, os.Symlink(cert, link))
	require.NoError(t, Policy{Allowed: []string{filepath.Join(secrets, "grafana"), link}}.CheckConfig(grafanaMeta, map[string]any{"ca_cert": link}))
	other := write(t, filepath.Join(secrets, "kubernetes.io", "token"))
	assert.Equal(t, []string{"ca_cert"}, refusedFields(t, p.CheckConfig(grafanaMeta, map[string]any{"ca_cert": other})))
}

// On Alpine /var/run is a symlink to /run, so an allowed file under
// /var/run/secrets resolves outside the denied directory as it is written,
// and Kubernetes adds its own ..data symlink inside the mount.
func TestAllowedFileUnderASymlinkedDeniedDirectory(t *testing.T) {
	dir := t.TempDir()
	stamped := filepath.Join(dir, "run", "secrets", "grafana", "..2026_12_04")
	write(t, filepath.Join(stamped, "ca.pem"))
	mount := filepath.Dir(stamped)
	require.NoError(t, os.Symlink("..2026_12_04", filepath.Join(mount, "..data")))
	require.NoError(t, os.Symlink(filepath.Join("..data", "ca.pem"), filepath.Join(mount, "ca.pem")))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "var"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join("..", "run"), filepath.Join(dir, "var", "run")))
	withDeniedDir(t, filepath.Join(dir, "var", "run", "secrets"))
	cert := filepath.Join(dir, "var", "run", "secrets", "grafana", "ca.pem")
	p := Policy{Allowed: []string{cert}}

	require.NoError(t, p.CheckConfig(grafanaMeta, map[string]any{"url": "https://grafana.example", "ca_cert": cert}))
	// The rest of the denied directory stays refused.
	write(t, filepath.Join(dir, "run", "secrets", "kubernetes.io", "token"))
	err := p.CheckConfig(grafanaMeta, map[string]any{"ca_cert": filepath.Join(dir, "var", "run", "secrets", "kubernetes.io", "token")})
	assert.Equal(t, []string{"ca_cert"}, refusedFields(t, err))
}

func TestExfiltrationAttemptsAreRefused(t *testing.T) {
	dir := t.TempDir()
	allowed := filepath.Join(dir, "allowed")
	write(t, filepath.Join(allowed, "ca.pem"))
	outside := write(t, filepath.Join(dir, "outside", "secret"))
	secrets := filepath.Join(dir, "secrets")
	withDeniedDir(t, secrets)
	saToken := write(t, filepath.Join(secrets, "kubernetes.io", "serviceaccount", "token"))
	require.NoError(t, os.Symlink(outside, filepath.Join(allowed, "link")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "outside"), filepath.Join(allowed, "dirlink")))

	p := Policy{
		// An admin allowing a whole tree still never hands out the secrets
		// directory inside it.
		Allowed: []string{allowed, dir},
	}
	narrow := Policy{Allowed: []string{allowed}}

	cases := map[string]struct {
		policy Policy
		value  string
	}{
		"service account token":    {p, "/var/run/secrets/kubernetes.io/serviceaccount/token"},
		"anthropic token":          {p, "/var/run/secrets/anthropic.com/token"},
		"run secrets":              {p, "/run/secrets/anything"},
		"proc":                     {p, "/proc/self/environ"},
		"etc":                      {p, "/etc/passwd"},
		"traversal":                {narrow, filepath.Join(allowed, "..", "outside", "secret")},
		"symlink out of allowed":   {narrow, filepath.Join(allowed, "link")},
		"symlinked dir out":        {narrow, filepath.Join(allowed, "dirlink", "secret")},
		"denied dir under allowed": {p, saToken},
		"file url":                 {narrow, "file://" + outside},
		"git prefix":               {narrow, "git::" + outside},
		"relative":                 {narrow, "../../../../../../etc/passwd"},
		"out of a repository":      {p, "git::https://example.com/repo.git//../../../etc/passwd?ref=main"},
		"last segment climbs":      {p, "git::https://example.com/repo.git//..?ref=main"},
		"out of a bucket":          {p, "s3://bucket/../../../../etc/passwd"},
		"missing file outside":     {narrow, filepath.Join(dir, "nope", "token")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := tc.policy.CheckConfig(grafanaMeta, map[string]any{"ca_cert": tc.value})
			assert.Equal(t, []string{"ca_cert"}, refusedFields(t, err))
		})
	}
}

func TestAdminAllowedPaths(t *testing.T) {
	dir := t.TempDir()
	ca := write(t, filepath.Join(dir, "certs", "ca.pem"))
	p := Policy{Allowed: []string{filepath.Join(dir, "certs")}}
	require.NoError(t, p.CheckConfig(grafanaMeta, map[string]any{
		"ca_cert":     ca,
		"tls":         map[string]any{"ca_cert_path": ca},
		"table_paths": []any{"s3://bucket/prefix", "git::https://example.com/repo.git", filepath.Join(dir, "certs", "table")},
	}))
	assert.Error(t, Policy{}.CheckPath(ca), "nothing is allowed by default")
}

// Settings inside objects and lists, and keys the spec does not describe,
// are checked too.
func TestNestedAndUnknownSettings(t *testing.T) {
	p := Policy{}
	err := p.CheckConfig(grafanaMeta, map[string]any{
		"url":          "https://grafana.example",
		"tls":          map[string]any{"ca_cert_path": "/etc/ssl/key.pem"},
		"table_paths":  []any{"s3://bucket/prefix", "/var/run/secrets/x"},
		"extra_file":   "/proc/self/environ",
		"empty":        "",
		"token_file":   "",
		"unrelated":    "/etc/passwd",
		"service_path": "/metrics",
	})
	assert.ElementsMatch(t, []string{"tls.ca_cert_path", "table_paths", "extra_file"}, refusedFields(t, err))
}

func TestIsFileField(t *testing.T) {
	for _, tc := range []struct {
		field pluginsdk.ConfigField
		want  bool
	}{
		{pluginsdk.ConfigField{Name: "anything", File: true}, true},
		{pluginsdk.ConfigField{Name: "credentials_file", Type: pluginsdk.FieldTypeString}, true},
		{pluginsdk.ConfigField{Name: "kubeconfig_path", Type: pluginsdk.FieldTypeString, Description: "Kubeconfig path"}, true},
		{pluginsdk.ConfigField{Name: "ssl_key", Type: pluginsdk.FieldTypeString, Description: "Path to the client certificate key"}, true},
		{pluginsdk.ConfigField{Name: "http_path", Type: pluginsdk.FieldTypeString, Description: "Endpoint path for the http transport"}, false},
		{pluginsdk.ConfigField{Name: "path", Type: pluginsdk.FieldTypeString, Description: "Subdirectory within the repository"}, false},
		{pluginsdk.ConfigField{Name: "api_key_file", Type: pluginsdk.FieldTypePassword, Sensitive: true}, false},
		{pluginsdk.ConfigField{Name: "max_files", Type: pluginsdk.FieldTypeInt, Description: "Path to nowhere"}, false},
	} {
		assert.Equal(t, tc.want, IsFileField(tc.field), tc.field.Name)
	}
}

func TestTheServersSecretFilesAreNeverAllowed(t *testing.T) {
	dir := t.TempDir()
	key := write(t, filepath.Join(dir, "encryption.key"))
	cert := write(t, filepath.Join(dir, "certs", "ca.pem"))
	link := filepath.Join(dir, "certs", "link")
	require.NoError(t, os.Symlink(key, link))
	password := write(t, filepath.Join(dir, "database", "password"))
	p := Policy{Allowed: []string{dir}, Denied: []string{key, password}}
	for _, path := range []string{key, link, dir, password, filepath.Dir(password)} {
		require.ErrorIs(t, p.CheckPath(path), ErrNotAllowed, path)
	}
	require.NoError(t, p.CheckPath(cert))
	require.NoError(t, p.CheckPath(filepath.Dir(cert)))
}

// The system follows a link before the .. after it, so the file opened is not the one the cleaned path names.
func TestDotDotAfterALinkIsRefused(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	varDir := filepath.Join(root, "var")
	key := write(t, filepath.Join(varDir, "lib", "encryption.key"))
	cert := write(t, filepath.Join(varDir, "certs", "ca.pem"))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "run"), 0o750))
	require.NoError(t, os.Symlink("../run", filepath.Join(varDir, "run")))
	p := Policy{Allowed: []string{varDir}, Denied: []string{key}}

	value := varDir + "/run/../var/lib/encryption.key"
	_, err = os.ReadFile(value) //nolint:gosec // G304: this test's own file
	require.NoError(t, err, "the value names the secret file")
	require.ErrorIs(t, p.CheckPath(value), ErrNotAllowed)
	require.ErrorIs(t, p.CheckPath("file://"+value), ErrNotAllowed)
	t.Setenv("HOME", varDir)
	require.ErrorIs(t, p.CheckPath("~/run/../var/lib/encryption.key"), ErrNotAllowed)
	require.NoError(t, p.CheckPath("~/certs/ca.pem"))
	require.NoError(t, p.CheckPath(varDir+"/lib/../certs/ca.pem"), "a .. that leads where it says is no fault")
	require.NoError(t, p.CheckPath(cert))
}

func TestAGitSourcePathStaysInTheRepository(t *testing.T) {
	meta := pluginsdk.Meta{ConfigSpec: []pluginsdk.ConfigField{{Name: "git_source", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{{Name: "path", Type: pluginsdk.FieldTypeString}}}}}
	assert.Equal(t, []string{"git_source.path"}, refusedFields(t, Policy{}.CheckConfig(meta, map[string]any{"git_source": map[string]any{"path": "docs/../../../etc"}})))
	assert.Equal(t, []string{"git_source.path"}, refusedFields(t, Policy{}.CheckConfig(meta, map[string]any{"Git_Source": map[string]any{"PATH": "../.."}})))
	require.NoError(t, Policy{}.CheckConfig(meta, map[string]any{"git_source": map[string]any{"path": "docs/v1..v2"}}))
}

func TestSettingNamesMatchInAnyLetterCase(t *testing.T) {
	for _, key := range []string{"ca_cert", "CA_CERT", "Ca_Cert"} {
		assert.Equal(t, []string{"ca_cert"}, refusedFields(t, Policy{}.CheckConfig(grafanaMeta, map[string]any{key: "/srv/secret"})), key)
	}
	assert.Equal(t, []string{"tls.ca_cert_path"}, refusedFields(t, Policy{}.CheckConfig(grafanaMeta, map[string]any{"TLS": map[string]any{"CA_Cert_Path": "/srv/secret"}})))
}
