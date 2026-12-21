package glue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/glue"
	"github.com/aws/aws-sdk-go-v2/service/glue/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers poll Glue and report job runs and crawls that fail as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerJobRunFailed  = "job_run_failed"
	triggerCrawlerFailed = "crawler_failed"

	conditionFailed  = "failed"
	conditionTimeout = "timeout"
	conditionError   = "error"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	// pollOverlap is how far back each poll reaches past the previous one, so a run Glue records late, or a clock a little behind, is not missed.
	pollOverlap = 10 * time.Minute
	// runsPerPoll is how many of a job's newest runs one poll reads.
	runsPerPoll = 200
	// crawlsPerPoll is how many of a crawler's newest failed crawls one poll reads.
	crawlsPerPoll = 50
)

var jobConditions = []string{conditionFailed, conditionTimeout, conditionError}

var conditionState = map[types.JobRunState]string{
	types.JobRunStateFailed:  conditionFailed,
	types.JobRunStateTimeout: conditionTimeout,
	types.JobRunStateError:   conditionError,
}

// watchedName is the shape of a job or crawler name a trigger can watch: printable ASCII without spaces, because the name becomes the event's target.
const watchedName = `[!-~]{1,253}`

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	interval := pluginsdk.ToolParam{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 60. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes}
	return []pluginsdk.TriggerSpec{
		{
			Name: triggerJobRunFailed, Version: 1,
			Title:       "Job run failed",
			Description: "Polls the runs of the watched Glue jobs and fires once for each run that ends failed, timed out or in error after the watch starts. A retry is its own run and fires on its own. The error message Glue recorded is the event's detail.",
			Targets:     []pluginsdk.TargetKind{kindJobRun},
			Conditions:  jobConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "jobs", Description: "Names of the Glue jobs to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 253, Pattern: watchedName},
				{Name: "conditions", Description: "Which endings to report. Defaults to all three", Type: pluginsdk.ParamEnumList, MaxItems: len(jobConditions), Enum: jobConditions},
				interval,
			},
		},
		{
			Name: triggerCrawlerFailed, Version: 1,
			Title:       "Crawler failed",
			Description: "Polls the crawl history of the watched Glue crawlers and fires once for each crawl that fails after the watch starts. The error message Glue recorded is the event's detail.",
			Targets:     []pluginsdk.TargetKind{kindCrawler},
			Conditions:  []string{conditionFailed},
			Params: []pluginsdk.ToolParam{
				{Name: "crawlers", Description: "Names of the Glue crawlers to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 253, Pattern: watchedName},
				interval,
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Glue until ctx ends, emitting an event for each job run or crawl that newly fails.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	var listKey string
	switch trigger {
	case triggerJobRunFailed:
		listKey = "jobs"
	case triggerCrawlerFailed:
		listKey = "crawlers"
	default:
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	names, _ := params[listKey].([]string)
	if len(names) == 0 {
		return status.Error(codes.InvalidArgument, trigger+" needs at least one name in "+listKey)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	c, err := newClient(ctx, config)
	if err != nil {
		return err
	}
	conditions := jobConditions
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		conditions = v
	}
	interval := time.Duration(defaultIntervalMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		interval = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		interval = s.watchInterval
	}
	w := newWatch(c, trigger, names, conditions, time.Now())

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c          *glue.Client
	trigger    string
	names      []string
	conditions []string
	// since is when the watch started: runs and crawls that ended earlier are history, not news.
	since time.Time
	// last is when the previous poll ran.
	last time.Time
	// seen holds what was already reported, with when it ended, so a run two overlapping polls both read fires once.
	seen map[string]time.Time
}

func newWatch(c *glue.Client, trigger string, names, conditions []string, now time.Time) *watch {
	return &watch{c: c, trigger: trigger, names: names, conditions: conditions, since: now, seen: map[string]time.Time{}}
}

// poll reads each watched job or crawler once. One that cannot be read is logged and tried again at the next poll, except when AWS refuses the identity, which polling again will not fix.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	from := w.since
	if !w.last.IsZero() && w.last.Add(-pollOverlap).After(from) {
		from = w.last.Add(-pollOverlap)
	}
	for _, name := range w.names {
		var err error
		if w.trigger == triggerJobRunFailed {
			err = w.pollJob(ctx, name, from, now, emit)
		} else {
			err = w.pollCrawler(ctx, name, from, now, emit)
		}
		if err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("trigger", w.trigger).Str("name", name).Msg("Polling Glue failed; trying again at the next poll")
		}
	}
	w.last = now
	// A later poll ignores anything that ended before this poll's window began, so what ended earlier cannot be reported again.
	for key, ended := range w.seen {
		if ended.Before(from) {
			delete(w.seen, key)
		}
	}
	return nil
}

// errEmit wraps a failure to hand an event to the host, which ends the watch.
var errEmit = errors.New("emitting an event")

func fatal(err error) bool {
	if errors.Is(err, errEmit) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "AccessDeniedException", "AccessDenied", "UnrecognizedClientException", "InvalidSignatureException", "ExpiredTokenException":
			return true
		}
	}
	return false
}

func (w *watch) pollJob(ctx context.Context, job string, from, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	out, err := w.c.GetJobRuns(ctx, &glue.GetJobRunsInput{JobName: aws.String(job), MaxResults: aws.Int32(runsPerPoll)})
	if err != nil {
		return fmt.Errorf("reading the runs of Glue job %s: %w", job, err)
	}
	for _, r := range out.JobRuns {
		condition, failed := conditionState[r.JobRunState]
		if !failed || !slices.Contains(w.conditions, condition) || r.CompletedOn == nil {
			continue
		}
		ended := *r.CompletedOn
		if ended.Before(from) || ended.Before(w.since) {
			continue
		}
		id := aws.ToString(r.Id)
		if id == "" {
			continue
		}
		key := job + "\x00" + id
		if _, done := w.seen[key]; done {
			continue
		}
		if err := emit(jobRunEvent(job, r, condition, now)); err != nil {
			return fmt.Errorf("%w for run %s of Glue job %s: %w", errEmit, id, job, err)
		}
		w.seen[key] = ended
	}
	return nil
}

// jobRunEvent describes one failed run. The error message is untrusted text from the job's script, so it is only the detail, never a fact.
func jobRunEvent(job string, r types.JobRun, condition string, now time.Time) pluginsdk.TriggerEvent {
	id := aws.ToString(r.Id)
	facts := map[string]any{
		"condition":              condition,
		"job_name":               capFact(job),
		"run_id":                 capFact(id),
		"state":                  string(r.JobRunState),
		"attempt":                int64(r.Attempt),
		"execution_time_seconds": int64(r.ExecutionTime),
		"completed_on":           formatTime(r.CompletedOn),
	}
	if r.StartedOn != nil {
		facts["started_on"] = formatTime(r.StartedOn)
	}
	if t := aws.ToString(r.TriggerName); t != "" {
		facts["trigger_name"] = capFact(t)
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerJobRunFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindJobRun, Namespace: job, Name: id},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerJobRunFailed, job, id),
		Detail:      capText(aws.ToString(r.ErrorMessage), pluginsdk.MaxTriggerDetail),
	}
}

func (w *watch) pollCrawler(ctx context.Context, crawler string, from, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	out, err := w.c.ListCrawls(ctx, &glue.ListCrawlsInput{
		CrawlerName: aws.String(crawler),
		MaxResults:  aws.Int32(crawlsPerPoll),
		Filters: []types.CrawlsFilter{{
			FieldName: types.FieldNameState, FilterOperator: types.FilterOperatorEq, FieldValue: aws.String(string(types.CrawlerHistoryStateFailed)),
		}},
	})
	if err != nil {
		return fmt.Errorf("reading the crawls of Glue crawler %s: %w", crawler, err)
	}
	for _, cr := range out.Crawls {
		if cr.State != types.CrawlerHistoryStateFailed || cr.EndTime == nil {
			continue
		}
		ended := *cr.EndTime
		if ended.Before(from) || ended.Before(w.since) {
			continue
		}
		id := aws.ToString(cr.CrawlId)
		if id == "" {
			id = formatTime(cr.StartTime)
		}
		key := crawler + "\x00" + id
		if _, done := w.seen[key]; done {
			continue
		}
		if err := emit(crawlEvent(crawler, id, cr, now)); err != nil {
			return fmt.Errorf("%w for crawl %s of Glue crawler %s: %w", errEmit, id, crawler, err)
		}
		w.seen[key] = ended
	}
	return nil
}

// crawlEvent describes one failed crawl, with its error message as the untrusted detail.
func crawlEvent(crawler, id string, cr types.CrawlerHistory, now time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition":    conditionFailed,
		"crawler_name": capFact(crawler),
		"crawl_id":     capFact(id),
		"state":        string(cr.State),
		"end_time":     formatTime(cr.EndTime),
	}
	if cr.StartTime != nil {
		facts["start_time"] = formatTime(cr.StartTime)
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerCrawlerFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindCrawler, Name: crawler},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerCrawlerFailed, crawler, id),
		Detail:      capText(aws.ToString(cr.ErrorMessage), pluginsdk.MaxTriggerDetail),
	}
}

// capFact cuts a value to the length a fact may have, on a character boundary, and drops control characters.
func capFact(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
	return capText(s, pluginsdk.MaxTriggerFactLength)
}
