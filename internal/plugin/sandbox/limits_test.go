package sandbox

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFormatBytesWritesSizesAsTheSettingsTakeThem(t *testing.T) {
	assert.Equal(t, "8GiB", FormatBytes(8<<30))
	assert.Equal(t, "512MiB", FormatBytes(512<<20))
	assert.Equal(t, "1536MiB", FormatBytes(1536<<20))
	assert.Equal(t, "1536KiB", FormatBytes(3<<19), "the largest unit the size is a whole number of")
	assert.Equal(t, "1048577B", FormatBytes(1<<20+1), "a size no unit divides is written in bytes, never rounded")
	assert.Equal(t, "100B", FormatBytes(100))
}

func TestAPluginsOwnRuntimeTellsWhichResourceRanOut(t *testing.T) {
	assert.Equal(t, ResourceMemory, runtimeExhausted([]byte("fatal error: out of memory")))
	assert.Equal(t, ResourceMemory, runtimeExhausted([]byte("runtime: out of memory: cannot allocate 1073741824-byte block (3997696 in use)")))
	assert.Equal(t, ResourceMemory, runtimeExhausted([]byte("fatal error: runtime: cannot allocate memory")))
	assert.Equal(t, ResourceProcesses, runtimeExhausted([]byte("runtime: failed to create new OS thread (have 49 already; errno=11)")))
	assert.Equal(t, "", runtimeExhausted([]byte("level=info msg=\"reading tables\"")))
}

func TestTheGoRuntimeIsGivenASoftLimitBelowTheHardOne(t *testing.T) {
	env := pluginEnv("/scratch", Limits{MemoryBytes: 1 << 30})
	assert.Contains(t, env, "GOMEMLIMIT=966367638")
	for _, kv := range env {
		assert.True(t, keepEnv(kv), "the launcher drops %s", kv)
	}
	assert.NotContains(t, pluginEnv("/scratch", Limits{}), "GOMEMLIMIT=0")
}

func TestLimitErrorsSayWhatWasReached(t *testing.T) {
	assert.Contains(t, (&LimitError{Resource: ResourceMemory, Limit: 256 << 20}).Error(), "256MiB of memory")
	assert.Contains(t, (&LimitError{Resource: ResourceProcesses, Limit: 48}).Error(), "48 processes and threads")
	assert.Contains(t, (&LimitError{Resource: ResourceScratch, Limit: 16 << 20}).Error(), "16MiB")
}
