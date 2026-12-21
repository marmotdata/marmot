package datahub

import (
	"os"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, describes itself, discovers the fixture and runs its read tool. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := t.Context()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "datahub", meta.ID)
	assert.True(t, meta.SupportsTools)
	assert.Len(t, meta.Tools, len(ToolSpecs()))

	result, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 16)
	require.Len(t, result.GlossaryTerms, 3)
	assert.Equal(t, []string{"Sales.Order"}, result.GlossaryTerms[1].RelatedTerms, "related terms cross the wire")

	read, err := bin.ExecuteTool(ctx, f.config(nil), entityReq("urn:li:dataset:(urn:li:dataPlatform:snowflake,analytics.public.orders,PROD)"))
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(read.Output), `"name":"orders"`), string(read.Output))
}
