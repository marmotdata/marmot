package redash

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDataSourceHostWithoutSecrets(t *testing.T) {
	target := dataSourceTarget{Port: "5432"}
	assert.Equal(t, "db:5432", target.host(map[string]any{"host": "u:p4ss@db"}))
	assert.Empty(t, target.host(map[string]any{"host": "u:p4 ss@db"}))
}
