package docker

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChosenLabelsAreStored(t *testing.T) {
	shown, names := splitLabels(map[string]string{"room": "attic", "other": canary}, []string{"room"})
	assert.Equal(t, map[string]string{"room": "attic"}, shown)
	assert.Equal(t, []string{"other"}, names)
}

// A filter in front of Docker may cut the values of variables off, with or without the sign.
func TestEnvNames(t *testing.T) {
	assert.Equal(t, []string{"A", "B", "C"}, envNames([]string{"C=x=y", "B=", "A", "A=2", "=odd", ""}))
}

func TestRedact(t *testing.T) {
	for _, s := range []string{
		"password=" + canary, "DB_PASSWORD: " + canary, `{"api_key": "` + canary + `"}`, `password="` + canary + ` and more"`, "X-Api-Key: " + canary,
		"Authorization: Basic " + canary, "authorization: bearer " + canary, "sent Bearer " + canary,
		"postgres://app:" + canary + "@db:5432/x", "https://" + canary + "@github.com/a/b", "GET /?token=" + canary + "&x=1", "secret='" + canary + "'",
		"-----BEGIN RSA PRIVATE KEY-----\n" + canary + "\n-----END RSA PRIVATE KEY-----", canary + "\n-----END PRIVATE KEY-----",
	} {
		assert.NotContains(t, redact(s), canary, s)
	}
	for _, s := range []string{"listening on http://0.0.0.0:8096", "user@example.com logged in", "2026-12-23T10:00:00Z INFO ready", "GET /health 200", "see https://example.com/a@b"} {
		assert.Equal(t, s, redact(s))
	}
	assert.Equal(t, "postgres://app:[REDACTED]@db:5432/x", redact("postgres://app:pw@db:5432/x"))
	assert.NotContains(t, redact("key AKIAIOSFODNN7EXAMPLE used"), "AKIA")
}

func TestWithoutCommand(t *testing.T) {
	got := withoutCommand(`exec: "app --key `+canary+`": not found; sh: `+canary+`: no`, []string{"app --key " + canary, "-c"})
	assert.Equal(t, `exec: "[command]": not found; sh: [command]: no`, got)
}

func TestStripControlAndCap(t *testing.T) {
	assert.Equal(t, "[31mred\tok", stripControl("\x1b[31mred\tok\u202e\x07\xff"))
	assert.Equal(t, "é", capText("éé", 3))
	assert.Equal(t, 10, len(capText(strings.Repeat("a", 20), 10)))
}
