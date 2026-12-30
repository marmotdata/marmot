package gravitino

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPropertiesAreSentWithoutSecrets(t *testing.T) {
	assert.Equal(t, map[string]string{"uri": "thrift://h:9083", "warehouse": "s3a://bucket/x"},
		safeProperties(map[string]string{"uri": "thrift://p4ss@h:9083", "warehouse": "s3a://bucket/x?sig=p4ss"}))
}

func TestLocationsAreSentWithoutSecrets(t *testing.T) {
	for in, want := range map[string]any{
		"s3n://KEY:p4ss@raw/orders": "s3n://raw/orders",
		"s3://raw/ana@home/a b#1":   "s3://raw/ana@home/a b#1",
	} {
		assert.Equal(t, []string{want.(string)}, storedLocations([]string{in, "s3n://KEY:p4/ss@raw/x"}), in)
	}
}
