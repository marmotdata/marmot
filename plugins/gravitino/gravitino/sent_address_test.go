package gravitino

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPropertiesAreSentWithoutSecrets(t *testing.T) {
	assert.Equal(t, map[string]string{"uri": "thrift://h:9083", "warehouse": "s3a://bucket/x"},
		safeProperties(map[string]string{"uri": "thrift://p4ss@h:9083", "warehouse": "s3a://bucket/x?sig=p4ss"}))
}
