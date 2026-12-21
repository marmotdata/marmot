package snowflake

import (
	"context"
	"fmt"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The trigger watches the task runs of the databases it is given and reports the ones that fail. It only reads. Which databases it watches, and every parameter it takes, comes from the runner's own local policy: Marmot never sends a trigger or its parameters to the plugin, it only receives the events.

const triggerTaskFailed = "task_failed"

const (
	defaultTaskPollSeconds = 60
	minTaskPollSeconds     = 30
	maxTaskPollSeconds     = 3600
	// taskWindow is how far back a poll looks for runs scheduled before it, so a long run that fails is still reported; a run that takes longer than this before failing is not.
	taskWindow = 24 * time.Hour
	// maxTaskRunsPerPoll is the RESULT_LIMIT of one poll of one database; TASK_HISTORY takes at most 10,000.
	maxTaskRunsPerPoll = 10000
)

// taskConditions maps each TASK_HISTORY state the trigger reports to the condition its event carries.
var taskConditions = map[string]string{
	"FAILED":                    "failed",
	"FAILED_AND_AUTO_SUSPENDED": "auto_suspended",
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerTaskFailed,
		Version: 1,
		Title:   "Task failed",
		Description: "Fires once for each task run in a watched database that fails, or fails often enough that Snowflake suspends the task, from when the watch starts. It polls INFORMATION_SCHEMA.TASK_HISTORY, which needs the MONITOR EXECUTION privilege or ownership of the tasks. " +
			"The error message travels only as untrusted detail.",
		Targets:    []pluginsdk.TargetKind{targetTask},
		Conditions: []string{"auto_suspended", "failed"},
		Params: []pluginsdk.ToolParam{
			{Name: "databases", Description: "Databases whose tasks to watch, by name as Snowflake stores it. Each must be within the pipeline's databases", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 255, Pattern: identifierPattern},
			{Name: "poll_seconds", Description: "Seconds between polls, from 30 to 3600. Defaults to 60", Type: pluginsdk.ParamInt, Min: minTaskPollSeconds, Max: maxTaskPollSeconds},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch polls for failed task runs in the watched databases until ctx ends. A bad config or a failed first poll fails here, before any event, so a runner learns of it when it starts.
func (s *Source) Watch(ctx context.Context, raw pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerTaskFailed {
		return status.Errorf(codes.InvalidArgument, "trigger %q is not in the plugin's manifest", trigger)
	}
	config, err := loadConfig(raw)
	if err != nil {
		return err
	}
	databases, _ := params["databases"].([]string)
	if len(databases) == 0 {
		return status.Error(codes.InvalidArgument, "databases names no database to watch")
	}
	for _, db := range databases {
		if !config.wantDatabase(db) {
			return status.Errorf(codes.InvalidArgument, "database %s %v", db, ErrOutOfScope)
		}
	}
	interval := time.Duration(defaultTaskPollSeconds) * time.Second
	if n, ok := params["poll_seconds"].(int64); ok && n > 0 {
		interval = time.Duration(n) * time.Second
	}
	c, err := s.newClient(ctx, config)
	if err != nil {
		return err
	}
	w := &taskWatch{
		account:   strings.ToLower(config.Account),
		databases: databases,
		client:    c,
		emit:      emit,
		seen:      map[string]time.Time{},
		now:       time.Now,
	}
	if s.now != nil {
		w.now = s.now
	}
	return w.run(ctx, interval)
}

// taskWatch is one task_failed watch.
type taskWatch struct {
	account   string
	databases []string
	client    *client
	emit      func(pluginsdk.TriggerEvent) error
	// started is when the watch began: a run that completed before it is not reported, so the watch reports what fails from when it starts rather than the account's history.
	started time.Time
	// seen maps each run already reported or passed over to its scheduled time, so a run is looked at once and the map forgets runs older than the window.
	seen map[string]time.Time
	now  func() time.Time
}

func (w *taskWatch) run(ctx context.Context, interval time.Duration) error {
	w.started = w.now()
	if err := w.poll(ctx); err != nil {
		return err
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
}

// taskFailuresSQL reads one database's failed task runs over the window. TASK_HISTORY keeps seven days of runs with no lag, unlike ACCOUNT_USAGE.TASK_HISTORY.
func taskFailuresSQL(db string) string {
	return fmt.Sprintf("/* marmot:task_failures */ SELECT DATABASE_NAME, SCHEMA_NAME, NAME, STATE, ERROR_CODE, ERROR_MESSAGE, SCHEDULED_TIME, COMPLETED_TIME, QUERY_ID FROM TABLE(%s.INFORMATION_SCHEMA.TASK_HISTORY(SCHEDULED_TIME_RANGE_START => DATEADD('hour', -%d, CURRENT_TIMESTAMP()), RESULT_LIMIT => %d, ERROR_ONLY => TRUE)) WHERE DATABASE_NAME = ? AND STATE IN ('FAILED', 'FAILED_AND_AUTO_SUSPENDED') ORDER BY COMPLETED_TIME",
		quote(db), int(taskWindow/time.Hour), maxTaskRunsPerPoll)
}

// poll reads each watched database's failed runs within the window and emits one event for each run not seen before that completed after the watch started.
func (w *taskWatch) poll(ctx context.Context) error {
	floor := w.now().Add(-taskWindow)
	for key, scheduled := range w.seen {
		if scheduled.Before(floor) {
			delete(w.seen, key)
		}
	}
	for _, db := range w.databases {
		res, err := w.client.exec(ctx, statement{SQL: taskFailuresSQL(db), Bindings: []binding{text(db)}})
		if err != nil {
			return fmt.Errorf("reading the task history of %s: %w", db, err)
		}
		if err := res.each(func(r row) error { return w.report(r) }); err != nil {
			return err
		}
	}
	return nil
}

func (w *taskWatch) report(r row) error {
	condition, ok := taskConditions[strings.ToUpper(r.str("STATE"))]
	if !ok {
		return nil
	}
	db, schema, name := r.str("DATABASE_NAME"), r.str("SCHEMA_NAME"), r.str("NAME")
	scheduled, _ := rowTime(r, "SCHEDULED_TIME")
	completed, hasCompleted := rowTime(r, "COMPLETED_TIME")
	queryID := r.str("QUERY_ID")
	key := strings.Join([]string{db, schema, name, scheduled.UTC().Format(time.RFC3339Nano), queryID}, "\x00")
	if _, done := w.seen[key]; done {
		return nil
	}
	w.seen[key] = scheduled
	if hasCompleted && completed.Before(w.started) {
		return nil
	}
	observed := w.now().UTC()
	if hasCompleted {
		observed = completed.UTC()
	}
	facts := map[string]any{
		"condition": condition,
		"database":  db,
		"schema":    schema,
		"task":      name,
	}
	if code := r.str("ERROR_CODE"); code != "" {
		facts["error_code"] = code
	}
	if queryID != "" {
		facts["query_id"] = queryID
	}
	if !scheduled.IsZero() {
		facts["scheduled_time"] = scheduled.UTC().Format(time.RFC3339)
	}
	return w.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: targetTask, Namespace: w.account, Name: db + "." + schema + "." + name},
		Facts:       facts,
		ObservedAt:  observed,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerTaskFailed, w.account, db, schema, name, scheduled.UTC().Format(time.RFC3339Nano), queryID),
		Detail:      r.str("ERROR_MESSAGE"),
	})
}

// rowTime reads a timestamp column and whether it held one.
func rowTime(r row, name string) (time.Time, bool) {
	p := r.ptr(name)
	if p == nil {
		return time.Time{}, false
	}
	return timestamp(*p)
}
