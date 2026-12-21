package smartsheet

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Smartsheet sheets by polling each sheet's version, which Smartsheet increments on every change, and report sheets changed and rows added as typed events. A changed version is all sheet_changed reads; row_added then asks for the rows modified since the last poll and keeps only each row's ID, number and creation time, never a cell. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerRowAdded     = "row_added"
	triggerSheetChanged = "sheet_changed"
	defaultPollSeconds  = 120
	// overlap is how far back each row read reaches before the last poll, so a clock that runs behind Smartsheet's still sees every row; rows already reported are skipped.
	overlap = 5 * time.Minute
	// rowPageSize is how many rows one page of a modified-rows read asks for.
	rowPageSize = 500
	// maxRowPages bounds one sheet's pages in one poll.
	maxRowPages = 20
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	sheets := pluginsdk.ToolParam{Name: "sheets", Description: "IDs of the sheets to watch, shown under each sheet's properties in Smartsheet", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 19, Pattern: idChars}
	poll := pluginsdk.ToolParam{Name: "poll_seconds", Description: "How often to ask Smartsheet for each sheet's version. Defaults to 120", Type: pluginsdk.ParamInt, Min: 30, Max: 3600}
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerRowAdded,
			Version: 1,
			Title:   "Row added",
			Description: "Fires once for each row added to a watched sheet after the watch starts, found by polling the sheet's version and reading the rows modified since the last poll, de-duplicated by row. " +
				"The event names the sheet and row by ID with the row number; no cell value is read or sent.",
			Targets: []pluginsdk.TargetKind{kindRow},
			Params:  []pluginsdk.ToolParam{sheets, poll},
		},
		{
			Name:    triggerSheetChanged,
			Version: 1,
			Title:   "Sheet changed",
			Description: "Fires once each time a watched sheet's version changes after the watch starts, which Smartsheet does on any change to its rows, columns or settings. " +
				"The event carries the sheet ID and the versions before and after; nothing about the change itself is read.",
			Targets: []pluginsdk.TargetKind{kindSheet},
			Params:  []pluginsdk.ToolParam{sheets, poll},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Smartsheet will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerRowAdded && trigger != triggerSheetChanged {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newSheetWatch(trigger, params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-smartsheet/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

type sheetWatch struct {
	c       *client
	trigger string
	emit    func(pluginsdk.TriggerEvent) error
	now     func() time.Time
	sheets  []string
	poll    time.Duration
	// since is when the watch started: rows created earlier never fire row_added.
	since time.Time
	// last is when the previous poll ran.
	last time.Time
	// versions holds the last version seen for each sheet.
	versions map[string]string
	// added holds the rows row_added has reported, with their creation time, so a row fires once however many polls see it.
	added   map[string]time.Time
	started bool
}

func newSheetWatch(trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*sheetWatch, error) {
	var sheets []string
	switch l := params["sheets"].(type) {
	case []string:
		sheets = l
	case []any:
		for _, v := range l {
			s, _ := v.(string)
			sheets = append(sheets, s)
		}
	}
	if len(sheets) == 0 {
		return nil, status.Error(codes.InvalidArgument, "sheets: name at least one sheet to watch")
	}
	for _, s := range sheets {
		if !idPattern.MatchString(s) {
			return nil, status.Errorf(codes.InvalidArgument, "sheets: %q is not a Smartsheet sheet ID", s)
		}
	}
	sheets = slices.Compact(slices.Clone(sheets))
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now()
	return &sheetWatch{
		trigger: trigger, emit: emit, now: now, sheets: sheets,
		poll: time.Duration(pollSeconds) * time.Second, since: start, last: start,
		versions: map[string]string{}, added: map[string]time.Time{},
	}, nil
}

func (w *sheetWatch) run(ctx context.Context) error {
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
			log.Warn().Err(err).Msg("Smartsheet poll failed; trying again at the next poll")
		}
	}
}

func (w *sheetWatch) version(ctx context.Context, sheetID string) (string, error) {
	var out struct {
		Version id `json:"version"`
	}
	if err := w.c.get(ctx, "/sheets/"+sheetID+"/version", nil, &out); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return "", status.Errorf(codes.NotFound, "Smartsheet has no sheet %s the token can see", sheetID)
		}
		return "", fmt.Errorf("reading the version of Smartsheet sheet %s: %w", sheetID, err)
	}
	if out.Version == "" {
		return "", fmt.Errorf("smartsheet sent no version for sheet %s", sheetID)
	}
	return string(out.Version), nil
}

// watchedRow decodes only what row_added uses from a row. Its cells, people and every other field are dropped here.
type watchedRow struct {
	ID        id        `json:"id"`
	RowNumber int       `json:"rowNumber"`
	CreatedAt timestamp `json:"createdAt"`
}

// modifiedRows pages through the rows of a sheet modified since from.
func (w *sheetWatch) modifiedRows(ctx context.Context, sheetID string, from time.Time) ([]watchedRow, error) {
	var all []watchedRow
	for page := 1; ; page++ {
		if page > maxRowPages {
			log.Warn().Str("sheet", sheetID).Msg("Smartsheet sheet has more modified rows than one poll reads; the rest wait for the next poll")
			return all, nil
		}
		q := url.Values{
			"rowsModifiedSince": {from.UTC().Format(time.RFC3339)},
			"exclude":           {"nonexistentCells"},
			"pageSize":          {strconv.Itoa(rowPageSize)},
			"page":              {strconv.Itoa(page)},
		}
		var out struct {
			Rows []watchedRow `json:"rows"`
		}
		if err := w.c.get(ctx, "/sheets/"+sheetID, q, &out); err != nil {
			return nil, fmt.Errorf("reading the modified rows of Smartsheet sheet %s: %w", sheetID, err)
		}
		all = append(all, out.Rows...)
		if len(out.Rows) < rowPageSize {
			return all, nil
		}
	}
}

func (w *sheetWatch) pollOnce(ctx context.Context) error {
	pollAt := w.now()
	from := w.last.Add(-overlap)
	for _, sheetID := range w.sheets {
		v, err := w.version(ctx, sheetID)
		if err != nil {
			return err
		}
		prev, known := w.versions[sheetID]
		if !known || !w.started {
			// The first poll learns each sheet's version, so only later changes fire.
			w.versions[sheetID] = v
			continue
		}
		if v == prev {
			continue
		}
		if w.trigger == triggerSheetChanged {
			if err := w.emit(pluginsdk.TriggerEvent{
				Trigger:     w.trigger,
				Target:      pluginsdk.TriggerTarget{Kind: kindSheet, Name: sheetID},
				Facts:       map[string]any{"sheet_id": sheetID, "from_version": prev, "to_version": v},
				ObservedAt:  pollAt.UTC(),
				Fingerprint: pluginsdk.TriggerFingerprint(w.trigger, sheetID, v),
			}); err != nil {
				return err
			}
			w.versions[sheetID] = v
			continue
		}
		rows, err := w.modifiedRows(ctx, sheetID, from)
		if err != nil {
			return err
		}
		slices.SortStableFunc(rows, func(a, b watchedRow) int { return a.CreatedAt.t.Compare(b.CreatedAt.t) })
		for _, r := range rows {
			if !r.ID.valid() || !r.CreatedAt.ok || r.CreatedAt.t.Before(w.since) || r.CreatedAt.t.Before(from) {
				continue
			}
			key := sheetID + "/" + string(r.ID)
			if _, ok := w.added[key]; ok {
				continue
			}
			w.added[key] = r.CreatedAt.t
			if err := w.emit(pluginsdk.TriggerEvent{
				Trigger:     w.trigger,
				Target:      pluginsdk.TriggerTarget{Kind: kindRow, Namespace: sheetID, Name: string(r.ID)},
				Facts:       map[string]any{"sheet_id": sheetID, "row_id": string(r.ID), "row_number": r.RowNumber},
				ObservedAt:  r.CreatedAt.t,
				Fingerprint: pluginsdk.TriggerFingerprint(w.trigger, sheetID, string(r.ID)),
			}); err != nil {
				return err
			}
		}
		w.versions[sheetID] = v
	}
	w.started = true
	w.last = pollAt
	// A row created before the next poll's reach can no longer pass the creation check, so it is forgotten.
	for key, at := range w.added {
		if at.Before(pollAt.Add(-overlap)) {
			delete(w.added, key)
		}
	}
	return nil
}
