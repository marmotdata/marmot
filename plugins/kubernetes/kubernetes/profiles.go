package kubernetes

import (
	"context"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A profile is what the plugin knows about one family of custom resources
// beyond what their conditions say: which types to catalogue, what their
// fields mean, how they link to the rest of the cluster, and a few typed
// tools. Profiles are built in and small. Discovery and triggers use the
// ones `profiles` in the config names; tools also detect any whose types
// the cluster serves. Adding one means implementing this interface and listing it in
// builtinProfiles; the generic code never names a profile.
type profile interface {
	name() string
	// title is how messages name the profile to a person, such as "Flux".
	title() string
	// types are the resource types the profile catalogues.
	types() []ResourceType
	// targetKind is how tools and triggers name an object of the group and
	// kind, or "" for one the profile does not claim.
	targetKind(group, kind string) pluginsdk.TargetKind
	// targetKinds lists every target kind the profile uses, for the static
	// manifests.
	targetKinds() []pluginsdk.TargetKind
	// enrich adds the profile's fields to an object's asset metadata.
	enrich(obj *unstructured.Unstructured, metadata map[string]any)
	// lineage links catalogued objects as the profile understands them.
	lineage(c *catalogue) []pluginsdk.LineageEdge
	// toolSpecs are the profile's tools. They are always in the manifest, so
	// it stays the same for every config, and are refused at run time
	// unless the profile is enabled.
	toolSpecs() []pluginsdk.ToolSpec
	// lists reports whether a read tool lists objects rather than reading
	// one, so it is sent to list and never to toolTarget.
	lists(tool string) bool
	// list runs a listing read tool.
	list(ctx context.Context, e *ToolEngine, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error)
	// toolTarget names the group, kind, namespace and name a request acts on.
	toolTarget(req pluginsdk.ToolRequest) (group, kind, namespace, name string, err error)
	// change builds what a write tool does to obj.
	change(e *ToolEngine, req pluginsdk.ToolRequest, obj *unstructured.Unstructured) (*change, error)
	// read runs a read tool against obj, already fetched and admitted.
	read(ctx context.Context, e *ToolEngine, req pluginsdk.ToolRequest, obj *unstructured.Unstructured) (*pluginsdk.ToolResult, error)
}

// builtinProfiles are the profiles a config can enable.
var builtinProfiles = []profile{fluxProfile{}}

func profileNames() []string {
	names := make([]string, 0, len(builtinProfiles))
	for _, p := range builtinProfiles {
		names = append(names, p.name())
	}
	return names
}

func profileNamed(name string) profile {
	i := slices.IndexFunc(builtinProfiles, func(p profile) bool { return p.name() == name })
	if i < 0 {
		return nil
	}
	return builtinProfiles[i]
}

// profileForTool returns the profile that declares a tool, or nil for one
// of the plugin's own.
func profileForTool(tool string) profile {
	for _, p := range builtinProfiles {
		if slices.ContainsFunc(p.toolSpecs(), func(s pluginsdk.ToolSpec) bool { return s.Name == tool }) {
			return p
		}
	}
	return nil
}

func profileToolSpecs() []pluginsdk.ToolSpec {
	var out []pluginsdk.ToolSpec
	for _, p := range builtinProfiles {
		out = append(out, p.toolSpecs()...)
	}
	return out
}

func profileTargetKinds() []pluginsdk.TargetKind {
	var out []pluginsdk.TargetKind
	for _, p := range builtinProfiles {
		out = append(out, p.targetKinds()...)
	}
	return out
}
