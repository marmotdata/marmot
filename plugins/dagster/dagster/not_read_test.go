package dagster

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	assert.Empty(t, discover(t, newFakeDagster(), nil).NotRead)

	fake := newFakeDagster()
	fake.assetNodes = nil
	result := discover(t, fake, nil)
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Type: "Dataset", Reason: "The assets of some code locations could not be listed. The login may lack the right to list them."})
}
