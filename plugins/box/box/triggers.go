package box

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Two triggers poll Box's event stream from the position the last poll reached: file_uploaded reports each file uploaded to a watched folder, and file_classified each change of a file's classification label in one. They only read. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerUploaded      = "file_uploaded"
	triggerClassified    = "file_classified"
	conditionUploaded    = "file_uploaded"
	conditionClassified  = "file_classified"
	defaultWatchMinutes  = 5
	maxWatchMinutes      = 1440
	eventPageSize        = 500
	maxEventPagesPerPoll = 20
	// maxRemembered bounds the event IDs kept to drop the duplicates Box's stream may deliver.
	maxRemembered = 10000
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	params := []pluginsdk.ToolParam{
		{Name: "folders", Description: "IDs of the folders to watch, with every folder under them", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 20, Pattern: `[0-9]{1,20}`},
		{Name: "stream", Description: "Which event stream to read: user, the events of the account Marmot signs in as, or enterprise, every event in the enterprise, which needs an admin and the Manage enterprise properties scope. Defaults to user", Type: pluginsdk.ParamEnum, Enum: []string{"user", "enterprise"}},
		{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes},
	}
	return []pluginsdk.TriggerSpec{
		{
			Name: triggerUploaded, Version: 1, Title: "File uploaded",
			Description: "Fires once for each file, or new version of a file, uploaded after the watch starts to a watched folder or any folder under it. Reads Box's event stream every interval_minutes.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Conditions:  []string{conditionUploaded},
			Params:      params,
		},
		{
			Name: triggerClassified, Version: 1, Title: "File classified",
			Description: "Fires when a file in a watched folder, or any folder under it, is given a security classification label or a different one, after the watch starts. Reads Box's event stream every interval_minutes.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Conditions:  []string{conditionClassified},
			Params:      params,
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// event is one entry of Box's event stream. The source is a file in the user stream and a short item record in the enterprise stream; both shapes are read.
type event struct {
	EventID   string       `json:"event_id"`
	EventType string       `json:"event_type"`
	CreatedAt string       `json:"created_at"`
	Source    *eventSource `json:"source"`
}

type eventSource struct {
	Type           string          `json:"type"`
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	ItemType       string          `json:"item_type"`
	ItemID         string          `json:"item_id"`
	ItemName       string          `json:"item_name"`
	PathCollection *pathCollection `json:"path_collection"`
	Parent         *folderMini     `json:"parent"`
}

// file returns the file an event is about, or nil when it is about something else.
func (s *eventSource) file() *item {
	if s == nil {
		return nil
	}
	switch {
	case s.Type == "file" && idPattern.MatchString(s.ID):
		return &item{ID: s.ID, Name: s.Name, PathCollection: s.PathCollection, Parent: s.Parent}
	case s.ItemType == "file" && idPattern.MatchString(s.ItemID):
		return &item{ID: s.ItemID, Name: s.ItemName, Parent: s.Parent}
	}
	return nil
}

// Watch runs a trigger until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerUploaded && trigger != triggerClassified {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	folders, _ := params["folders"].([]string)
	if len(folders) == 0 {
		return status.Error(codes.InvalidArgument, trigger+" needs at least one folder")
	}
	for _, f := range folders {
		if !idPattern.MatchString(f) {
			return status.Error(codes.InvalidArgument, fmt.Sprintf("%q is not a folder ID", f))
		}
	}
	stream := "all"
	if st, _ := params["stream"].(string); st == "enterprise" {
		stream = "admin_logs_streaming"
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-box/triggers")
	if err != nil {
		return err
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	w := &watch{client: c, trigger: trigger, stream: stream, folders: folders, seen: map[string]bool{}, labels: map[string]string{}, emit: emit}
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

type watch struct {
	client   *client
	trigger  string
	stream   string
	folders  []string
	position string
	// seen holds the event IDs already handled, and order the same IDs oldest first so the oldest can be forgotten.
	seen  map[string]bool
	order []string
	// labels holds the classification this watch last saw on each file, so only a change fires.
	labels map[string]string
	emit   func(pluginsdk.TriggerEvent) error
}

func fatal(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (w *watch) remember(id string) {
	w.seen[id] = true
	w.order = append(w.order, id)
	if len(w.order) > maxRemembered {
		delete(w.seen, w.order[0])
		w.order = w.order[1:]
	}
}

// wants reports whether an event type is one the trigger reads, in the user stream or the enterprise stream.
func (w *watch) wants(eventType string) bool {
	if w.trigger == triggerUploaded {
		return eventType == "ITEM_UPLOAD" || eventType == "UPLOAD"
	}
	return eventType == "METADATA_INSTANCE_CREATE" || eventType == "METADATA_INSTANCE_UPDATE"
}

func (w *watch) eventsPath() string {
	q := url.Values{"stream_type": {w.stream}, "stream_position": {w.position}, "limit": {fmt.Sprint(eventPageSize)}}
	if w.stream == "admin_logs_streaming" {
		if w.trigger == triggerUploaded {
			q.Set("event_type", "UPLOAD")
		} else {
			q.Set("event_type", "METADATA_INSTANCE_CREATE,METADATA_INSTANCE_UPDATE")
		}
	}
	return "/2.0/events?" + q.Encode()
}

// poll reads the stream from where the last poll stopped. The first poll asks only for the current position, so nothing that happened before the watch started is reported. A failed read is logged and tried again at the next poll, except when Box refuses the plugin's identity, which polling again will not fix.
func (w *watch) poll(ctx context.Context) error {
	if w.position == "" {
		w.position = "now"
	}
	for page := 0; page < maxEventPagesPerPoll; page++ {
		var out struct {
			Entries            []event         `json:"entries"`
			NextStreamPosition json.RawMessage `json:"next_stream_position"`
		}
		start := w.position == "now"
		if err := w.client.do(ctx, http.MethodGet, w.eventsPath(), nil, &out); err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Msg("Could not read Box's event stream; trying again at the next poll")
			return ctx.Err()
		}
		// Box writes the position as a number or a string.
		next := strings.Trim(string(out.NextStreamPosition), `"`)
		if next == "" || next == "null" {
			return fmt.Errorf("Box's event stream answered without a next position")
		}
		w.position = next
		if start {
			return ctx.Err()
		}
		for i := range out.Entries {
			if err := w.handle(ctx, &out.Entries[i]); err != nil {
				return err
			}
		}
		if len(out.Entries) < eventPageSize {
			break
		}
	}
	return ctx.Err()
}

// watched returns the watched folder an item lies under, or "".
func (w *watch) watched(ancestors []string) string {
	for _, f := range w.folders {
		if slices.Contains(ancestors, f) {
			return f
		}
	}
	return ""
}

func (w *watch) handle(ctx context.Context, ev *event) error {
	if ev.EventID == "" || w.seen[ev.EventID] || !w.wants(ev.EventType) {
		return nil
	}
	f := ev.Source.file()
	if f == nil {
		return nil
	}
	// A classification is read from the file itself, which also gives its folders when the event named only the parent.
	var label string
	if w.trigger == triggerClassified || (f.PathCollection == nil && w.watched(f.ancestors()) == "") {
		full, err := getItem(ctx, w.client, "file", f.ID, fileFields)
		if err != nil {
			if fatal(err) {
				return err
			}
			// A file deleted or moved out of reach since the event is skipped.
			log.Warn().Err(err).Str("file", f.ID).Msg("Could not read a file named in Box's event stream; skipping the event")
			w.remember(ev.EventID)
			return nil
		}
		f.PathCollection, f.Parent, label = full.PathCollection, full.Parent, full.classification()
		if f.Name == "" {
			f.Name = full.Name
		}
	}
	folder := w.watched(f.ancestors())
	w.remember(ev.EventID)
	if folder == "" {
		return nil
	}
	facts := map[string]any{
		"file_id":   f.ID,
		"folder_id": folder,
		"name":      capFact(f.Name),
		"url":       "https://app.box.com/file/" + f.ID,
	}
	if w.trigger == triggerClassified {
		// A metadata event for another template, or one that leaves the label as it was, is not a classification change.
		if label == "" || w.labels[f.ID] == label {
			w.labels[f.ID] = label
			return nil
		}
		w.labels[f.ID] = label
		facts["condition"] = conditionClassified
		facts["classification"] = capFact(label)
	} else {
		facts["condition"] = conditionUploaded
	}
	observed, err := time.Parse(time.RFC3339, ev.CreatedAt)
	if err != nil {
		observed = time.Now().UTC()
	}
	te := pluginsdk.TriggerEvent{
		Trigger:     w.trigger,
		Target:      pluginsdk.TriggerTarget{Kind: kindFile, Namespace: folder, Name: f.ID},
		Facts:       facts,
		ObservedAt:  observed,
		Fingerprint: pluginsdk.TriggerFingerprint(w.trigger, ev.EventID),
	}
	if err := w.emit(te); err != nil {
		return fmt.Errorf("emitting a %s event: %w", w.trigger, err)
	}
	return nil
}

// capFact cuts a value to the length a fact may have, on a character boundary, without control characters.
func capFact(s string) string {
	return capText(oneLine(s), pluginsdk.MaxTriggerFactLength)
}
