package lambda

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Triggers poll Lambda and report functions that fail, as typed events. They only ever read. Which triggers run, and their parameters, comes from the runner's own local policy, never from Marmot.

const (
	triggerStateFailed  = "function_state_failed"
	conditionState      = "state_failed"
	conditionLastUpdate = "update_failed"

	defaultIntervalSeconds = 60
	minIntervalSeconds     = 10
	maxIntervalSeconds     = 3600
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:        triggerStateFailed,
			Version:     1,
			Title:       "Function failed",
			Description: "Polls the watched Lambda functions and fires once when a function's state becomes Failed, which stops it being invoked, or its last update fails, including a function already failed when the watch starts. Each condition clears when it no longer holds, and can fire again after that.",
			Targets:     []pluginsdk.TargetKind{kindFunction},
			Conditions:  []string{conditionState, conditionLastUpdate},
			Params: []pluginsdk.ToolParam{
				{Name: "functions", Description: "Names of the functions to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 64, Pattern: functionNamePattern},
				{Name: "interval_seconds", Description: "Seconds between polls. Defaults to 60", Type: pluginsdk.ParamInt, Min: minIntervalSeconds, Max: maxIntervalSeconds},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch polls Lambda until ctx ends, emitting an event for each new failure.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerStateFailed {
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
			log.Warn().Err(err).Msg("Polling Lambda functions failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type watch struct {
	c         lambdaAPI
	functions []string
	// active holds the fingerprints already reported that still hold, so each condition is reported once.
	active map[string]bool
}

func newWatch(c lambdaAPI, params map[string]any) *watch {
	w := &watch{c: c, active: map[string]bool{}}
	if v, ok := params["functions"].([]string); ok {
		w.functions = v
	}
	return w
}

// poll reads every watched function once and emits the conditions that newly hold. ListFunctions leaves the state fields out, so each function is read on its own. A function that cannot be read keeps its conditions, so a blip in Lambda neither fires nor clears them, and does not stop the others being watched.
func (w *watch) poll(ctx context.Context, now time.Time, emit func(pluginsdk.TriggerEvent) error) error {
	var failed error
	for _, name := range w.functions {
		cfg, err := w.c.GetFunctionConfiguration(ctx, &lambda.GetFunctionConfigurationInput{FunctionName: aws.String(name)})
		if err != nil {
			failed = fmt.Errorf("reading function %s: %w", name, err)
			continue
		}
		arn := aws.ToString(cfg.FunctionArn)
		for _, c := range []struct {
			condition string
			holds     bool
			code      string
			reason    string
		}{
			{conditionState, cfg.State == types.StateFailed, string(cfg.StateReasonCode), aws.ToString(cfg.StateReason)},
			{conditionLastUpdate, cfg.LastUpdateStatus == types.LastUpdateStatusFailed, string(cfg.LastUpdateStatusReasonCode), aws.ToString(cfg.LastUpdateStatusReason)},
		} {
			fp := pluginsdk.TriggerFingerprint(triggerStateFailed, c.condition, arn)
			if !c.holds {
				delete(w.active, fp)
				continue
			}
			if w.active[fp] {
				continue
			}
			facts := map[string]any{"condition": c.condition, "state": string(cfg.State), "function_arn": arn}
			if cfg.LastUpdateStatus != "" {
				facts["last_update_status"] = string(cfg.LastUpdateStatus)
			}
			if c.code != "" {
				facts["reason_code"] = c.code
			}
			ev := pluginsdk.TriggerEvent{
				Trigger:     triggerStateFailed,
				Target:      pluginsdk.TriggerTarget{Kind: kindFunction, Name: name},
				Facts:       facts,
				ObservedAt:  now,
				Fingerprint: fp,
				Detail:      c.reason,
			}
			if err := emit(ev); err != nil {
				return fmt.Errorf("emitting an event for function %s: %w", name, err)
			}
			w.active[fp] = true
		}
	}
	return failed
}
