package tasks

import (
	"context"
	"fmt"
	"slices"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/plugin"
)

// A task's logo is the system it is about. Its bindings and a plugin trigger already name their plugins; a task that only queries names none, so the systems it touches are read from what the task is, never from its words: the query sources it is limited to, the pipelines an event filters on and, for callers who may read what its runs did, the sources its recent runs queried. Each is resolved to its plugin through the instance's pipelines, so any plugin is shown the same way.

// maxSystems is as many logos as a row shows.
const maxSystems = 3

// systemRuns is how many of a task's latest runs its queries are read from.
const systemRuns = 3

// SystemOf is a plugin with its logo. A plugin not registered here keeps its id, which the page shows as a generic plugin when it has no mark.
func SystemOf(pluginID string) System {
	logo := pluginID
	if e, err := plugin.GetRegistry().Get(pluginID); err == nil && e.Meta.Icon != "" {
		logo = e.Meta.Icon
	}
	return System{Plugin: pluginID, Logo: logo}
}

// PluginName is the plugin's name as people know it (ClickHouse), or empty when the plugin is not registered here.
func PluginName(id string) string { return providerName(id) }

// withSystems fills in the systems each task touches. The sources a task's recent runs queried are added where viewer may read those runs.
func (s *Service) withSystems(ctx context.Context, list []*Task, viewer auth.Principal) error {
	if len(list) == 0 {
		return nil
	}
	var names []string
	for _, t := range list {
		names = append(names, definedSources(t)...)
	}
	byName, err := s.store.pipelinePlugins(ctx, names)
	if err != nil {
		return err
	}
	readable := make([]string, 0, len(list))
	for _, t := range list {
		if viewer != nil && s.access.MayRead(ctx, viewer, t) {
			readable = append(readable, t.ID)
		}
	}
	ran, err := s.store.queriedPlugins(ctx, readable)
	if err != nil {
		return err
	}
	for _, t := range list {
		var plugins []string
		add := func(p string) {
			if p != "" && !slices.Contains(plugins, p) && len(plugins) < maxSystems {
				plugins = append(plugins, p)
			}
		}
		for _, n := range definedSources(t) {
			add(byName[n])
		}
		for _, p := range ran[t.ID] {
			add(p)
		}
		t.Systems = nil
		for _, p := range plugins {
			t.Systems = append(t.Systems, SystemOf(p))
		}
	}
	return nil
}

// definedSources are the pipelines a task's definition names: the query sources it may use, then those an event filters on.
func definedSources(t *Task) []string {
	out := slices.Clone(t.Sources)
	if on := t.Trigger.On; on != nil {
		out = append(out, on.Filter.Pipelines...)
	}
	return out
}

// pipelinePlugins maps each named pipeline that exists to its plugin. A name with no pipeline is left out.
func (s *store) pipelinePlugins(ctx context.Context, names []string) (map[string]string, error) {
	out := map[string]string{}
	if len(names) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT name, plugin_id FROM ingestion_schedules WHERE name = ANY($1)`, names)
	if err != nil {
		return nil, fmt.Errorf("reading pipelines' plugins: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, p string
		if err := rows.Scan(&name, &p); err != nil {
			return nil, fmt.Errorf("reading a pipeline's plugin: %w", err)
		}
		out[name] = p
	}
	return out, rows.Err()
}

// queriedPlugins are, per task, the plugins of the sources its latest runs queried, first queried first.
func (s *store) queriedPlugins(ctx context.Context, taskIDs []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT r.task_id::text, sc.plugin_id
		FROM (
			SELECT id, task_id, row_number() OVER (PARTITION BY task_id ORDER BY created_at DESC) AS n
			FROM task_runs WHERE task_id = ANY($1::uuid[])
		) r
		JOIN task_run_steps st ON st.run_id = r.id AND st.query_id IS NOT NULL
		JOIN data_queries q ON q.id = st.query_id
		JOIN ingestion_schedules sc ON sc.id = q.source_id
		WHERE r.n <= $2
		GROUP BY r.task_id, sc.plugin_id
		ORDER BY r.task_id, MIN(st.id)`, taskIDs, systemRuns)
	if err != nil {
		return nil, fmt.Errorf("reading what tasks queried: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, p string
		if err := rows.Scan(&id, &p); err != nil {
			return nil, fmt.Errorf("reading what a task queried: %w", err)
		}
		out[id] = append(out[id], p)
	}
	return out, rows.Err()
}
