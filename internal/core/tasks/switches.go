package tasks

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/plugin"
)

// What is switched on. A pipeline's tools and triggers run in Marmot only once someone switches them on for it. A task may name one that is off, saving it never switches it on, and until someone does the task waits, paused. It is always worked out from what is switched on now, never stored, so it is right the moment someone flips a switch.

// reasonSwitchedOff is why a task saved while something it uses is switched off is paused.
const reasonSwitchedOff = "It uses tools or events that are switched off. Switch them on for their pipelines, then resume."

// pipelineSwitches is what is switched on for one pipeline.
type pipelineSwitches struct {
	id, name, plugin string
	// remote is a pipeline whose tools a runner outside Marmot serves. That runner's own policy decides what runs, so there is nothing to switch on here.
	remote   bool
	tools    []string
	triggers []string
}

// has reports whether the tool or trigger can be used without switching anything on.
func (p *pipelineSwitches) has(kind, name string) bool {
	if p.remote {
		return true
	}
	if kind == SwitchTool {
		return slices.Contains(p.tools, name)
	}
	return slices.Contains(p.triggers, name)
}

// switches reads what is switched on for the pipelines with these names and those of these plugins.
func (s *store) switches(ctx context.Context, names, plugins []string) ([]*pipelineSwitches, error) {
	if len(names)+len(plugins) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT s.id::text, s.name, s.plugin_id, s.served_by_id IS NOT NULL,
			COALESCE(p.tools, '{}'), ARRAY(SELECT jsonb_object_keys(COALESCE(p.triggers, '{}'::jsonb)))
		FROM ingestion_schedules s LEFT JOIN pipeline_tools p ON p.schedule_id = s.id
		WHERE s.name = ANY($1) OR s.plugin_id = ANY($2)
		ORDER BY s.name`, names, plugins)
	if err != nil {
		return nil, fmt.Errorf("reading what is switched on: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*pipelineSwitches, error) {
		var p pipelineSwitches
		return &p, row.Scan(&p.id, &p.name, &p.plugin, &p.remote, &p.tools, &p.triggers)
	})
	if err != nil {
		return nil, fmt.Errorf("reading what is switched on: %w", err)
	}
	return out, nil
}

// triggerOn reports whether a pipeline's trigger is switched on now, as has does.
func triggerOn(ctx context.Context, q actions.Queryer, pipeline, trigger string) (bool, error) {
	var on bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM ingestion_schedules s LEFT JOIN pipeline_tools p ON p.schedule_id = s.id
			WHERE s.name = $1 AND (s.served_by_id IS NOT NULL OR p.triggers ? $2))`, pipeline, trigger).Scan(&on); err != nil {
		return false, fmt.Errorf("reading whether %s is switched on for %s: %w", trigger, pipeline, err)
	}
	return on, nil
}

// withSwitches fills in what each task, whose bindings are read already, waits for someone to switch on.
func (s *Service) withSwitches(ctx context.Context, list []*Task) error {
	var names, plugins []string
	for _, t := range list {
		for _, b := range t.Actions {
			names = append(names, b.Source)
		}
		if on := pluginTrigger(t.Trigger); on != nil {
			names = append(names, on.Sources...)
			if len(on.Sources) == 0 {
				plugins = append(plugins, on.Plugin)
			}
		}
	}
	pipelines, err := s.store.switches(ctx, names, plugins)
	if err != nil {
		return err
	}
	for _, t := range list {
		t.NeedsSwitchingOn = needsSwitchingOn(t.Actions, t.Trigger, pipelines)
	}
	return nil
}

func pluginTrigger(tr Trigger) *EventTrigger {
	if tr.Type != TriggerEvent || tr.On == nil || tr.On.SourceKind != SourcePlugin {
		return nil
	}
	return tr.On
}

// needsSwitchingOn is what a task with these bindings and this trigger uses that is off in pipelines. A trigger that names no source can start from any pipeline of its plugin, so it waits only while none of them has it on, and then each is listed. A pipeline that is gone is left out: no switch brings it back.
func needsSwitchingOn(bindings []ActionBinding, tr Trigger, pipelines []*pipelineSwitches) []SwitchOn {
	var out []SwitchOn
	add := func(p *pipelineSwitches, kind, name, title string) {
		n := SwitchOn{Pipeline: p.name, PipelineID: p.id, Kind: kind, Name: name, Title: cmp.Or(title, switchTitle(p.plugin, kind, name))}
		if !slices.ContainsFunc(out, func(o SwitchOn) bool { return o.PipelineID == n.PipelineID && o.Kind == kind && o.Name == name }) {
			out = append(out, n)
		}
	}
	for _, b := range bindings {
		for _, p := range pipelines {
			if p.name == b.Source && !p.has(SwitchTool, b.Action) {
				add(p, SwitchTool, b.Action, b.Title)
			}
		}
	}
	on := pluginTrigger(tr)
	if on == nil {
		return out
	}
	for _, event := range on.Events {
		trigger, _, _ := strings.Cut(event, "/")
		var off []*pipelineSwitches
		anyOn := false
		for _, p := range pipelines {
			switch {
			case p.plugin != on.Plugin || (len(on.Sources) > 0 && !slices.Contains(on.Sources, p.name)):
			case p.has(SwitchTrigger, trigger):
				anyOn = true
			default:
				off = append(off, p)
			}
		}
		if len(on.Sources) == 0 && anyOn {
			continue
		}
		for _, p := range off {
			add(p, SwitchTrigger, trigger, "")
		}
	}
	return out
}

// switchTitle is a tool's or trigger's title in its plugin's manifest, empty when the plugin is not installed here.
func switchTitle(pluginID, kind, name string) string {
	entry, err := plugin.GetRegistry().Get(pluginID)
	if err != nil {
		return ""
	}
	if kind == SwitchTool {
		for _, t := range entry.Meta.Tools {
			if t.Name == name {
				return t.Title
			}
		}
		return ""
	}
	for _, t := range entry.Meta.Triggers {
		if t.Name == name {
			return t.Title
		}
	}
	return ""
}

// waitForSwitches pauses t, about to be saved, when it would be on while something it uses is switched off.
func (s *Service) waitForSwitches(ctx context.Context, t *Task) error {
	if err := s.withSwitches(ctx, []*Task{t}); err != nil {
		return err
	}
	if t.Enabled && len(t.NeedsSwitchingOn) > 0 {
		t.Enabled, t.DisabledReason = false, reasonSwitchedOff
	}
	return nil
}

// checkSwitches returns ErrNeedsSwitchingOn while something the task uses is switched off.
func (s *Service) checkSwitches(ctx context.Context, t *Task) error {
	if err := s.withBindings(ctx, []*Task{t}); err != nil {
		return err
	}
	if err := s.withSwitches(ctx, []*Task{t}); err != nil {
		return err
	}
	if len(t.NeedsSwitchingOn) > 0 {
		return ErrNeedsSwitchingOn
	}
	return nil
}
