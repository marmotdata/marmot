package markdown

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsSecretFile(t *testing.T) {
	for _, p := range []string{".env", "app/.env.production", "prod.env", "secrets.sops.yaml", "x/values.sops.json",
		"tls.key", "cert.PEM", "id_ed25519", "ssh/id_rsa.pub", ".netrc", "terraform.tfstate", "secrets.yaml", "kubeconfig"} {
		assert.True(t, isSecretFile(p), p)
	}
	for _, p := range []string{"policies/secrets-handling.md", "runbooks/rotate-keys.md", "environment.md", "README.md"} {
		assert.False(t, isSecretFile(p), p)
	}
}

func TestRedact(t *testing.T) {
	// Assembled here so no credential-shaped literal sits in the source.
	gh := "ghp_" + strings.Repeat("a1", 18)
	jwt := "eyJhbGciOiJIUzI1NiJ9" + ".eyJzdWIiOiIxMjM0NTY3ODkwIn0" + ".dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
	pem := "-----BEGIN OPENSSH " + "PRIVATE KEY-----\nb3BlbnNzaC1rZXk\n-----END OPENSSH " + "PRIVATE KEY-----"
	cases := map[string]string{
		"token " + gh + " here":                             "token REDACTED here",
		"Authorization: Bearer " + jwt:                      "Authorization: Bearer REDACTED",
		"postgres://app:s3cretpw@db:5432/app":               "postgres://app:REDACTED@db:5432/app",
		"api_key = \"Zx81kQ0pLm22\"":                        "api_key = \"REDACTED\"",
		"before\n" + pem + "\nafter":                        "before\nREDACTED\nafter",
		"client_secret: abcd1234efgh.":                      "client_secret: REDACTED.",
		"AGE-SECRET-KEY-1" + strings.Repeat("Q", 58) + " x": "REDACTED x",
	}
	for in, want := range cases {
		got, n := redact(in)
		assert.Equal(t, want, got, in)
		assert.Positive(t, n, in)
	}
	for _, prose := range []string{
		"Set the password in the vault, never here.",
		"password: required",
		"token: <your token>",
		"api_key: ${API_KEY}",
		"Use a GitHub token with the repo scope.",
		"https://example.com/docs?page=2",
	} {
		got, n := redact(prose)
		assert.Equal(t, prose, got)
		assert.Zero(t, n, prose)
	}
	again, n := redact("password: REDACTED")
	assert.Equal(t, "password: REDACTED", again)
	assert.Zero(t, n, "redacting twice changes nothing")
}

func TestNewCredentials(t *testing.T) {
	key := "AKIA" + "ABCDEFGHIJKLMNOP"
	assert.Equal(t, 1, newCredentials("key "+key, "nothing here"))
	assert.Zero(t, newCredentials("key "+key, "already "+key+" in the file"), "an undo may put back what was there")
	assert.Zero(t, newCredentials("plain words", ""))
}

func TestIsEncrypted(t *testing.T) {
	assert.True(t, isEncrypted("data: ENC[AES256_GCM,data:x]"))
	assert.False(t, isEncrypted("We encrypt data with AES256."))
}

func TestGlob(t *testing.T) {
	cases := []struct {
		pattern string
		yes     []string
		no      []string
	}{
		{"**/*.md", []string{"a.md", "x/y/a.md"}, []string{"a.txt", "a.md/x"}},
		{"runbooks/**", []string{"runbooks/a.md", "runbooks/x/y.md"}, []string{"runbooks", "other/runbooks/a.md"}},
		{"adr/*.md", []string{"adr/0001.md"}, []string{"adr/x/0001.md"}},
		{"docs/**/index.md", []string{"docs/index.md", "docs/a/b/index.md"}, []string{"docs/a/index.mdx"}},
		{"notes/?.md", []string{"notes/a.md"}, []string{"notes/ab.md"}},
		{"a+b (c).md", []string{"a+b (c).md"}, []string{"aab (c).md"}},
	}
	for _, tc := range cases {
		g, err := compileGlob(tc.pattern)
		assert.NoError(t, err)
		for _, p := range tc.yes {
			assert.True(t, g.match(p), "%s should match %s", tc.pattern, p)
		}
		for _, p := range tc.no {
			assert.False(t, g.match(p), "%s should not match %s", tc.pattern, p)
		}
	}
}

func TestCheckRelPath(t *testing.T) {
	for _, bad := range []string{"", "/etc/passwd", "../x.md", "a/../../x.md", "a//b.md", "a\\b.md", "dir/"} {
		assert.ErrorIs(t, checkRelPath(bad), errBadPath, bad)
	}
	assert.NoError(t, checkRelPath("Runbooks/On call/Kafka lag.md"))
}
