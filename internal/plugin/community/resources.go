package community

import "fmt"

// Default memory and process limits of a community plugin process. They are generous on purpose: they stop a plugin that runs away, never one that does a large job.
const (
	DefaultMemory    = 8 << 30
	DefaultProcesses = 1024
)

// ResourceSettings are the operator's settings for the memory and processes of every community plugin process, under plugins.community.limits.
type ResourceSettings struct {
	// Memory and Processes are what a plugin gets when it declares less or nothing; zero means DefaultMemory and DefaultProcesses.
	Memory    uint64 `json:"memory" yaml:"memory"`
	Processes uint64 `json:"processes" yaml:"processes"`
	// MaxMemory and MaxProcesses are ceilings no declaration or pipeline override goes above; zero means none.
	MaxMemory    uint64 `json:"max_memory" yaml:"max_memory"`
	MaxProcesses uint64 `json:"max_processes" yaml:"max_processes"`
}

// ResourceRequest is memory and processes asked for by a plugin's manifest or by one pipeline; zero asks for nothing.
type ResourceRequest struct {
	Memory    uint64
	Processes uint64
}

// ResourceLimit is the limit a plugin process runs with, and where it came from, so an error can say what to change.
type ResourceLimit struct {
	Value uint64
	// Source is the setting or declaration the value came from, written for the person who has to change it.
	Source string
}

// Sources of a resource limit, with %s standing for memory or processes.
const (
	sourceDefault  = "plugins.community.limits.%s"
	sourceCeiling  = "plugins.community.limits.max_%s"
	sourceDeclared = "the pipeline's resources.%s (the plugin's manifest asks for this much)"
	sourcePipeline = "the pipeline's resources.%s"
)

// ResolveResources gives the memory and process limits of a plugin process: the pipeline's override when it has one, otherwise the larger of the operator's default and what the plugin's manifest declares, and never more than the operator's ceiling.
func ResolveResources(settings ResourceSettings, declared, pipeline ResourceRequest) (memory, processes ResourceLimit) {
	resolve := func(name string, base, ceiling, asked, override, fallback uint64) ResourceLimit {
		if base == 0 {
			base = fallback
		}
		limit := ResourceLimit{Value: base, Source: fmt.Sprintf(sourceDefault, name)}
		switch {
		case override > 0:
			limit = ResourceLimit{Value: override, Source: fmt.Sprintf(sourcePipeline, name)}
		case asked > base:
			limit = ResourceLimit{Value: asked, Source: fmt.Sprintf(sourceDeclared, name)}
		}
		if ceiling > 0 && limit.Value > ceiling {
			limit = ResourceLimit{Value: ceiling, Source: fmt.Sprintf(sourceCeiling, name)}
		}
		return limit
	}
	memory = resolve("memory", settings.Memory, settings.MaxMemory, declared.Memory, pipeline.Memory, DefaultMemory)
	processes = resolve("processes", settings.Processes, settings.MaxProcesses, declared.Processes, pipeline.Processes, DefaultProcesses)
	return memory, processes
}
