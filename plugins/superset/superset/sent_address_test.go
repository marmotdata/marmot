package superset

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConnectionHostWithoutSecrets(t *testing.T) {
	conn := databaseConnection{SQLAlchemyURI: "postgresql://u:44/p4ss@h/shop"}
	assert.Empty(t, connectionHost("postgresql", &conn))
	conn.Parameters.Host = "u:p4ss@h"
	assert.Equal(t, "h:5432", connectionHost("postgresql", &conn))
}
