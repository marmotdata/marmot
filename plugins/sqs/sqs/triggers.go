package sqs

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll SQS and report dead letter queues that start holding messages, as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerDLQNotEmpty = "dlq_not_empty"
	conditionNotEmpty  = "not_empty"

	defaultIntervalSeconds = 60
	minIntervalSeconds     = 10
	maxIntervalSeconds     = 3600
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerDLQNotEmpty,
			Version:     1,
			Title:       "Dead letter queue not empty",
			Description: "Polls the approximate message count of the watched SQS queues and fires once when a queue goes from empty to holding messages, including a queue that already holds messages when the watch starts. It clears when the queue is empty again, and can fire again after that.",
			Targets:     []pluginsdk.TargetKind{kindQueue},
			Conditions:  []string{conditionNotEmpty},
			Params: []pluginsdk.ToolParam{
				{Name: "queues", Description: "Names of the dead letter queues to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: maxQueueName, Pattern: queueNamePattern},
				{Name: "interval_seconds", Description: "Seconds between polls. Defaults to 60", Type: pluginsdk.ParamInt, Min: minIntervalSeconds, Max: maxIntervalSeconds},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls SQS until ctx ends, emitting an event each time a watched queue starts holding messages.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerDLQNotEmpty {
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := s.clientFor(ctx, config)
	if err != nil {
		return err
	}
	w := newWatch(c, params)
	interval := time.Duration(defaultIntervalSeconds) * time.Second
	if n, ok := params["interval_seconds"].(int64); ok {
		interval = time.Duration(n) * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.poll(ctx, time.Now(), emit); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			log.Warn().Err(err).Msg("Polling SQS queues failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c      sqsAPI
	queues []string
	// active holds the queues already reported that still hold messages, so each transition is reported once.
	active map[string]bool
}

func newWatch(c sqsAPI, params map[string]any) *watch {
	w := &watch{c: c, active: map[string]bool{}}
	if v, ok := params["queues"].([]string); ok {
		w.queues = v
	}
	return w
}

// poll reads every watched queue once and emits the ones that newly hold messages. A queue that cannot be read keeps its last state, so a blip in SQS neither fires nor clears it, and does not stop the others being watched.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	var failed error
	for _, name := range w.queues {
		u, err := w.c.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(name)})
		if err != nil {
			failed = fmt.Errorf("finding queue %s: %w", name, err)
			continue
		}
		out, err := w.c.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{QueueUrl: u.QueueUrl, AttributeNames: []types.QueueAttributeName{
			types.QueueAttributeNameQueueArn, types.QueueAttributeNameApproximateNumberOfMessages,
		}})
		if err != nil {
			failed = fmt.Errorf("reading the attributes of queue %s: %w", name, err)
			continue
		}
		messages := atoi(out.Attributes[string(types.QueueAttributeNameApproximateNumberOfMessages)])
		if messages == 0 {
			delete(w.active, name)
			continue
		}
		if w.active[name] {
			continue
		}
		arn := out.Attributes[string(types.QueueAttributeNameQueueArn)]
		ev := pluginsdk.TriggerEvent{
			Trigger:     triggerDLQNotEmpty,
			Target:      pluginsdk.TriggerTarget{Kind: kindQueue, Name: name},
			Facts:       map[string]any{"condition": conditionNotEmpty, "messages": messages, "queue_arn": arn},
			ObservedAt:  now,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerDLQNotEmpty, arn),
		}
		if err := emit(ev); err != nil {
			return fmt.Errorf("emitting an event for queue %s: %w", name, err)
		}
		w.active[name] = true
	}
	return failed
}
