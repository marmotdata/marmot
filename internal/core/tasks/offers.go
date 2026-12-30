package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// What a task may name. A runner reports only what it runs now, and Marmot's own runner runs a pipeline only once something is switched on for it. A task can be written before that, so for choosing and for saving the report is joined with what the pipeline's plugin has: anything switched off is offered with the approvals its risk needs, and the task waits until someone switches it on. Nothing runs by an offer: a run looks a tool up in the report alone.

// offer is what one source has for a task to name.
type offer struct {
	served *pluginserve.ServedTools
	// connected is whether a runner serving it is connected now.
	connected bool
	// switches is nil for a source that is no pipeline here.
	switches *pipelineSwitches
}

// on reports whether a tool or trigger is switched on.
func (o *offer) on(kind, name string) bool { return o.switches != nil && o.switches.has(kind, name) }

// offered returns what source has, or ErrSourceNotServed when nothing runs its tools or could.
func (s *Service) offered(ctx context.Context, source string) (*offer, error) {
	report, connected, err := s.triggers.ServedTools(ctx, source)
	if err != nil && !errors.Is(err, pluginserve.ErrNotConnected) && !errors.Is(err, pluginserve.ErrNoToolsAllowed) {
		return nil, fmt.Errorf("reading what %s serves: %w", source, err)
	}
	if err != nil {
		report = nil
	}
	o := &offer{served: report, connected: connected}
	pipelines, err := s.store.switches(ctx, []string{source}, nil)
	if err != nil {
		return nil, err
	}
	if len(pipelines) > 0 {
		o.switches = pipelines[0]
	}
	meta, err := s.localPlugin(ctx, o.switches)
	if err != nil {
		return nil, err
	}
	if meta != nil {
		o.served = withSwitchedOff(report, meta, o.switches)
	}
	if o.served == nil {
		return nil, ErrSourceNotServed
	}
	return o, nil
}

// localPlugin is the plugin of a pipeline Marmot's own runner could serve, nil for any other.
func (s *Service) localPlugin(ctx context.Context, p *pipelineSwitches) (*pluginsdk.Meta, error) {
	if s.pipelines == nil || p == nil || p.remote {
		return nil, nil //nolint:nilnil // there being none is an answer, not a failure
	}
	schedule, err := s.pipelines.GetScheduleByName(ctx, p.name)
	if errors.Is(err, runs.ErrScheduleNotFound) {
		return nil, nil //nolint:nilnil // as above
	}
	if err != nil {
		return nil, fmt.Errorf("reading pipeline %s: %w", p.name, err)
	}
	meta, _, err := pipelinetools.Eligible(schedule)
	if err != nil {
		return nil, nil //nolint:nilnil,nilerr // why it cannot be served is said where it would be switched on
	}
	return &meta, nil
}

// withSwitchedOff joins a report with what the plugin has besides. What is switched on is left as the runner reports it, so a tool its policy leaves out stays left out. report is nil before the runner's first one, when nothing is known yet of what its policy will say.
func withSwitchedOff(report *pluginserve.ServedTools, meta *pluginsdk.Meta, switches *pipelineSwitches) *pluginserve.ServedTools {
	out := pluginserve.ServedTools{}
	if report != nil {
		if len(report.Manifest) > 0 && pluginsdk.ManifestDigest(report.Manifest) != report.ManifestDigest {
			return report
		}
		out = *report
	}
	out.Manifest, out.Policy.Tools = slices.Clone(out.Manifest), slices.Clone(out.Policy.Tools)
	out.Triggers, out.Policy.Triggers = slices.Clone(out.Triggers), slices.Clone(out.Policy.Triggers)
	for _, spec := range meta.Tools {
		if report != nil && switches.has(SwitchTool, spec.Name) {
			continue
		}
		summary := pluginserve.ToolSummary{Name: spec.Name, Read: spec.ReadOnly()}
		if !summary.Read {
			summary.Approvals = minApprovals(int(spec.Risk), string(spec.Reversibility), 1)
		}
		out.Policy.ToolsAllowed = true
		out.Manifest = put(out.Manifest, spec, func(t pluginsdk.ToolSpec) string { return t.Name })
		out.Policy.Tools = put(out.Policy.Tools, summary, func(t pluginserve.ToolSummary) string { return t.Name })
	}
	for _, spec := range meta.Triggers {
		if report != nil && switches.has(SwitchTrigger, spec.Name) {
			continue
		}
		out.Triggers = put(out.Triggers, spec, func(t pluginsdk.TriggerSpec) string { return t.Name })
		out.Policy.Triggers = put(out.Policy.Triggers, pluginserve.TriggerSummary{Name: spec.Name}, func(t pluginserve.TriggerSummary) string { return t.Name })
	}
	if len(out.Manifest) > 0 {
		out.ManifestDigest = pluginsdk.ManifestDigest(out.Manifest)
	}
	if len(out.Triggers) > 0 {
		out.TriggersDigest = pluginsdk.TriggersDigest(out.Triggers)
	}
	return &out
}

// put replaces the entry of list with v's name, or adds v.
func put[T any](list []T, v T, name func(T) string) []T {
	if i := slices.IndexFunc(list, func(x T) bool { return name(x) == name(v) }); i >= 0 {
		list[i] = v
		return list
	}
	return append(list, v)
}

// lookupOffered finds an action a task may be saved with, switched on or not.
func (s *Service) lookupOffered(ctx context.Context, source, action string) (*servedAction, error) {
	if s.triggers == nil {
		return nil, ErrActionsUnavailable
	}
	o, err := s.offered(ctx, source)
	if errors.Is(err, ErrSourceNotServed) {
		return nil, s.notServed(ctx, source)
	}
	if err != nil {
		return nil, err
	}
	return pickServed(o.served, source, action)
}

// pluginsWith lists the plugins here that have a tool or a trigger, by kind.
func pluginsWith(kind string) []string {
	out := []string{}
	for _, meta := range plugin.GetRegistry().List() {
		if (kind == SwitchTool && len(meta.Tools) > 0) || (kind == SwitchTrigger && len(meta.Triggers) > 0) {
			out = append(out, meta.ID)
		}
	}
	return out
}
