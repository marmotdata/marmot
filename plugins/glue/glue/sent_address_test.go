package glue

import (
	"github.com/aws/aws-sdk-go-v2/service/glue/types"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParametersAreSentWithoutSecrets(t *testing.T) {
	assert.Equal(t, "empty=, url=https://h.example.com:8443/x", formatParameters(map[string]string{"url": "https://u:p4ss@h.example.com:8443/x?t=p4ss", "empty": "", "broken": "http://u:p4 ss@h"}))
}

func TestLocationsAreSentWithoutSecrets(t *testing.T) {
	for in, want := range map[string]any{
		"s3n://KEY:p4ss@raw/orders": "s3n://raw/orders",
		"s3://raw/ana@home/a b#1":   "s3://raw/ana@home/a b#1",
	} {
		s := &Source{config: &Config{}}
		assert.Equal(t, want, s.createDatabaseAsset(types.Database{LocationUri: &in}).Metadata["location_uri"], in)
		assert.Equal(t, want, s.createTableAsset("shop", types.Table{StorageDescriptor: &types.StorageDescriptor{Location: &in}}).Metadata["location"], in)
		assert.Equal(t, want, s.createJobAsset(types.Job{Command: &types.JobCommand{ScriptLocation: &in}}).Metadata["script_location"], in)
	}
}
