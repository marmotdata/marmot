package redshift

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Redshift and report failed loads as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerLoadFailed  = "load_failed"
	conditionLoadError = "load_error"

	defaultPollSeconds = 300
	// redshiftTime is how Redshift writes a timestamp, which the watch passes back as where the next read starts.
	redshiftTime = "2006-01-02 15:04:05.000000"
	// maxFired bounds how many reported loads the watch remembers.
	maxFired = 1024
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerLoadFailed,
		Version: 1,
		Title:   "Load failed",
		Description: "Fires once per COPY that recorded errors loading a table in the watched database, read from STL_LOAD_ERRORS on a provisioned cluster and SYS_LOAD_ERROR_DETAIL on Serverless from when the watch starts. " +
			"The first error's reason travels only as untrusted detail.",
		Targets:    []pluginsdk.TargetKind{kindTable},
		Conditions: []string{conditionLoadError},
		Params: []pluginsdk.ToolParam{
			{Name: "database", Description: "Database whose loads to watch", Type: pluginsdk.ParamString, Required: true, MaxLength: 127, Pattern: identChars},
			{Name: "tables", Description: "Tables to watch, as schema.table. Defaults to every table in the database", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255, Pattern: identChars + `\.` + identChars},
			{Name: "poll_seconds", Description: "How often to read the load error log. Defaults to 300", Type: pluginsdk.ParamInt, Min: 60, Max: 3600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Redshift will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerLoadFailed {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	cl, err := s.clients(ctx, config)
	if err != nil {
		return err
	}
	w, err := newLoadWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	w.config = config
	w.run = s.runner(cl.data, config.target())
	w.run.name = statementName + " trigger " + triggerLoadFailed
	return w.loop(ctx)
}

type tableName struct{ schema, table string }

// loadWatch polls the load error log for one load_failed trigger.
type loadWatch struct {
	config   *Config
	run      *runner
	emit     func(pluginsdk.TriggerEvent) error
	database string
	tables   []tableName
	poll     time.Duration
	// since is the newest error time read so far, in Redshift's format; the next read starts after it.
	since string
	// fired holds the loads already reported, so errors a load is still writing are not reported again.
	fired []int64
}

func newLoadWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*loadWatch, error) {
	req := pluginsdk.ToolRequest{Params: params}
	database := req.StringParam("database")
	if database == "" {
		return nil, status.Error(codes.InvalidArgument, "database: name the database to watch")
	}
	w := &loadWatch{emit: emit, database: database, since: now().UTC().Format(redshiftTime)}
	tables, _ := params["tables"].([]string)
	for _, t := range tables {
		schema, table, ok := strings.Cut(t, ".")
		if !ok {
			return nil, status.Errorf(codes.InvalidArgument, "tables: %q is not schema.table", t)
		}
		w.tables = append(w.tables, tableName{schema, table})
	}
	pollSeconds, ok := req.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	w.poll = time.Duration(pollSeconds) * time.Second
	return w, nil
}

func (w *loadWatch) loop(ctx context.Context) error {
	if err := w.pollOnce(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := w.pollOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A statement Redshift refuses, such as one the user may not run, ends the watch; anything else is retried at the next poll.
			if errors.Is(err, errStatement) {
				return status.Error(codes.FailedPrecondition, err.Error())
			}
			log.Warn().Err(err).Msg("Redshift poll failed; trying again at the next poll")
		}
	}
}

const sqlTableNames = `/* marmot:table_names */ SELECT c.oid, n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind = 'r' AND `

// names looks up tables by oid, or the oids of the named tables, in a statement of its own, since Redshift refuses to join the leader node's catalog with the load error log.
func (w *loadWatch) names(ctx context.Context, where string) (map[int64]tableName, error) {
	res, err := w.run.query(ctx, w.database, sqlTableNames+where+" ORDER BY c.oid", nil, 0)
	if err != nil {
		return nil, err
	}
	out := map[int64]tableName{}
	for _, r := range res.rows {
		r := row(r)
		out[r.int(0)] = tableName{r.str(1), r.str(2)}
	}
	return out, nil
}

func (w *loadWatch) pollOnce(ctx context.Context) error {
	var ids []int64
	var known map[int64]tableName
	if len(w.tables) > 0 {
		conds := make([]string, len(w.tables))
		for i, t := range w.tables {
			// Names were checked against identChars, so they hold no quote.
			conds[i] = fmt.Sprintf("(n.nspname = '%s' AND c.relname = '%s')", t.schema, t.table)
		}
		var err error
		if known, err = w.names(ctx, "("+strings.Join(conds, " OR ")+")"); err != nil {
			return fmt.Errorf("looking up the watched tables: %w", err)
		}
		if len(known) == 0 {
			return status.Errorf(codes.NotFound, "none of the watched tables exists in database %s", w.database)
		}
		for id := range known {
			ids = append(ids, id)
		}
		slices.Sort(ids)
	}
	errs, err := loadErrors(ctx, w.run, w.config, w.database, ids, w.since, 0)
	if err != nil {
		return fmt.Errorf("reading the load error log: %w", err)
	}
	if len(errs) == 0 {
		return nil
	}
	// The log is read newest first; events go out oldest first, one per load.
	slices.Reverse(errs)
	type load struct {
		first loadError
		count int64
	}
	var order []int64
	loads := map[int64]*load{}
	for _, le := range errs {
		if le.startTime > w.since {
			w.since = le.startTime
		}
		if slices.Contains(w.fired, le.queryID) {
			continue
		}
		if l := loads[le.queryID]; l != nil {
			l.count++
			continue
		}
		loads[le.queryID] = &load{first: le, count: 1}
		order = append(order, le.queryID)
	}
	if known == nil && len(order) > 0 {
		var missing []string
		for _, q := range order {
			missing = append(missing, strconv.FormatInt(loads[q].first.tableID, 10))
		}
		if known, err = w.names(ctx, "c.oid IN ("+strings.Join(missing, ", ")+")"); err != nil {
			return fmt.Errorf("naming the tables that failed to load: %w", err)
		}
	}
	for _, q := range order {
		l := loads[q]
		name, ok := known[l.first.tableID]
		if !ok {
			// A table dropped since the load, or one in another database of a cluster-wide log.
			continue
		}
		ev := pluginsdk.TriggerEvent{
			Trigger: triggerLoadFailed,
			Target:  pluginsdk.TriggerTarget{Kind: kindTable, Namespace: w.database + "." + name.schema, Name: name.table},
			Facts: map[string]any{
				"condition":   conditionLoadError,
				"database":    w.database,
				"schema":      name.schema,
				"table":       name.table,
				"query_id":    l.first.queryID,
				"error_count": l.count,
				"error_code":  l.first.code,
			},
			ObservedAt:  w.observed(l.first.startTime),
			Fingerprint: pluginsdk.TriggerFingerprint(triggerLoadFailed, w.database, strconv.FormatInt(q, 10)),
			Detail:      oneLine(l.first.reason),
		}
		if f := oneLine(l.first.file); f != "" {
			ev.Facts["file"] = capText(f, pluginsdk.MaxTriggerFactLength)
		}
		if err := w.emit(ev); err != nil {
			return err
		}
		w.fired = append(w.fired, q)
		if len(w.fired) > maxFired {
			w.fired = w.fired[len(w.fired)-maxFired:]
		}
	}
	return nil
}

func (w *loadWatch) observed(at string) time.Time {
	if t, err := time.Parse(redshiftTime, at); err == nil {
		return t
	}
	if t, err := time.Parse("2006-01-02 15:04:05", at); err == nil {
		return t
	}
	return time.Now().UTC()
}
