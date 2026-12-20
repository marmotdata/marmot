package jenkins

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Jenkins and report failed builds as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerBuildFailed = "build_failed"

	conditionFailure  = "failure"
	conditionUnstable = "unstable"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
)

var failedResults = []string{conditionFailure, conditionUnstable}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerBuildFailed,
			Version:     1,
			Title:       "Build failed",
			Description: "Polls Jenkins and fires once for each completed build of a watched job that ended in failure or as unstable. The next failed build fires again.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Conditions:  failedResults,
			Params: []pluginsdk.ToolParam{
				{Name: "jobs", Description: "Full names of the jobs to watch. Defaults to every job the plugin catalogs", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 512},
				{Name: "results", Description: "Results to report, failure or unstable. Defaults to both", Type: pluginsdk.ParamEnumList, MaxItems: len(failedResults), Enum: failedResults},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Jenkins until ctx ends, emitting an event for each new failed build.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerBuildFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w := newWatch(newConfiguredClient(ctx, config), config, params)
	interval := time.Duration(defaultIntervalMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok {
		interval = time.Duration(n) * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, so a blip in Jenkins does not end the watch.
			log.Warn().Err(err).Msg("Polling Jenkins failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c       *client
	config  *Config
	jobs    []string
	results []string
	// seen holds the builds already reported, by fingerprint, for the jobs' current last builds.
	seen map[string]bool
}

func newWatch(c *client, config *Config, params map[string]any) *watch {
	w := &watch{c: c, config: config, results: failedResults, seen: map[string]bool{}}
	if v, ok := params["jobs"].([]string); ok {
		for _, j := range v {
			if j = strings.Trim(strings.TrimSpace(j), "/"); checkFullName(j) == nil {
				w.jobs = append(w.jobs, j)
			}
		}
	}
	if v, ok := params["results"].([]string); ok && len(v) > 0 {
		w.results = v
	}
	return w
}

// watchedJob is a job's last completed build as the watch reads it.
type watchedJob struct {
	fullName string
	last     *buildRef
}

// list returns the watched jobs with their last completed builds.
func (w *watch) list(ctx context.Context) ([]watchedJob, error) {
	var out []watchedJob
	if len(w.jobs) > 0 {
		for _, j := range w.jobs {
			it, err := w.c.getItem(ctx, j)
			if err != nil {
				return nil, fmt.Errorf("reading Jenkins job %s: %w", j, err)
			}
			out = append(out, watchedJob{fullName: j, last: it.LastCompletedBuild})
		}
		return out, nil
	}
	d := &discovery{config: w.config}
	var walk func(folder string, depth int) error
	walk = func(folder string, depth int) error {
		items, err := w.c.listItems(ctx, folder)
		if err != nil {
			return fmt.Errorf("listing Jenkins jobs in %q: %w", folder, err)
		}
		for _, it := range items {
			if it.FullName == "" {
				it.FullName = joinName(folder, it.Name)
			}
			catalog, descend := d.inScope(it.FullName)
			if it.isFolder() {
				if descend && depth < w.config.MaxDepth {
					if err := walk(it.FullName, depth+1); err != nil {
						return err
					}
				}
				continue
			}
			if catalog {
				out = append(out, watchedJob{fullName: it.FullName, last: it.LastCompletedBuild})
			}
		}
		return nil
	}
	return out, walk("", 1)
}

// poll reads every watched job once and emits its last build if it newly failed.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	jobs, err := w.list(ctx)
	if err != nil {
		return err
	}
	current := map[string]bool{}
	for _, j := range jobs {
		ev, ok := failedEvent(j, w.results, now)
		if !ok {
			continue
		}
		current[ev.Fingerprint] = true
		if w.seen[ev.Fingerprint] {
			continue
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for Jenkins job %s: %w", j.fullName, err)
		}
		w.seen[ev.Fingerprint] = true
	}
	// Only the builds that are still a job's last one are remembered, so the set stays small.
	for fp := range w.seen {
		if !current[fp] {
			delete(w.seen, fp)
		}
	}
	return nil
}

// failedEvent returns the event a job's last completed build raises, if it ended in a watched result.
func failedEvent(j watchedJob, results []string, now time.Time) (pluginsdk.TriggerEvent, bool) {
	if j.last == nil || !slices.Contains(results, strings.ToLower(j.last.Result)) {
		return pluginsdk.TriggerEvent{}, false
	}
	namespace, name := "", j.fullName
	if i := strings.LastIndex(j.fullName, "/"); i >= 0 {
		namespace = j.fullName[:i]
	}
	number := fmt.Sprint(j.last.Number)
	return pluginsdk.TriggerEvent{
		Trigger:     triggerBuildFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindJob, Namespace: namespace, Name: name},
		Facts:       map[string]any{"condition": strings.ToLower(j.last.Result), "job": j.fullName, "build": j.last.Number},
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerBuildFailed, j.fullName, number),
	}, true
}
