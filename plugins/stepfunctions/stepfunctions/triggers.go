package stepfunctions

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	sfntypes "github.com/aws/aws-sdk-go-v2/service/sfn/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Step Functions and report executions that end badly as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerExecutionFailed = "execution_failed"

	conditionFailed   = "failed"
	conditionTimedOut = "timed_out"
	conditionAborted  = "aborted"

	defaultIntervalMinutes = 5
	maxIntervalMinutes     = 60
	// pollPageSize is how many recent executions of each status one poll reads per state machine.
	pollPageSize = 25
	// seenFor is how long a reported execution is remembered, well beyond the window a poll looks back over.
	seenFor = 24 * time.Hour
)

var failingConditions = []string{conditionFailed, conditionTimedOut, conditionAborted}

var conditionStatus = map[string]sfntypes.ExecutionStatus{
	conditionFailed:   sfntypes.ExecutionStatusFailed,
	conditionTimedOut: sfntypes.ExecutionStatusTimedOut,
	conditionAborted:  sfntypes.ExecutionStatusAborted,
}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerExecutionFailed,
			Version:     1,
			Title:       "Execution failed",
			Description: "Polls Step Functions and fires once for each execution of a watched state machine that fails, times out or is aborted after the watch starts. A redriven execution that ends badly again fires again.",
			Targets:     []pluginsdk.TargetKind{kindStateMachine},
			Conditions:  failingConditions,
			Params: []pluginsdk.ToolParam{
				{Name: "state_machines", Description: "State machines to watch, by name or ARN. Defaults to every state machine in the region", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 256},
				{Name: "conditions", Description: "Conditions to report. Defaults to all three", Type: pluginsdk.ParamEnumList, MaxItems: len(failingConditions), Enum: failingConditions},
				{Name: "interval_minutes", Description: "Minutes between polls. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxIntervalMinutes},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Step Functions until ctx ends, emitting an event for each execution that newly ends badly.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerExecutionFailed {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	_, c, err := s.clientsFor(ctx, rawConfig)
	if err != nil {
		return err
	}
	interval := time.Duration(defaultIntervalMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok {
		interval = time.Duration(n) * time.Minute
	}
	w := newWatch(c, params, time.Now())

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A failed poll is retried at the next tick, so a blip in the AWS API does not end the watch.
			log.Warn().Err(err).Msg("Polling Step Functions failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c          *clients
	machines   []string
	conditions []string
	// since is when the watch started: executions that stopped earlier are history, not news.
	since time.Time
	// seen holds the fingerprints already reported, with when the execution stopped, so each is reported once.
	seen map[string]time.Time
}

func newWatch(c *clients, params map[string]any, since time.Time) *watch {
	w := &watch{c: c, conditions: failingConditions, since: since, seen: map[string]time.Time{}}
	if v, ok := params["state_machines"].([]string); ok {
		w.machines = v
	}
	if v, ok := params["conditions"].([]string); ok && len(v) > 0 {
		w.conditions = v
	}
	return w
}

func (w *watch) watched(item sfntypes.StateMachineListItem) bool {
	if len(w.machines) == 0 {
		return true
	}
	return slices.Contains(w.machines, aws.ToString(item.Name)) || slices.Contains(w.machines, aws.ToString(item.StateMachineArn))
}

// poll reads the recent bad executions of every watched state machine once and emits the new ones.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	var machines []sfntypes.StateMachineListItem
	var token *string
	for {
		out, err := w.c.sfn.ListStateMachines(ctx, &sfn.ListStateMachinesInput{NextToken: token})
		if err != nil {
			return fmt.Errorf("listing state machines: %w", err)
		}
		for _, m := range out.StateMachines {
			if w.watched(m) {
				machines = append(machines, m)
			}
		}
		if token = out.NextToken; token == nil {
			break
		}
	}
	for _, m := range machines {
		for _, condition := range w.conditions {
			out, err := w.c.sfn.ListExecutions(ctx, &sfn.ListExecutionsInput{StateMachineArn: m.StateMachineArn, StatusFilter: conditionStatus[condition], MaxResults: pollPageSize})
			if err != nil {
				return fmt.Errorf("listing the executions of %s: %w", aws.ToString(m.Name), err)
			}
			for _, e := range out.Executions {
				if e.StopDate == nil || e.StopDate.Before(w.since) {
					continue
				}
				fp := pluginsdk.TriggerFingerprint(triggerExecutionFailed, condition, aws.ToString(e.ExecutionArn), fmt.Sprint(aws.ToInt32(e.RedriveCount)))
				if _, done := w.seen[fp]; done {
					continue
				}
				ev, err := w.event(ctx, m, e, condition, fp, now)
				if err != nil {
					return err
				}
				if err := emit(ev); err != nil {
					return fmt.Errorf("emitting an event for execution %s: %w", aws.ToString(e.ExecutionArn), err)
				}
				w.seen[fp] = *e.StopDate
			}
		}
	}
	for fp, stopped := range w.seen {
		if now.Sub(stopped) > seenFor {
			delete(w.seen, fp)
		}
	}
	return nil
}

// event describes one bad execution, reading its error and cause as untrusted detail.
func (w *watch) event(ctx context.Context, m sfntypes.StateMachineListItem, e sfntypes.ExecutionListItem, condition, fp string, now time.Time) (pluginsdk.TriggerEvent, error) {
	ex, err := describeExecution(ctx, w.c, aws.ToString(e.ExecutionArn))
	if err != nil {
		return pluginsdk.TriggerEvent{}, err
	}
	facts := map[string]any{
		"condition":         condition,
		"execution_arn":     capText(aws.ToString(e.ExecutionArn), pluginsdk.MaxTriggerFactLength),
		"execution_name":    capText(aws.ToString(e.Name), pluginsdk.MaxTriggerFactLength),
		"state_machine_arn": capText(aws.ToString(m.StateMachineArn), pluginsdk.MaxTriggerFactLength),
		"status":            string(e.Status),
		"start_date":        formatTime(e.StartDate),
		"stop_date":         formatTime(e.StopDate),
		"redrive_count":     int64(aws.ToInt32(e.RedriveCount)),
	}
	detail := ""
	if errName := aws.ToString(ex.Error); errName != "" {
		facts["error"] = capText(errName, pluginsdk.MaxTriggerFactLength)
		detail = errName
	}
	if cause := aws.ToString(ex.Cause); cause != "" {
		if detail != "" {
			detail += ": "
		}
		detail += cause
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerExecutionFailed,
		Target:      pluginsdk.TriggerTarget{Kind: kindStateMachine, Name: aws.ToString(m.Name)},
		Facts:       facts,
		ObservedAt:  now,
		Fingerprint: fp,
		Detail:      capText(detail, pluginsdk.MaxTriggerDetail-4),
	}, nil
}
