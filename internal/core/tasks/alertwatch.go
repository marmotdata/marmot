package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/health"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Alerts from a connected source. A Grafana source whose tools can list the alerts firing now already sees every alert a task could start on, so a task listening for Grafana alerts needs nothing else set up: Marmot reads each such source's firing alerts on a timer, through the same tool path a run's reads take (in a runner, with the source's own credentials and policy), and turns an alert that starts or stops firing into one event. An alert source's webhook stays the faster way to hear the same alerts, and is never needed.
//
// A Kubernetes source is read in the same way for Deps.Health alone.
//
// The same read tells Deps.Health what is firing, for a source whose alerts read somebody switched on, whether or not a task listens. Where one listens the read is the task's, on the task's times, so a source is never read twice. A task's own record of a source starts when a task begins to listen, as it always did.
//
// What each source had firing is kept in the database, so a restart or another replica taking over starts nothing twice. The first read of a source only records what is firing: a task hears alerts that start after Marmot began watching, not a burst of old ones. A read that fails is retried later and later, up to alertWatchMaxBackoff; a read that was cut short resolves nothing, since a missing alert may only be past the limit.
//
// An alert that a read lacks isn't over yet: just after a restart Grafana's Alertmanager lists none until its rules have run again. So before anything ends the source is asked once more, by its rules. If that can't be asked or read, health is told of no end, and a task's record forgets the alert without telling the task, so that it hears when the alert fires again.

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

// fromRules is the param of a watchTools read that has it tell what the source's rules say fires. Older plugins don't have it.
const fromRules = "from_rules"

// providerKubernetes is no alerting system: no task listens to what it brings, only Deps.Health.
const providerKubernetes = "kubernetes"

// readTool is the read Marmot makes on a timer of a provider's sources, or nothing.
func readTool(provider string) string {
	if provider == providerKubernetes {
		return "list_unhealthy"
	}
	return watchTools[provider]
}

// AlertReader runs the one read that lists a source's firing alerts.
type AlertReader interface {
	ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error)
}

// Health hears what every source that is read says is wrong. *health.Store is one.
type Health interface {
	Watch(ctx context.Context, source, provider string, now time.Time) (due bool, failures int, err error)
	Held(ctx context.Context, source string) ([]string, error)
	Record(ctx context.Context, r health.Read) error
	Failed(ctx context.Context, source string, next time.Time) error
	KeepOnly(ctx context.Context, sources []string) error
}

// AlertWatch is how the watcher reads alerts. The read is Marmot's own, made on a timer for every task that listens and for Deps.Health, and as nobody, so it has no place in the actions service, which acts for someone. It only ever runs a tool that readTool names and that its plugin says only reads.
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
	// scheduleID is the pipeline, and on whether somebody switched the read on for it, which for a source served elsewhere only its runner can say.
	scheduleID string
	on         bool
	// err is why its alerts can't be read now.
	err error
}

// watchableSources lists the sources whose firing alerts Marmot can read for an alerting system: those of its plugin whose tools a runner runs, with the alerts read allowed by its policy. There are none while Deps.AlertWatch is off. One that could not be looked up is left out and named in the error, which wraps errReportUnknown.
func (s *Service) watchableSources(ctx context.Context, provider string) ([]watchedSource, error) {
	all, err := s.alertSources(ctx, provider)
	if err != nil {
		return nil, err
	}
	return watchable(all)
}

func watchable(all []watchedSource) ([]watchedSource, error) {
	var (
		out  []watchedSource
		errs []error
	)
	for _, src := range all {
		switch {
		case src.err == nil:
			out = append(out, src)
		case errors.Is(src.err, errReportUnknown):
			errs = append(errs, src.err)
		}
	}
	return out, errors.Join(errs...)
}

// errNotARead is a tool that a plugin doesn't say only reads.
var errNotARead = errors.New("the alerts read may change something")

// errNoPlace is a source past maxWatchedSources. Nobody reads it, so what it would say is not known.
var errNoPlace = errors.New("too many sources of this kind are watched")

// alertSources lists the sources of a provider's plugin, each with why it can't be read, if it can't. Those that are switched on come first, so that none loses its place to one that isn't.
func (s *Service) alertSources(ctx context.Context, provider string) ([]watchedSource, error) {
	tool := readTool(provider)
	if tool == "" || s.alertWatch == nil || s.triggers == nil || s.store.db == nil {
		return nil, nil
	}
	rows, err := s.store.db.Query(ctx, `
		SELECT s.name, CASE WHEN s.served_by_id IS NULL THEN s.id::text ELSE '' END, s.id::text, s.served_by_id IS NOT NULL OR $2 = ANY(COALESCE(t.tools, '{}'))
		FROM ingestion_schedules s LEFT JOIN pipeline_tools t ON t.schedule_id = s.id
		WHERE s.plugin_id = $1 ORDER BY 4 DESC, s.name`, provider, tool)
	if err != nil {
		return nil, fmt.Errorf("listing %s sources: %w", provider, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (src watchedSource, err error) {
		return src, row.Scan(&src.name, &src.pipelineID, &src.scheduleID, &src.on)
	})
	if err != nil {
		return nil, fmt.Errorf("listing %s sources: %w", provider, err)
	}
	var out []watchedSource
	for i, src := range found {
		if src.pipelineID != "" && s.alertWatch.Bindings == nil {
			continue
		}
		if i >= maxWatchedSources {
			src.err = errNoPlace
			out = append(out, src)
			continue
		}
		sa, err := s.lookupServed(ctx, src.name, tool)
		switch {
		case err != nil:
			src.err = err
		case !sa.spec.ReadOnly():
			src.err = errNotARead
		default:
			src.tool, src.digest, src.spec = tool, sa.digest, sa.spec
		}
		out = append(out, src)
	}
	return out, nil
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

// dueRead is a source to read now, for the tasks that listen, for Deps.Health or for both.
type dueRead struct {
	provider string
	src      watchedSource
	// listeners are those of the provider, and none when no task listens to this source.
	listeners []*Task
	state     watchState
	// health is whether Deps.Health hears of it, and healthFailures how many of its reads failed in a row.
	health         bool
	healthFailures int

	alerts    watchedAlerts
	unhealthy unhealthyThings
	// still are the fingerprints of alerts the read lacks that fire all the same, and unsure is that this could not be asked.
	still  map[string]bool
	unsure bool
	// settings tells the settings it was read with from others.
	settings []byte
	err      error
}

// watchAlerts reads every watched source that is due, and forgets the ones no task listens to any more, so watching them again starts afresh. While everything is stopped it reads none, as no tool runs then, and forgets them all, as what happens meanwhile is not run.
func (s *Service) watchAlerts(ctx context.Context) error {
	tasks, err := s.store.eventTasks(ctx, SourceAlert)
	if err != nil {
		return err
	}
	err = s.actionsAllowed(ctx, nil)
	stopped := errors.Is(err, actions.ErrPaused)
	if stopped {
		tasks = nil
	} else if err != nil && !errors.Is(err, ErrActionsUnavailable) {
		return err
	}
	watched, healthy := []string{}, []string{}
	var (
		errs []error
		due  []*dueRead
	)
	unsure, healthUnsure := false, false
	now := s.now().UTC()
	for _, provider := range slices.Concat(AlertProviders, []string{providerKubernetes}) {
		var listeners []*Task
		for _, t := range tasks {
			if t.Trigger.On.Plugin == provider {
				listeners = append(listeners, t)
			}
		}
		if len(listeners) == 0 && s.health == nil {
			continue
		}
		all, err := s.alertSources(ctx, provider)
		healthUnsure = healthUnsure || err != nil
		if err == nil && len(listeners) > 0 {
			_, err = watchable(all)
		}
		if err != nil {
			unsure = unsure || len(listeners) > 0
			errs = append(errs, err)
		}
		for _, src := range all {
			r := &dueRead{provider: provider, src: src}
			healthDue := false
			if s.health != nil && readForHealth(src) {
				healthy = append(healthy, src.name)
				if r.health, healthDue, r.healthFailures, err = s.healthDue(ctx, provider, src, now); err != nil {
					errs = append(errs, err)
				}
			}
			if src.err != nil {
				continue
			}
			if slices.ContainsFunc(listeners, func(t *Task) bool { return listens(t.Trigger.On, src.name) }) {
				watched = append(watched, src.name)
				if r.state, err = s.store.watchState(ctx, src.name, provider, now); err != nil {
					errs = append(errs, err)
					continue
				}
				r.listeners, healthDue = listeners, r.state.due
			}
			if healthDue && !stopped {
				due = append(due, r)
			}
		}
	}
	errs = append(errs, s.readDue(ctx, due, now)...)
	if s.health != nil && !healthUnsure {
		if err := s.health.KeepOnly(ctx, healthy); err != nil {
			errs = append(errs, err)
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

// readForHealth reports whether somebody has the alerts of a source read. One whose runner can't be asked now still counts, as what it said is then not known rather than gone, and one whose runner is there and refuses doesn't.
func readForHealth(src watchedSource) bool {
	var away *notServedError
	return src.on && (src.err == nil || errors.Is(src.err, errReportUnknown) || errors.Is(src.err, errNoPlace) || errors.As(src.err, &away) && away.why.Cause != pipelinetools.CauseNoneServed)
}

// healthDue notes that a source is read for Deps.Health and says whether it is due. One that can't be asked is noted only where Marmot itself knows that the read is switched on.
func (s *Service) healthDue(ctx context.Context, provider string, src watchedSource, now time.Time) (on, due bool, failures int, err error) {
	if src.err != nil && src.pipelineID == "" {
		return false, false, 0, nil
	}
	due, failures, err = s.health.Watch(ctx, src.name, provider, now)
	return err == nil, due && src.err == nil, failures, err
}

// readDue reads sources side by side, so that one that is slow or down holds up no other, and takes in what each said one after the other.
func (s *Service) readDue(ctx context.Context, due []*dueRead, now time.Time) []error {
	done := make(chan *dueRead, len(due))
	for _, r := range due {
		go func() {
			r.err = fault.Try(fault.About{"source": r.src.name}, "Reading what is wrong on a source failed", func() (err error) {
				if r.provider == providerKubernetes {
					return s.readInto(ctx, r, &r.unhealthy, false)
				}
				if err = s.readInto(ctx, r, &r.alerts, false); err != nil {
					return err
				}
				return s.askOfMissing(ctx, r, now)
			})
			done <- r
		}()
	}
	var errs []error
	for range due {
		r := <-done
		if r.listeners != nil {
			if err := s.heardSource(ctx, r, now); err != nil {
				errs = append(errs, err)
			}
		}
		if r.health {
			if err := s.tellHealth(ctx, r, now); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errs
}

// askOfMissing asks a source by its rules whether what it said before still fires, if its read would end any of it.
func (s *Service) askOfMissing(ctx context.Context, r *dueRead, now time.Time) error {
	if r.alerts.Truncated {
		return nil
	}
	var held []string
	if r.health {
		var err error
		if held, err = s.health.Held(ctx, r.src.name); err != nil {
			return err
		}
	}
	if r.listeners != nil {
		before, err := s.store.watchedAlerts(ctx, r.src.name)
		if err != nil {
			return err
		}
		held = slices.AppendSeq(held, maps.Keys(before))
	}
	firing := r.firing(r.alerts, now)
	missing := slices.DeleteFunc(held, func(fp string) bool { return firing[fp] })
	if len(missing) == 0 {
		return nil
	}
	if !hasParam(r.src.spec, fromRules) {
		r.unsure = true
		return nil
	}
	var rules watchedAlerts
	if err := s.readInto(ctx, r, &rules, true); err != nil {
		log.Warn().Str("source", r.src.name).Str("error", watchError(err)).Msg("Asking a source whether its alerts still fire failed")
		r.unsure = true
		return nil
	}
	r.unsure, r.still = rules.Truncated, map[string]bool{}
	firing = r.firing(rules, now)
	for _, fp := range missing {
		if firing[fp] {
			r.still[fp] = true
		}
	}
	return nil
}

// firing are the fingerprints of the alerts of a read that fire.
func (r *dueRead) firing(read watchedAlerts, now time.Time) map[string]bool {
	out := map[string]bool{}
	for _, a := range read.Alerts {
		if a.fires() {
			out[watchEvent(r.provider, r.src.name, a, now).Fingerprint] = true
		}
	}
	return out
}

// tellHealth hands Deps.Health what a read brought, or that it failed.
func (s *Service) tellHealth(ctx context.Context, r *dueRead, now time.Time) error {
	if r.err != nil {
		if r.listeners == nil {
			log.Warn().Str("source", r.src.name).Str("error", watchError(r.err)).Msg("Reading what is wrong on a source failed")
		}
		return s.health.Failed(ctx, r.src.name, now.Add(waitAfter(r.healthFailures+1)))
	}
	read := health.Read{
		Source: r.src.name, ScheduleID: r.src.scheduleID, At: now, Next: now.Add(alertWatchInterval), Settings: r.settings,
		Complete: !r.alerts.Truncated, Still: slices.Collect(maps.Keys(r.still)), Unsure: r.unsure,
	}
	seen := map[string]bool{}
	for _, a := range r.alerts.Alerts {
		fp := watchEvent(r.provider, r.src.name, a, now).Fingerprint
		if !a.fires() || seen[fp] {
			continue
		}
		seen[fp] = true
		read.Alerts = append(read.Alerts, health.Alert{Fingerprint: fp, Labels: a.Labels, Annotations: a.Annotations, Since: a.Since})
	}
	if r.provider == providerKubernetes {
		read.Complete, read.NotRead = !r.unhealthy.Truncated && r.unhealthy.Total <= len(r.unhealthy.Unhealthy), r.unhealthy.NotRead
	}
	for _, c := range r.unhealthy.Unhealthy {
		about := []string{c.Kind, c.Namespace, c.Name, c.Condition}
		if c.Condition == health.CodeNodeUnhealthy {
			about = append(about, c.Reason)
		}
		fp := watchFingerprint(r.src.name, r.provider, strings.Join(about, "/"))
		if seen[fp] {
			continue
		}
		seen[fp] = true
		read.Conditions = append(read.Conditions, health.Condition{Fingerprint: fp, Kind: c.Kind, Namespace: c.Namespace, Name: c.Name, Code: c.Condition, Reason: c.Reason, Message: c.Message, Since: c.Since})
	}
	return s.health.Record(ctx, read)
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

// fires is false for an alert that is silenced or still waits to fire.
func (a watchedAlert) fires() bool {
	return a.State == "" || a.State == "active" || a.State == "firing"
}

type watchedAlerts struct {
	Alerts    []watchedAlert `json:"alerts"`
	Total     int            `json:"total"`
	Truncated bool           `json:"truncated"`
}

// unhealthyThings is what the Kubernetes plugin's list_unhealthy returns.
type unhealthyThings struct {
	Unhealthy []struct {
		Kind      string `json:"kind"`
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Condition string `json:"condition"`
		Reason    string `json:"reason"`
		Message   string `json:"message"`
		Since     string `json:"since"`
	} `json:"unhealthy"`
	Total     int      `json:"total"`
	Truncated bool     `json:"truncated"`
	NotRead   []string `json:"not_read"`
}

// alertWatchParams asks for as many alerts as the tool returns at once, so fewer reads are cut short.
func alertWatchParams(spec pluginsdk.ToolSpec, rules bool) map[string]any {
	params := map[string]any{}
	if i := slices.IndexFunc(spec.Params, func(p pluginsdk.ToolParam) bool { return p.Name == "limit" }); i >= 0 && spec.Params[i].Max > 0 {
		params["limit"] = spec.Params[i].Max
	}
	if rules {
		params[fromRules] = true
	}
	return params
}

func hasParam(spec pluginsdk.ToolSpec, name string) bool {
	return slices.ContainsFunc(spec.Params, func(p pluginsdk.ToolParam) bool { return p.Name == name })
}

// readAlerts asks a source's runner for the alerts firing on it now, by its rules if rules is set.
func (s *Service) readAlerts(ctx context.Context, r *dueRead, rules bool) (*pluginsdk.ToolResult, error) {
	src := r.src
	call := pluginserve.ToolCall{
		Source: src.name, ID: uuid.NewString(), ManifestDigest: src.digest,
		Request: pluginsdk.ToolRequest{Tool: src.tool, Params: alertWatchParams(src.spec, rules), Identity: alertWatchIdentity, Origin: alertWatchOrigin},
	}
	if src.pipelineID != "" {
		var err error
		if call.Binding, err = s.alertWatch.Bindings.Binding(ctx, src.pipelineID); err != nil {
			return nil, fmt.Errorf("reading the source's settings: %w", err)
		}
		if call.Binding != nil {
			r.settings = call.Binding.ConfigHash
		}
	}
	result, _, err := s.alertWatch.Reader.ExecuteTool(ctx, call)
	return result, err
}

// readInto reads what is wrong on one source, by its rules if rules is set.
func (s *Service) readInto(ctx context.Context, r *dueRead, read any, rules bool) error {
	ctx, cancel := context.WithTimeout(ctx, alertWatchTimeout)
	defer cancel()
	result, err := s.readAlerts(ctx, r, rules)
	if err != nil {
		return err
	}
	if result == nil || json.Unmarshal(result.Output, read) != nil {
		return errors.New("the read did not return a list")
	}
	switch read := read.(type) {
	case *watchedAlerts:
		if read.Alerts == nil {
			return errors.New("the read did not say what fires")
		}
		// It also says so when it only shortened a text, with every alert there
		if read.Total > 0 && read.Total == len(read.Alerts) {
			read.Truncated = false
		}
	case *unhealthyThings:
		if read.Unhealthy == nil {
			return errors.New("the read did not say what is unhealthy")
		}
	}
	return nil
}

// heardSource delivers what changed on a source since its last read to the tasks that listen.
func (s *Service) heardSource(ctx context.Context, r *dueRead, now time.Time) error {
	provider, src, listeners, st, read := r.provider, r.src, r.listeners, r.state, r.alerts
	if r.err != nil {
		return s.watchFailed(ctx, provider, src.name, st, r.err, now)
	}

	firing := map[string]*AlertEvent{}
	for _, a := range read.Alerts {
		if !a.fires() {
			continue
		}
		ev := watchEvent(provider, src.name, a, now)
		firing[ev.Fingerprint] = ev
	}
	before, err := s.store.watchedAlerts(ctx, src.name)
	if err != nil {
		return err
	}
	var started, resolved, forgotten []*AlertEvent
	for fp, ev := range firing {
		if _, ok := before[fp]; !ok {
			started = append(started, ev)
		}
	}
	// A read cut short says nothing about the alerts past its limit.
	if !read.Truncated {
		for fp, ev := range before {
			if _, ok := firing[fp]; ok || r.still[fp] {
				continue
			}
			if r.unsure {
				forgotten = append(forgotten, ev)
			} else {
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
	return s.store.saveWatched(ctx, src.name, started, slices.Concat(resolved, forgotten), now)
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

// waitAfter is how long a source is left alone after so many failed reads in a row.
func waitAfter(failures int) time.Duration {
	return min(alertWatchInterval<<min(failures, 4), alertWatchMaxBackoff)
}

func watchError(cause error) string {
	return truncate(llm.RedactSecrets(sanitizeLine(cause.Error())), 500)
}

// watchFailed records a failed read and spaces out the next one. The first failure in a row goes into the action log; the rest only into the record.
func (s *Service) watchFailed(ctx context.Context, provider, source string, st watchState, cause error, now time.Time) error {
	failures := st.failures + 1
	msg := watchError(cause)
	if _, err := s.store.db.Exec(ctx, `
		UPDATE task_alert_watches SET failures = $2, last_error = $3, next_poll_at = $4 WHERE source = $1`,
		source, failures, msg, now.Add(waitAfter(failures))); err != nil {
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
