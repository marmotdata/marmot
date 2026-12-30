package kafkaconnect

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConnectorConfigIsSentWithoutSecrets(t *testing.T) {
	assert.Equal(t, map[string]any{
		"connection.uri": "mongodb://h:27017/shop",
		"connection.url": "jdbc:postgresql://h/shop",
		"hosts":          "h:9200",
		"broken":         maskedValue,
		"topics":         "a,b",
		"empty":          "",
	}, sanitiseConfig(map[string]string{
		"connection.uri": "mongodb://u:p4ss@h:27017/shop?authSource=admin",
		"connection.url": "jdbc:postgresql://h/shop?user=u&password=p4ss",
		"hosts":          "u:p4ss@h:9200",
		"broken":         "http://u:p4 ss@h",
		"topics":         "a,b",
		"empty":          "",
	}))
}
