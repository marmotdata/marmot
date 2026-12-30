package azuredatafactory

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConnectionIsSentWithoutSecrets(t *testing.T) {
	assert.Equal(t, "https://h.example.com:8443/x", cleanServer("https://u:p4ss@h.example.com:8443/x?t=p4ss", true))
	assert.Equal(t, "h", cleanServer("u:p4ss@h", false))
	assert.Equal(t, "tcp:shop.database.windows.net,1433", cleanServer("tcp:shop.database.windows.net,1433", false))
	assert.Equal(t, `db\SQLEXPRESS`, cleanServer(`db\SQLEXPRESS`, false))
}
