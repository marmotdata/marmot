package powerbi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The one trigger polls the refresh history of the semantic models in the workspaces the runner's policy names and reports each refresh that failed after the watch started. It only reads. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerRefreshFailed = "refresh_failed"
	conditionFailed      = "refresh_failed"
	defaultWatchMinutes  = 5
	maxWatchMinutes      = 1440
	// watchHistoryTop is how many recent refreshes of each model one poll reads.
	watchHistoryTop = 5
)

// errorCodePattern is the shape of the error codes Power BI records for a failed refresh, such as ModelRefreshFailed_CredentialsNotSpecified.
var errorCodePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerRefreshFailed, Version: 1, Title: "Refresh failed",
		Description: "Fires once for each semantic model refresh, scheduled or not, that fails after the watch starts, in the workspaces named. Polls each refreshable model's recent refresh history every interval_minutes.",
		Targets:     []pluginsdk.TargetKind{kindDataset},
		Conditions:  []string{conditionFailed},
		Params: []pluginsdk.ToolParam{
			{Name: "workspaces", Description: "IDs of the workspaces whose semantic models to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 36, Pattern: uuidChars},
			{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs refresh_failed until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerRefreshFailed {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-powerbi/triggers")
	if err != nil {
		return err
	}
	workspaces, _ := params["workspaces"].([]string)
	if len(workspaces) == 0 {
		return status.Error(codes.InvalidArgument, "refresh_failed needs at least one workspace")
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	w := &refreshWatch{client: c, workspaces: workspaces, since: time.Now().UTC(), emitted: map[string]bool{}, emit: emit}
	for {
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := c.sleep(ctx, every); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		}
	}
}

type refreshWatch struct {
	client     *client
	workspaces []string
	since      time.Time
	emitted    map[string]bool
	emit       func(pluginsdk.TriggerEvent) error
}

type watchedDataset struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	IsRefreshable bool   `json:"isRefreshable"`
}

// poll reads every watched model's recent refreshes once. A model or workspace that cannot be read is logged and tried again at the next poll, except when Power BI refuses the plugin's identity, which polling again will not fix.
func (w *refreshWatch) poll(ctx context.Context) error {
	for _, ws := range w.workspaces {
		ws = strings.ToLower(ws)
		var list struct {
			Value []watchedDataset `json:"value"`
		}
		if _, err := w.client.do(ctx, http.MethodGet, "/groups/"+ws+"/datasets", nil, &list); err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("workspace", ws).Msg("Could not list semantic models; trying again at the next poll")
			continue
		}
		for _, d := range list.Value {
			if !d.IsRefreshable || !uuidPattern.MatchString(d.ID) {
				continue
			}
			if err := w.model(ctx, ws, d); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

func fatal(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (w *refreshWatch) model(ctx context.Context, ws string, d watchedDataset) error {
	id := strings.ToLower(d.ID)
	var out struct {
		Value []refresh `json:"value"`
	}
	path := fmt.Sprintf("/groups/%s/datasets/%s/refreshes?$top=%d", ws, id, watchHistoryTop)
	if _, err := w.client.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		if fatal(err) {
			return err
		}
		log.Warn().Err(err).Str("dataset", id).Msg("Could not read refresh history; trying again at the next poll")
		return nil
	}
	// Oldest first, so events leave in the order the refreshes failed.
	refreshes := slices.Clone(out.Value)
	slices.Reverse(refreshes)
	for _, r := range refreshes {
		if r.Status != refreshFailed || !uuidPattern.MatchString(r.RequestID) || w.emitted[id+"/"+strings.ToLower(r.RequestID)] {
			continue
		}
		ended, err := time.Parse(time.RFC3339Nano, r.EndTime)
		if err != nil || !ended.After(w.since) {
			continue
		}
		facts := map[string]any{
			"condition":    conditionFailed,
			"workspace_id": ws,
			"dataset_id":   id,
			"refresh_id":   strings.ToLower(r.RequestID),
			"dataset_name": capFact(d.Name),
		}
		if errorCodePattern.MatchString(r.RefreshType) {
			facts["refresh_type"] = r.RefreshType
		}
		if code := exceptionCode(r.ServiceExceptionJSON); code != "" {
			facts["error_code"] = code
		}
		ev := pluginsdk.TriggerEvent{
			Trigger:     triggerRefreshFailed,
			Target:      pluginsdk.TriggerTarget{Kind: kindDataset, Namespace: ws, Name: id},
			Facts:       facts,
			ObservedAt:  ended,
			Fingerprint: pluginsdk.TriggerFingerprint(triggerRefreshFailed, ws, id, strings.ToLower(r.RequestID)),
			Detail:      r.ServiceExceptionJSON,
		}
		if err := w.emit(ev); err != nil {
			return fmt.Errorf("emitting a refresh_failed event: %w", err)
		}
		w.emitted[id+"/"+strings.ToLower(r.RequestID)] = true
	}
	return nil
}

// exceptionCode reads the errorCode of a failed refresh's serviceExceptionJson, when it has the shape of one.
func exceptionCode(raw string) string {
	var e struct {
		ErrorCode string `json:"errorCode"`
	}
	if json.Unmarshal([]byte(raw), &e) != nil || !errorCodePattern.MatchString(e.ErrorCode) {
		return ""
	}
	return e.ErrorCode
}

// capFact cuts a name to the length a fact may have, on a character boundary, and drops control characters.
func capFact(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) <= pluginsdk.MaxTriggerFactLength {
		return s
	}
	cut := pluginsdk.MaxTriggerFactLength
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
