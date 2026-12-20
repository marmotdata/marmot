package tableau

import (
	"context"
	"fmt"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Triggers watch the site's extract refreshes and report the ones that fail. They only read. Which triggers run, and their parameters, come from the runner's own policy: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerExtractRefreshFailed = "extract_refresh_failed"
	defaultPollSeconds          = 300
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:        triggerExtractRefreshFailed,
		Version:     1,
		Title:       "Extract refresh failed",
		Description: "Polls the site's extract refresh jobs and fires once per job that ends in Failed after the watch starts. The event names the job and carries the refreshed content's name as title.",
		Targets:     []pluginsdk.TargetKind{kindJob},
		Conditions:  []string{"failed"},
		Params: []pluginsdk.ToolParam{
			{Name: "poll_seconds", Description: "Seconds between polls, 300 by default", Type: pluginsdk.ParamInt, Min: 30, Max: 3600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls for failed extract refreshes until ctx ends. Jobs that had already failed when the watch started are remembered and never reported, so a restart does not replay history.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerExtractRefreshFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	interval := defaultPollSeconds * time.Second
	if n, ok := params["poll_seconds"].(int64); ok && n > 0 {
		interval = time.Duration(n) * time.Second
	}
	w := &failureWatch{config: config, seen: map[string]bool{}, now: time.Now}
	return w.run(ctx, interval, emit)
}

type failureWatch struct {
	config *Config
	client *client
	seen   map[string]bool
	now    func() time.Time
}

func (w *failureWatch) run(ctx context.Context, interval time.Duration, emit func(pluginsdk.TriggerEvent) error) error {
	defer func() {
		if w.client != nil {
			w.client.signOut(ctx)
		}
	}()
	if _, err := w.poll(ctx, true); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		events, err := w.poll(ctx, false)
		if err != nil {
			return err
		}
		for _, ev := range events {
			if err := emit(ev); err != nil {
				return err
			}
		}
	}
}

// poll reads the newest failed refresh jobs and returns events for those not seen before. The first poll only records what has already failed. A session Tableau has expired is opened again once.
func (w *failureWatch) poll(ctx context.Context, baseline bool) ([]pluginsdk.TriggerEvent, error) {
	jobs, err := w.failedJobs(ctx)
	if err != nil && isUnauthorised(err) {
		w.client = nil
		jobs, err = w.failedJobs(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("listing failed extract refreshes: %w", err)
	}
	var events []pluginsdk.TriggerEvent
	for i := len(jobs) - 1; i >= 0; i-- {
		j := jobs[i]
		if j.ID == "" || w.seen[j.ID] {
			continue
		}
		w.seen[j.ID] = true
		if baseline {
			continue
		}
		facts := map[string]any{"condition": "failed", "job_type": j.JobType}
		if j.Title != "" {
			facts["title"] = truncate(j.Title, pluginsdk.MaxTriggerFactLength)
		}
		if j.EndedAt != "" {
			facts["ended_at"] = j.EndedAt
		}
		events = append(events, pluginsdk.TriggerEvent{
			Trigger:     triggerExtractRefreshFailed,
			Target:      pluginsdk.TriggerTarget{Kind: kindJob, Name: j.ID},
			Facts:       facts,
			ObservedAt:  w.now(),
			Fingerprint: pluginsdk.TriggerFingerprint(triggerExtractRefreshFailed, j.ID),
			Detail:      j.Subtitle,
		})
	}
	return events, nil
}

func (w *failureWatch) failedJobs(ctx context.Context) ([]backgroundJob, error) {
	if w.client == nil {
		c := newClient(w.config, 60*time.Second)
		if err := c.signIn(ctx, w.config); err != nil {
			return nil, err
		}
		w.client = c
	}
	return w.client.refreshJobs(ctx, "Failed", 100)
}

func isUnauthorised(err error) bool {
	ae, ok := asAPIError(err)
	return ok && ae.Status == 401
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}
