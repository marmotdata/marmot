package hive

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLocationsAreSentWithoutSecrets(t *testing.T) {
	for in, want := range map[string]any{
		"s3n://KEY:p4ss@raw/orders": "s3n://raw/orders",
		"s3://raw/ana@home/a b#1":   "s3://raw/ana@home/a b#1",
	} {
		s := &Source{config: &Config{}}
		assert.Equal(t, want, s.objectAsset("shop", "orders", &tableInfo{Details: map[string]string{"Location": in}}, nil, false, "").Metadata["location"], in)
	}
}
