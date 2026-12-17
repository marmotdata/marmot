package community

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestResourceLimitsResolveAndSayWhereTheyCameFrom(t *testing.T) {
	cases := map[string]struct {
		settings           ResourceSettings
		declared, pipeline ResourceRequest
		memory, processes  ResourceLimit
	}{
		"nothing set gives the defaults": {
			memory:    ResourceLimit{DefaultMemory, "plugins.community.limits.memory"},
			processes: ResourceLimit{DefaultProcesses, "plugins.community.limits.processes"},
		},
		"a declaration above the default is granted": {
			declared:  ResourceRequest{Memory: 16 << 30, Processes: 2048},
			memory:    ResourceLimit{16 << 30, "the pipeline's resources.memory (the plugin's manifest asks for this much)"},
			processes: ResourceLimit{2048, "the pipeline's resources.processes (the plugin's manifest asks for this much)"},
		},
		"a declaration below the default never lowers it": {
			declared:  ResourceRequest{Memory: 512 << 20, Processes: 8},
			memory:    ResourceLimit{DefaultMemory, "plugins.community.limits.memory"},
			processes: ResourceLimit{DefaultProcesses, "plugins.community.limits.processes"},
		},
		"the ceiling caps a declaration": {
			settings:  ResourceSettings{MaxMemory: 4 << 30, MaxProcesses: 512},
			declared:  ResourceRequest{Memory: 16 << 30, Processes: 2048},
			memory:    ResourceLimit{4 << 30, "plugins.community.limits.max_memory"},
			processes: ResourceLimit{512, "plugins.community.limits.max_processes"},
		},
		"the ceiling caps the default too": {
			settings:  ResourceSettings{MaxMemory: 2 << 30},
			memory:    ResourceLimit{2 << 30, "plugins.community.limits.max_memory"},
			processes: ResourceLimit{DefaultProcesses, "plugins.community.limits.processes"},
		},
		"a pipeline override wins over the declaration, lower or higher": {
			settings:  ResourceSettings{Memory: 1 << 30},
			declared:  ResourceRequest{Memory: 16 << 30, Processes: 2048},
			pipeline:  ResourceRequest{Memory: 2 << 30, Processes: 4096},
			memory:    ResourceLimit{2 << 30, "the pipeline's resources.memory"},
			processes: ResourceLimit{4096, "the pipeline's resources.processes"},
		},
		"a pipeline override stays under the ceiling": {
			settings:  ResourceSettings{MaxMemory: 4 << 30},
			pipeline:  ResourceRequest{Memory: 64 << 30},
			memory:    ResourceLimit{4 << 30, "plugins.community.limits.max_memory"},
			processes: ResourceLimit{DefaultProcesses, "plugins.community.limits.processes"},
		},
	}
	for name, c := range cases {
		memory, processes := ResolveResources(c.settings, c.declared, c.pipeline)
		assert.Equal(t, c.memory, memory, name)
		assert.Equal(t, c.processes, processes, name)
	}
}

func TestTheReviewShowsDeclaredResourcesAndTheLimitsTheyGet(t *testing.T) {
	review := ReviewResources(pluginsdk.Permissions{}, ResourceSettings{})
	assert.Empty(t, review.Declared)
	assert.Equal(t, uint64(DefaultMemory), review.Memory.Value)
	assert.False(t, review.Capped)

	declared := pluginsdk.Permissions{Resources: &pluginsdk.Resources{Memory: "16GiB", Processes: 2048}}
	review = ReviewResources(declared, ResourceSettings{})
	assert.Equal(t, "memory: 16GiB, processes: 2048", review.Declared)
	assert.Equal(t, uint64(16<<30), review.Memory.Value)
	assert.Equal(t, uint64(2048), review.Processes.Value)
	assert.False(t, review.Capped)

	review = ReviewResources(declared, ResourceSettings{MaxMemory: 4 << 30})
	assert.True(t, review.Capped, "the operator's ceiling holds the plugin below what it declares")
	assert.Equal(t, "plugins.community.limits.max_memory", review.Memory.Source)
}

func TestTheReviewListsConnectionsASignInAllows(t *testing.T) {
	assert.Empty(t, ReviewImpliedNetwork(pluginsdk.Permissions{}))
	implied := ReviewImpliedNetwork(pluginsdk.Permissions{SignIn: []pluginsdk.HostSignIn{{Type: pluginsdk.HostSignInAWS}}})
	assert.NotEmpty(t, implied)
	for _, c := range implied {
		assert.Equal(t, pluginsdk.HostSignInAWS, c.SignIn)
		assert.Contains(t, c.Endpoint, ":443")
	}
}
