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

// What is switched on. A pipeline's tools and triggers run in Marmot only once someone switches them on for it. A task may name one that is off, saving it never switches it on, and until someone does the task waits, paused. What is off is always worked out from what is switched on now, so it is right the moment someone flips a switch. What was off when it was saved is kept, to say why it is paused once nothing is off any more.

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
		t.stillPausedFor(pipelines)
	}
	return nil
}

// stillPausedFor says of each thing t is paused for whether it is on now, and leaves out what an edit took out of it.
func (t *Task) stillPausedFor(pipelines []*pipelineSwitches) {
	var out []PausedFor
	for _, was := range t.PausedFor {
		if !t.uses(was.SwitchOn) {
			continue
		}
		was.On = slices.ContainsFunc(pipelines, func(p *pipelineSwitches) bool { return p.id == was.PipelineID && p.has(was.Kind, was.Name) })
		out = append(out, was)
	}
	t.PausedFor = out
	if !t.Enabled && len(out) > 0 {
		t.DisabledReason = reasonSwitchedOff
		if on, all := t.onNow(); all {
			t.DisabledReason = "It was saved while something it uses was switched off: " + on + ". That is on now. Resume it to start it."
		}
	}
}

func (t *Task) uses(s SwitchOn) bool {
	if s.Kind == SwitchTool {
		return slices.ContainsFunc(t.Actions, func(b ActionBinding) bool { return b.Source == s.Pipeline && b.Action == s.Name })
	}
	on := pluginTrigger(t.Trigger)
	return on != nil && (len(on.Sources) == 0 || slices.Contains(on.Sources, s.Pipeline)) &&
		slices.ContainsFunc(on.Events, func(e string) bool { trigger, _, _ := strings.Cut(e, "/"); return trigger == s.Name })
}

// onNow names what t is paused for, and reports whether nothing it uses is switched off any more.
func (t *Task) onNow() (string, bool) {
	list := make([]SwitchOn, 0, len(t.PausedFor))
	anyOn := false
	for _, p := range t.PausedFor {
		list, anyOn = append(list, p.SwitchOn), anyOn || p.On
	}
	return switchNames(list), anyOn && len(t.NeedsSwitchingOn) == 0
}

// switchNames names tools and events by the titles their plugin gives them and the pipelines they are of.
func switchNames(list []SwitchOn) string {
	names := make([]string, 0, len(list))
	for _, s := range list {
		names = append(names, fmt.Sprintf("%s (%s)", cmp.Or(s.Title, s.Name), s.Pipeline))
	}
	return strings.Join(names, ", ")
}

// stateError is one of the errors above with what it is about in its words.
type stateError struct {
	is   error
	text string
}

func (e *stateError) Error() string { return e.text }

func (e *stateError) Unwrap() error { return e.is }

// Is reports whether target is the same error about the same things.
func (e *stateError) Is(target error) bool {
	t, ok := target.(*stateError)
	return ok && *t == *e
}

// paused is ErrPaused, saying what to do when t waited for something that is on now.
func (t *Task) paused() error {
	if on, all := t.onNow(); all {
		return &stateError{ErrPaused, "this agent was saved while something it uses was switched off: " + on + ". That is on now: resume the agent to start it"}
	}
	return ErrPaused
}

// needsSwitchingOn is ErrNeedsSwitchingOn, naming what is off.
func (t *Task) needsSwitchingOn() error {
	return &stateError{ErrNeedsSwitchingOn, "this agent uses tools or events that are switched off: " + switchNames(t.NeedsSwitchingOn) + ". Switch them on for their pipelines, then resume it"}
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
	// One that waits already goes on waiting, also for what an edit added
	if len(t.NeedsSwitchingOn) > 0 && (t.Enabled || len(t.PausedFor) > 0) {
		t.Enabled, t.DisabledReason = false, reasonSwitchedOff
		for _, n := range t.NeedsSwitchingOn {
			if !slices.ContainsFunc(t.PausedFor, func(p PausedFor) bool { return p.PipelineID == n.PipelineID && p.Kind == n.Kind && p.Name == n.Name }) {
				t.PausedFor = append(t.PausedFor, PausedFor{SwitchOn: n})
			}
		}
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
		return t.needsSwitchingOn()
	}
	return nil
}

// switchedOff reports whether a pipeline here has a tool that nobody has switched on.
func (s *Service) switchedOff(ctx context.Context, pipeline, tool string) (bool, error) {
	pipelines, err := s.store.switches(ctx, []string{pipeline}, nil)
	if err != nil {
		return false, err
	}
	return len(pipelines) > 0 && !pipelines[0].has(SwitchTool, tool), nil
}
