package tasks

import (
	"context"

	"github.com/marmotdata/marmot/internal/core/consolepages"
	"github.com/marmotdata/marmot/internal/plugin"
)

// taskWithBindings reads a task as saved now, with its action bindings.
func (s *Service) taskWithBindings(ctx context.Context, id string) (*Task, error) {
	t, err := s.store.getTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.withBindings(ctx, []*Task{t}); err != nil {
		return nil, err
	}
	return t, nil
}

// withBindings fills in each task's bindings and reach.
func (s *Service) withBindings(ctx context.Context, list []*Task) error {
	ids := make([]string, 0, len(list))
	for _, t := range list {
		ids = append(ids, t.ID)
	}
	bs, err := s.store.bindings(ctx, ids)
	if err != nil {
		return err
	}
	for _, t := range list {
		if b := bs[t.ID]; b != nil {
			t.Actions = b
		}
		t.Reach = reachOf(t.Actions)
	}
	return nil
}

// TaskPath is the task's page in Marmot, which people know as an agent.
func TaskPath(taskID string) string {
	return consolepages.Agent(taskID)
}

// RunPath is the page in Marmot of one run of a task.
func RunPath(taskID, runID string) string {
	return consolepages.AgentRun(taskID, runID)
}

// providerName is the plugin's name as people know it, or empty when the plugin is not registered here.
func providerName(id string) string {
	if id == "" {
		return ""
	}
	if e, err := plugin.GetRegistry().Get(id); err == nil {
		return e.Meta.Name
	}
	return ""
}
