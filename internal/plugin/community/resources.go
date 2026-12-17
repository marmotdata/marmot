package community

import (
	"fmt"
	"net"
	"strconv"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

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
	Value uint64 `json:"value"`
	// Source is the setting or declaration the value came from, written for the person who has to change it.
	Source string `json:"source"`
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

// Declared is what a manifest's resources declaration asks for.
func Declared(r *pluginsdk.Resources) ResourceRequest {
	if r == nil {
		return ResourceRequest{}
	}
	processes := uint64(0)
	if r.Processes > 0 {
		processes = uint64(r.Processes)
	}
	return ResourceRequest{Memory: r.MemoryBytes(), Processes: processes}
}

// ResourceReview is what the person approving a plugin is shown about its resources: what it declares, if anything, and the limits it would run with under the operator's settings.
type ResourceReview struct {
	// Declared is the declaration as the manifest writes it, or empty.
	Declared  string        `json:"declared,omitempty"`
	Memory    ResourceLimit `json:"memory"`
	Processes ResourceLimit `json:"processes"`
	// Capped is set when the operator's ceiling holds the plugin below what it declares, which the person approving it should know before it fails on a large job.
	Capped bool `json:"capped,omitempty"`
}

// ReviewResources gives the review of a plugin's resources from its permissions and the operator's settings.
func ReviewResources(permissions pluginsdk.Permissions, settings ResourceSettings) ResourceReview {
	declared := Declared(permissions.Resources)
	memory, processes := ResolveResources(settings, declared, ResourceRequest{})
	review := ResourceReview{Memory: memory, Processes: processes}
	if permissions.Resources != nil {
		review.Declared = permissions.Resources.String()
	}
	review.Capped = memory.Value < declared.Memory || processes.Value < declared.Processes
	return review
}

// ImpliedConnection is a connection a plugin's sign-in allows beyond its network rules, as the review shows it.
type ImpliedConnection struct {
	Endpoint string `json:"endpoint"`
	SignIn   string `json:"sign_in"`
}

// ReviewImpliedNetwork lists the connections the plugin's declared sign-ins allow beyond its network rules, so the person approving it sees every host it may reach.
func ReviewImpliedNetwork(permissions pluginsdk.Permissions) []ImpliedConnection {
	var out []ImpliedConnection
	for _, e := range permissions.ImpliedNetwork() {
		out = append(out, ImpliedConnection{Endpoint: net.JoinHostPort(e.Host, strconv.Itoa(e.Port)), SignIn: e.SignIn})
	}
	return out
}
