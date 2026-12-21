package monday

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch monday.com boards through their activity logs and report items created and statuses changed as typed events. They read only the log entries for those two kinds of change, never other column values or updates. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerItemCreated   = "item_created"
	triggerStatusChanged = "status_changed"
	defaultPollSeconds   = 120
	// overlap is how far back each poll reaches before the last one, so a log entry monday.com records late is still seen; entries already seen are skipped by ID.
	overlap = 5 * time.Minute
	// activityPageSize is how many log entries one page asks for.
	activityPageSize = 100
	// maxActivityPages bounds one board's pages in one poll.
	maxActivityPages = 50

	activityQuery = `query MarmotActivity($board: [ID!], $from: ISO8601DateTime, $page: Int!) { boards(ids: $board) { id activity_logs(from: $from, limit: 100, page: $page) { id event entity data created_at } } }`

	// Activity log events, as monday.com names them.
	eventCreateItem  = "create_pulse"
	eventColumnValue = "update_column_value"
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	boards := pluginsdk.ToolParam{Name: "boards", Description: "IDs of the boards to watch, the number in each board's URL", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 20, Pattern: idChars}
	poll := pluginsdk.ToolParam{Name: "poll_seconds", Description: "How often to read the boards' activity logs. Defaults to 120", Type: pluginsdk.ParamInt, Min: 30, Max: 3600}
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerItemCreated,
			Version: 1,
			Title:   "Item created",
			Description: "Fires once for each item created on a watched board after the watch starts, read from the board's activity log and de-duplicated by log entry. " +
				"The event names the board, item and group by ID; the item name travels only as untrusted detail.",
			Targets: []pluginsdk.TargetKind{kindItem},
			Params:  []pluginsdk.ToolParam{boards, poll},
		},
		{
			Name:    triggerStatusChanged,
			Version: 1,
			Title:   "Status changed",
			Description: "Fires once for each change to a status column of an item on a watched board after the watch starts, read from the board's activity log and de-duplicated by log entry. " +
				"The event carries the column ID and the labels before and after; the item name travels only as untrusted detail.",
			Targets: []pluginsdk.TargetKind{kindItem},
			Params: []pluginsdk.ToolParam{
				boards, poll,
				{Name: "to_labels", Description: "Fire only when the status changes to one of these labels. Leave empty for every change", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: maxLabelLength},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something monday.com will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerItemCreated && trigger != triggerStatusChanged {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newActivityWatch(trigger, params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-monday/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

type activityWatch struct {
	c        *client
	trigger  string
	emit     func(pluginsdk.TriggerEvent) error
	now      func() time.Time
	boards   []string
	toLabels []string
	poll     time.Duration
	// since is when the watch started: older entries never fire.
	since time.Time
	// last is when the previous poll ran.
	last time.Time
	// seen holds the IDs of entries already handled, with their time, so an entry fires once however many polls see it.
	seen map[string]time.Time
}

func newActivityWatch(trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*activityWatch, error) {
	boards, _ := params["boards"].([]string)
	if len(boards) == 0 {
		return nil, status.Error(codes.InvalidArgument, "boards: name at least one board to watch")
	}
	toLabels, _ := params["to_labels"].([]string)
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now()
	return &activityWatch{
		trigger: trigger, emit: emit, now: now, boards: boards, toLabels: toLabels,
		poll: time.Duration(pollSeconds) * time.Second, since: start, last: start, seen: map[string]time.Time{},
	}, nil
}

func (w *activityWatch) run(ctx context.Context) error {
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
			// A token that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("monday.com poll failed; trying again at the next poll")
		}
	}
}

type activityEntry struct {
	ID        string `json:"id"`
	Event     string `json:"event"`
	Entity    string `json:"entity"`
	Data      string `json:"data"`
	CreatedAt string `json:"created_at"`
}

// activityData decodes only what the triggers use from an entry's data: the item, its group, the column and, for a status, the label text before and after. Every other value in it is dropped here.
type activityData struct {
	BoardID       flexID       `json:"board_id"`
	PulseID       flexID       `json:"pulse_id"`
	PulseName     string       `json:"pulse_name"`
	GroupID       string       `json:"group_id"`
	ColumnID      string       `json:"column_id"`
	ColumnType    string       `json:"column_type"`
	Value         *statusValue `json:"value"`
	PreviousValue *statusValue `json:"previous_value"`
}

type statusValue struct {
	Label *struct {
		Text string `json:"text"`
	} `json:"label"`
}

func (v *statusValue) text() string {
	if v == nil || v.Label == nil {
		return ""
	}
	return capText(oneLine(v.Label.Text), pluginsdk.MaxTriggerFactLength)
}

// entryTime reads an entry's created_at, which monday.com sends as a 17-digit count of 100-nanosecond units since the Unix epoch.
func entryTime(s string) (time.Time, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	return time.Unix(0, n*100).UTC(), true
}

func (w *activityWatch) pollOnce(ctx context.Context) error {
	pollAt := w.now()
	from := w.last.Add(-overlap)
	for _, b := range w.boards {
		if err := w.pollBoard(ctx, b, from); err != nil {
			return err
		}
	}
	w.last = pollAt
	// Entries older than the next poll's reach can no longer come back, so they are forgotten.
	for id, at := range w.seen {
		if at.Before(pollAt.Add(-2 * overlap)) {
			delete(w.seen, id)
		}
	}
	return nil
}

func (w *activityWatch) pollBoard(ctx context.Context, boardID string, from time.Time) error {
	var entries []activityEntry
	for page := 1; ; page++ {
		if page > maxActivityPages {
			log.Warn().Str("board", boardID).Msg("monday.com activity log has more entries than one poll reads; the rest wait for the next poll")
			break
		}
		var out struct {
			Boards []struct {
				ID           string          `json:"id"`
				ActivityLogs []activityEntry `json:"activity_logs"`
			} `json:"boards"`
		}
		vars := map[string]any{"board": []string{boardID}, "from": from.UTC().Format(time.RFC3339), "page": page}
		if err := w.c.query(ctx, activityQuery, vars, &out); err != nil {
			return fmt.Errorf("reading the activity log of monday.com board %s: %w", boardID, err)
		}
		if len(out.Boards) != 1 || out.Boards[0].ID != boardID {
			return status.Errorf(codes.NotFound, "monday.com has no board %s the token can see", boardID)
		}
		entries = append(entries, out.Boards[0].ActivityLogs...)
		if len(out.Boards[0].ActivityLogs) < activityPageSize {
			break
		}
	}
	// monday.com lists newest first; events go out oldest first.
	slices.Reverse(entries)
	for _, e := range entries {
		if err := w.handle(boardID, e); err != nil {
			return err
		}
	}
	return nil
}

func (w *activityWatch) handle(boardID string, e activityEntry) error {
	if e.ID == "" || e.Entity != "pulse" {
		return nil
	}
	if _, ok := w.seen[e.ID]; ok {
		return nil
	}
	at, ok := entryTime(e.CreatedAt)
	if !ok {
		return nil
	}
	w.seen[e.ID] = at
	if at.Before(w.since) {
		return nil
	}
	want := eventCreateItem
	if w.trigger == triggerStatusChanged {
		want = eventColumnValue
	}
	if e.Event != want {
		return nil
	}
	var d activityData
	if err := json.Unmarshal([]byte(e.Data), &d); err != nil {
		log.Warn().Str("board", boardID).Str("entry", e.ID).Msg("could not read a monday.com activity log entry; skipping it")
		return nil
	}
	itemID := string(d.PulseID)
	if !idPattern.MatchString(itemID) {
		return nil
	}
	facts := map[string]any{"board_id": boardID, "item_id": itemID}
	if columnIDPattern.MatchString(d.GroupID) {
		facts["group_id"] = d.GroupID
	}
	if w.trigger == triggerStatusChanged {
		// The log calls a status column a color column; newer entries may say status.
		if d.ColumnType != "color" && d.ColumnType != colStatus {
			return nil
		}
		if !columnIDPattern.MatchString(d.ColumnID) {
			return nil
		}
		to, from := d.Value.text(), d.PreviousValue.text()
		if len(w.toLabels) > 0 && !slices.Contains(w.toLabels, to) {
			return nil
		}
		facts["column_id"] = d.ColumnID
		facts["from_label"] = from
		facts["to_label"] = to
	}
	return w.emit(pluginsdk.TriggerEvent{
		Trigger:     w.trigger,
		Target:      pluginsdk.TriggerTarget{Kind: kindItem, Namespace: boardID, Name: itemID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(w.trigger, boardID, e.ID),
		Detail:      oneLine(d.PulseName),
	})
}
