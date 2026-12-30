package asyncapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestServerHostWithoutSecrets(t *testing.T) {
	assert.Equal(t, "h:9092", normaliseHost("u:p4ss@h", "9092"))
	assert.Empty(t, normaliseHost("u:p4/ss@h", "9092"))
}
