package glue

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParametersAreSentWithoutSecrets(t *testing.T) {
	assert.Equal(t, "empty=, url=https://h.example.com:8443/x", formatParameters(map[string]string{"url": "https://u:p4ss@h.example.com:8443/x?t=p4ss", "empty": "", "broken": "http://u:p4 ss@h"}))
}
