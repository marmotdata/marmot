package community

import (
	"testing"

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
