package looker

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHostIsSentWithoutSecrets(t *testing.T) {
	assert.Equal(t, "h:5432", hostPort(dbConnection{Host: "u:p4ss@h"}, "5432"))
	assert.Equal(t, `h\inst`, plainHost(`h\inst`))
	assert.Equal(t, "h", plainHost("h?password=p4ss"))
	assert.Empty(t, plainHost("u:p4/ss@h"))
}
