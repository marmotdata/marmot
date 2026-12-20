package risingwave

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestToolManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestPausedState(t *testing.T) {
	for _, tc := range []struct {
		limits  []int64
		paused  bool
		earlier int64
	}{
		{nil, false, 0},
		{[]int64{0, 0}, true, 0},
		{[]int64{0, 100}, false, 0},
		{[]int64{100, 100}, false, 100},
		{[]int64{100, 50}, false, 0},
	} {
		paused, earlier := pausedState(tc.limits)
		assert.Equal(t, tc.paused, paused, "%v", tc.limits)
		assert.Equal(t, tc.earlier, earlier, "%v", tc.limits)
	}
}

// Writes are refused before RisingWave is touched unless the config allows the object, so the plan needs no connection to refuse.
func TestWritesNeedAnAllowListEntry(t *testing.T) {
	cfg := &Config{Tools: ToolsConfig{Sources: []string{"dev.shop.other"}, JobSchemas: []string{"dev.other"}}}
	for _, tool := range []string{toolPauseSource, toolResumeSource, toolCancelJob} {
		_, err := plan(context.Background(), nil, cfg, pluginsdk.ToolRequest{Tool: tool, Params: map[string]any{"database": "dev", "schema": "shop", "name": "clicks"}})
		require.ErrorIs(t, err, errRefused, tool)
		assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(err)), tool)
	}
}

func TestWireError(t *testing.T) {
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(errStale)))
	assert.Nil(t, wireError(nil))
}
