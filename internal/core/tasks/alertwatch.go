package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Alerts from a connected source. A Grafana source whose tools can list the alerts firing now already sees every alert a task could start on, so a task listening for Grafana alerts needs nothing else set up: Marmot reads each such source's firing alerts on a timer, through the same tool path a run's reads take (in a runner, with the source's own credentials and policy), and turns an alert that starts or stops firing into one event. An alert source's webhook stays the faster way to hear the same alerts, and is never needed.
//
// What each source had firing is kept in the database, so a restart or another replica taking over starts nothing twice. The first read of a source only records what is firing: a task hears alerts that start after Marmot began watching, not a burst of old ones. A read that fails is retried later and later, up to alertWatchMaxBackoff; a read that was cut short resolves nothing, since a missing alert may only be past the limit.

// AlertOriginWatch is a run's alert read from a connected source.
const AlertOriginWatch = "watch"

const (
	// alertWatchInterval is how often each watched source is read.
	alertWatchInterval = 60 * time.Second
	// alertWatchTick is how often the watcher looks for a source due.
	alertWatchTick = 15 * time.Second
	// alertWatchMaxBackoff bounds the wait after reads keep failing.
	alertWatchMaxBackoff = 15 * time.Minute
	// alertWatchTimeout bounds one read.
	alertWatchTimeout = 30 * time.Second
	// maxWatchedSources bounds the sources one provider is read from.
	maxWatchedSources = 20
	// alertWatchIdentity is who the reads are made as, in the source's audit: Marmot itself, since the alerts serve every task listening.
	alertWatchIdentity = "marmot:alert-watch"
	// alertWatchOrigin is what the reads say they were made for. Plugins run tools for task runs only, so it has the form of one.
	alertWatchOrigin = "task_run:alert-watch"
)

// Action log kinds for the watcher.
const (
	EventAlertWatchChanged   = "alert_watch_changed"
	EventAlertWatchFailed    = "alert_watch_failed"
	EventAlertWatchRecovered = "alert_watch_recovered"
)

// watchTools maps each alerting system Marmot can watch through a connected source to the read that lists its firing alerts. The source's plugin has the system's name.
var watchTools = map[string]string{ProviderGrafana: "list_alerts"}

// AlertReader runs the one read that lists a source's firing alerts.
type AlertReader interface {
	ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error)
}

// AlertWatch is how the watcher reads alerts. The read is Marmot's own, made on a timer for every task that listens and as nobody, so it has no place in the actions service, which acts for someone. It only ever runs a tool in watchTools that its plugin says only reads.
type AlertWatch struct {
	Reader AlertReader
	// Bindings says what a pipeline Marmot's own runner serves points at now, which that runner needs to be told. Without it only sources served by a runner elsewhere are watched.
	Bindings actions.Bindings
}

// watchedSource is a connected source whose firing alerts can be read.
type watchedSource struct {
	name string
	tool string
	// pipelineID is set for a source Marmot's own runner serves, which has to be told which pipeline it is.
	pipelineID string
	digest     string
	spec       pluginsdk.ToolSpec
}

// watchableSources lists the sources whose firing alerts Marmot can read for an alerting system: those of its plugin whose tools a runner runs, with the alerts read allowed by its policy. There are none while Deps.AlertWatch is off. One that could not be looked up is left out and named in the error, which wraps errReportUnknown.
func (s *Service) watchableSources(ctx context.Context, provider string) ([]watchedSource, error) {
	tool, ok := watchTools[provider]
	if !ok || s.alertWatch == nil || s.triggers == nil || s.store.db == nil {
		return nil, nil
	}
	rows, err := s.store.db.Query(ctx, `
		SELECT name, CASE WHEN served_by_id IS NULL THEN id::text ELSE '' END FROM ingestion_schedules WHERE plugin_id = $1 ORDER BY name LIMIT $2`, provider, maxWatchedSources)
	if err != nil {
		return nil, fmt.Errorf("listing %s sources: %w", provider, err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (src watchedSource, err error) {
		return src, row.Scan(&src.name, &src.pipelineID)
	})
	if err != nil {
		return nil, fmt.Errorf("listing %s sources: %w", provider, err)
	}
	var (
		out  []watchedSource
		errs []error
	)
	for _, src := range candidates {
		if src.pipelineID != "" && s.alertWatch.Bindings == nil {
			continue
		}
		sa, err := s.lookupServed(ctx, src.name, tool)
		if errors.Is(err, errReportUnknown) {
			errs = append(errs, err)
			continue
		}
		if err != nil || !sa.spec.ReadOnly() {
			continue
		}
		src.tool, src.digest, src.spec = tool, sa.digest, sa.spec
		out = append(out, src)
	}
	return out, errors.Join(errs...)
}

func (s *Service) startAlertWatch(ctx context.Context) {
	if s.alertWatch == nil || s.triggers == nil || s.store.db == nil {
		return
	}
	task := background.NewSingletonTask(background.SingletonConfig{
		Name:         "tasks-alert-watch",
		DB:           s.store.db,
		Interval:     alertWatchTick,
		InitialDelay: 10 * time.Second,
		TaskFn:       s.watchAlerts,
	})
	s.watcher = task
	task.Start(ctx)
}

func (s *Service) stopAlertWatch() {
	if s.watcher != nil {
		s.watcher.Stop()
	}
}

// listens reports whether an alert trigger hears a source: it names none, or names this one.
func listens(on *EventTrigger, source string) bool {
	return len(on.Sources) == 0 || slices.ContainsFunc(on.Sources, func(n string) bool { return strings.EqualFold(n, source) })
}

// watchAlerts reads every watched source that is due, and forgets the ones no task listens to any more, so watching them again starts afresh.
func (s *Service) watchAlerts(ctx context.Context) error {
	tasks, err := s.store.eventTasks(ctx, SourceAlert)
	if err != nil {
		return err
	}
	watched := []string{}
	var errs []error
	unsure := false
	for _, provider := range AlertProviders {
		var listeners []*Task
		for _, t := range tasks {
			if t.Trigger.On.Plugin == provider {
				listeners = append(listeners, t)
			}
		}
		if len(listeners) == 0 {
			continue
		}
		sources, err := s.watchableSources(ctx, provider)
		if err != nil {
			unsure = true
			errs = append(errs, err)
		}
		for _, src := range sources {
			if !slices.ContainsFunc(listeners, func(t *Task) bool { return listens(t.Trigger.On, src.name) }) {
				continue
			}
			watched = append(watched, src.name)
			if err := s.pollSource(ctx, provider, src, listeners); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if unsure {
		// A source nobody could look up is not one nobody listens to: forgetting it would miss what fires until it is watched again
		return errors.Join(errs...)
	}
	if _, err := s.store.db.Exec(ctx, `DELETE FROM task_alert_watches WHERE NOT (source = ANY($1))`, watched); err != nil {
		errs = append(errs, fmt.Errorf("forgetting unwatched sources: %w", err))
	}
	return errors.Join(errs...)
}

// watchState is a watched source's record.
type watchState struct {
	polled   bool
	due      bool
	failures int
}

func (s *store) watchState(ctx context.Context, source, provider string, now time.Time) (watchState, error) {
	if _, err := s.db.Exec(ctx, `
		INSERT INTO task_alert_watches (source, provider, next_poll_at) VALUES ($1, $2, $3)
		ON CONFLICT (source) DO NOTHING`, source, provider, now); err != nil {
		return watchState{}, fmt.Errorf("recording a watched source: %w", err)
	}
	var (
		st       watchState
		polledAt *time.Time
		next     time.Time
	)
	if err := s.db.QueryRow(ctx, `SELECT polled_at, next_poll_at, failures FROM task_alert_watches WHERE source = $1`, source).
		Scan(&polledAt, &next, &st.failures); err != nil {
		return watchState{}, fmt.Errorf("reading a watched source: %w", err)
	}
	st.polled, st.due = polledAt != nil, !next.After(now)
	return st, nil
}

// watchedAlert is one alert as the read returns it.
type watchedAlert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	State       string            `json:"state"`
	Since       string            `json:"since"`
	Fingerprint string            `json:"fingerprint"`
}

type watchedAlerts struct {
	Alerts    []watchedAlert `json:"alerts"`
	Total     int            `json:"total"`
	Truncated bool           `json:"truncated"`
}

// alertWatchParams asks for as many alerts as the tool returns at once, so fewer reads are cut short.
func alertWatchParams(spec pluginsdk.ToolSpec) map[string]any {
	i := slices.IndexFunc(spec.Params, func(p pluginsdk.ToolParam) bool { return p.Name == "limit" })
	if i < 0 || spec.Params[i].Max <= 0 {
		return map[string]any{}
	}
	return map[string]any{"limit": spec.Params[i].Max}
}

// readAlerts asks a source's runner for the alerts firing on it now.
func (s *Service) readAlerts(ctx context.Context, src watchedSource) (*pluginsdk.ToolResult, error) {
	call := pluginserve.ToolCall{
		Source: src.name, ID: uuid.NewString(), ManifestDigest: src.digest,
		Request: pluginsdk.ToolRequest{Tool: src.tool, Params: alertWatchParams(src.spec), Identity: alertWatchIdentity, Origin: alertWatchOrigin},
	}
	if src.pipelineID != "" {
		var err error
		if call.Binding, err = s.alertWatch.Bindings.Binding(ctx, src.pipelineID); err != nil {
			return nil, fmt.Errorf("reading the source's settings: %w", err)
		}
	}
	result, _, err := s.alertWatch.Reader.ExecuteTool(ctx, call)
	return result, err
}

// pollSource reads one source if it is due and delivers what changed.
func (s *Service) pollSource(ctx context.Context, provider string, src watchedSource, listeners []*Task) error {
	now := s.now().UTC()
	st, err := s.store.watchState(ctx, src.name, provider, now)
	if err != nil || !st.due {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, alertWatchTimeout)
	result, err := s.readAlerts(rctx, src)
	cancel()
	var read watchedAlerts
	if err == nil {
		if result == nil || json.Unmarshal(result.Output, &read) != nil {
			err = errors.New("the alerts read did not return a list of alerts")
		}
	}
	if err != nil {
		return s.watchFailed(ctx, provider, src.name, st, err, now)
	}

	firing := map[string]*AlertEvent{}
	for _, a := range read.Alerts {
		if a.State != "" && a.State != "active" && a.State != "firing" {
			continue
		}
		ev := watchEvent(provider, src.name, a, now)
		firing[ev.Fingerprint] = ev
	}
	before, err := s.store.watchedAlerts(ctx, src.name)
	if err != nil {
		return err
	}
	var started, resolved []*AlertEvent
	for fp, ev := range firing {
		if _, ok := before[fp]; !ok {
			started = append(started, ev)
		}
	}
	// A read cut short says nothing about the alerts past its limit.
	if !read.Truncated {
		for fp, ev := range before {
			if _, ok := firing[fp]; !ok {
				ev.Event, ev.ObservedAt = EventAlertResolved, now
				resolved = append(resolved, ev)
			}
		}
	}
	if st.polled && len(started)+len(resolved) > 0 {
		missed, err := s.deliverWatched(ctx, src.name, listeners, slices.Concat(started, resolved))
		if err != nil {
			return err
		}
		// What could not be recorded is not kept as seen either, so the next read finds it again
		lost := func(ev *AlertEvent) bool { return missed[ev.Fingerprint] }
		started, resolved = slices.DeleteFunc(started, lost), slices.DeleteFunc(resolved, lost)
		if err := s.store.logEvent(ctx, now, actions.Entry{Kind: EventAlertWatchChanged, Actor: alertWatchIdentity, Detail: map[string]any{
			"source": src.name, "provider": provider, "firing": len(started), "resolved": len(resolved),
		}}); err != nil {
			log.Warn().Err(err).Str("source", src.name).Msg("Recording watched alerts failed")
		}
	}
	if st.failures > 0 {
		if err := s.store.logEvent(ctx, now, actions.Entry{Kind: EventAlertWatchRecovered, Actor: alertWatchIdentity,
			Detail: map[string]any{"source": src.name, "provider": provider}}); err != nil {
			log.Warn().Err(err).Str("source", src.name).Msg("Recording a watched source recovering failed")
		}
	}
	return s.store.saveWatched(ctx, src.name, started, resolved, now)
}

// watchEvent is a firing alert as an event. Its fingerprint is the source's own, or one made from its labels, kept per source, so the same alert seen again is the same event and one from another source is not.
func watchEvent(provider, source string, a watchedAlert, now time.Time) *AlertEvent {
	labels := boundLabels(a.Labels)
	fp := sanitizeLine(a.Fingerprint)
	if fp == "" {
		fp = labelsFingerprint(labels)
	}
	observed := now
	if at, err := time.Parse(time.RFC3339Nano, a.Since); err == nil && !at.After(now.Add(time.Minute)) {
		observed = at.UTC()
	}
	return &AlertEvent{
		Origin: AlertOriginWatch, Plugin: provider, Source: source, Event: EventAlertFiring,
		Labels: labels, ObservedAt: observed, Target: targetFromLabels(labels),
		Fingerprint: watchFingerprint(source, provider, truncate(fp, 200)),
		Detail:      untrustedDetail(a.Annotations["summary"] + " " + a.Annotations["description"]),
	}
}

func watchFingerprint(source, provider, alert string) string {
	h := sha256.New()
	for _, part := range []string{"marmot watched alert fingerprint v1", source, provider, alert} {
		fmt.Fprintf(h, "%d:%s;", len(part), part)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// deliverWatched hands each change to the tasks listening to the source whose principal may use it: reading a source's alerts takes the access acting on it takes, so a task cannot learn through its trigger what it could not read itself. It returns the fingerprints of those it could not record.
func (s *Service) deliverWatched(ctx context.Context, source string, listeners []*Task, events []*AlertEvent) (map[string]bool, error) {
	var allowed []*Task
	for _, t := range listeners {
		if !listens(t.Trigger.On, source) {
			continue
		}
		id, err := s.actsAs(ctx, t.Owner, t.RunAs)
		if errors.Is(err, ErrRunAsUnavailable) {
			// No run would start to find this out
			s.pauseBroken(ctx, t, cannotAct(t.RunAs, err))
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("resolving who listens to %s: %w", source, err)
		}
		if !id.MayUseSource(ctx, source) {
			continue
		}
		allowed = append(allowed, t)
	}
	if len(allowed) == 0 {
		return nil, nil
	}
	missed := map[string]bool{}
	for i, ev := range events {
		if i >= maxWebhookAlerts {
			break
		}
		in := *ev
		// The fingerprint the event is recorded under also says which way it went, so an alert that resolves and fires again is a new event.
		in.Fingerprint = watchFingerprint(source, in.Event, ev.Fingerprint)
		if _, err := s.deliverTo(ctx, allowed, in.incoming(SourceAlert), ""); err != nil {
			missed[ev.Fingerprint] = true
			log.Warn().Err(err).Str("source", source).Msg("A watched alert could not be recorded; the next read finds it again")
		}
	}
	return missed, nil
}

// watchFailed records a failed read and spaces out the next one. The first failure in a row goes into the action log; the rest only into the record.
func (s *Service) watchFailed(ctx context.Context, provider, source string, st watchState, cause error, now time.Time) error {
	failures := st.failures + 1
	wait := alertWatchInterval << min(failures, 4)
	wait = min(wait, alertWatchMaxBackoff)
	msg := truncate(llm.RedactSecrets(sanitizeLine(cause.Error())), 500)
	if _, err := s.store.db.Exec(ctx, `
		UPDATE task_alert_watches SET failures = $2, last_error = $3, next_poll_at = $4 WHERE source = $1`,
		source, failures, msg, now.Add(wait)); err != nil {
		return fmt.Errorf("recording a failed alerts read: %w", err)
	}
	if st.failures == 0 {
		if err := s.store.logEvent(ctx, now, actions.Entry{Kind: EventAlertWatchFailed, Actor: alertWatchIdentity,
			Detail: map[string]any{"source": source, "provider": provider, "error": msg}}); err != nil {
			log.Warn().Err(err).Str("source", source).Msg("Recording a failed alerts read failed")
		}
	}
	log.Warn().Str("source", source).Str("error", msg).Msg("Reading a source's firing alerts failed")
	return nil
}

func (s *store) watchedAlerts(ctx context.Context, source string) (map[string]*AlertEvent, error) {
	rows, err := s.db.Query(ctx, `SELECT fingerprint, alert FROM task_alert_watch_alerts WHERE source = $1`, source)
	if err != nil {
		return nil, fmt.Errorf("reading watched alerts: %w", err)
	}
	defer rows.Close()
	out := map[string]*AlertEvent{}
	for rows.Next() {
		var (
			fp  string
			raw []byte
		)
		if err := rows.Scan(&fp, &raw); err != nil {
			return nil, err
		}
		ev := &AlertEvent{}
		if err := json.Unmarshal(raw, ev); err != nil {
			continue
		}
		out[fp] = ev
	}
	return out, rows.Err()
}

// saveWatched records what is firing now and that the source was read.
func (s *store) saveWatched(ctx context.Context, source string, started, resolved []*AlertEvent, now time.Time) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	for _, ev := range resolved {
		if _, err := tx.Exec(ctx, `DELETE FROM task_alert_watch_alerts WHERE source = $1 AND fingerprint = $2`, source, ev.Fingerprint); err != nil {
			return fmt.Errorf("forgetting a resolved alert: %w", err)
		}
	}
	for _, ev := range started {
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO task_alert_watch_alerts (source, fingerprint, alert, seen_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT (source, fingerprint) DO UPDATE SET alert = EXCLUDED.alert, seen_at = EXCLUDED.seen_at`,
			source, ev.Fingerprint, raw, now); err != nil {
			return fmt.Errorf("recording a firing alert: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_alert_watches SET polled_at = $2, next_poll_at = $3, failures = 0, last_error = '' WHERE source = $1`,
		source, now, now.Add(alertWatchInterval)); err != nil {
		return fmt.Errorf("recording an alerts read: %w", err)
	}
	return tx.Commit(ctx)
}
