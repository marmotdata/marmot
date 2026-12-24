package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestASecretIsHiddenWhenItsLinesWereIndented(t *testing.T) {
	redact := SecretRedactor([]string{"-----BEGIN KEY-----\nabc.def\n-----END KEY-----"})
	assert.Equal(t, `no database "[redacted]"`, redact("no database \"-----BEGIN KEY-----\n\tabc.def\n\t-----END KEY-----\""))
	assert.Equal(t, "two words", SecretRedactor([]string{"        "})("two words"))
}
