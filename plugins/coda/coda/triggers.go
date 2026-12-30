package coda

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The trigger watches Coda tables by polling their rows, sorted by when they were last updated, and reports rows added as typed events. It reads only each row's ID, name and times; Coda sends the row's values too, and they are dropped as the answer is decoded. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerRowAdded    = "row_added"
	defaultPollSeconds = 120
	// overlap is how far back each poll reaches before the last one, so a row Coda's API shows late is still seen; rows already reported are skipped.
	overlap = 5 * time.Minute
	// maxPollPages bounds one table's pages in one poll.
	maxPollPages = 50
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerRowAdded,
			Version: 1,
			Title:   "Row added",
			Description: "Fires once for each row added to a watched table after the watch starts, found by polling the table's rows sorted by when they were last updated and de-duplicated by row. " +
				"The event names the doc, table and row by ID; the row's name travels only as untrusted detail, and its values are never read.",
			Targets: []pluginsdk.TargetKind{kindRow},
			Params: []pluginsdk.ToolParam{
				{Name: "tables", Description: "Tables to watch, each as doc ID/table ID, such as AbCDeFGH/grid-pqRst-U", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 129, Pattern: idChars + "/" + idChars},
				{Name: "poll_seconds", Description: "How often to ask Coda for new rows. Defaults to 120", Type: pluginsdk.ParamInt, Min: 30, Max: 3600},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Coda will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerRowAdded {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newRowWatch(config, params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-coda/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

type watchedTable struct {
	docID, tableID string
	// syncToken asks Coda for only the rows changed since the poll that returned it.
	syncToken string
}

type rowWatch struct {
	c      *client
	config *Config
	emit   func(pluginsdk.TriggerEvent) error
	now    func() time.Time
	tables []*watchedTable
	poll   time.Duration
	// since is when the watch started: rows added earlier never fire.
	since time.Time
	// last is when the previous poll ran.
	last time.Time
	// reported holds the rows already reported, with their creation time, so a row fires once however many polls see it.
	reported map[string]time.Time
}

func newRowWatch(config *Config, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*rowWatch, error) {
	items := stringList(pluginsdk.ToolRequest{Params: params}, "tables")
	if len(items) == 0 {
		return nil, status.Error(codes.InvalidArgument, "tables: name at least one table to watch")
	}
	var tables []*watchedTable
	for _, it := range items {
		d, t, ok := strings.Cut(it, "/")
		if !ok || !idPattern.MatchString(d) || !idPattern.MatchString(t) {
			return nil, status.Errorf(codes.InvalidArgument, "tables: %q is not doc ID/table ID", it)
		}
		if len(config.Docs) > 0 && !slices.Contains(config.Docs, d) {
			return nil, status.Errorf(codes.PermissionDenied, "tables: doc %s is not one this pipeline catalogs", d)
		}
		tables = append(tables, &watchedTable{docID: d, tableID: t})
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now()
	return &rowWatch{
		config: config, emit: emit, now: now, tables: tables, poll: time.Duration(pollSeconds) * time.Second,
		since: start, last: start, reported: map[string]time.Time{},
	}, nil
}

func (w *rowWatch) run(ctx context.Context) error {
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
			if status.Code(err) == codes.FailedPrecondition {
				return err
			}
			log.Warn().Err(err).Msg("Coda poll failed; trying again at the next poll")
		}
	}
}

// watchedRow decodes only what the trigger uses from a row. Its values are dropped here.
type watchedRow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// readRows reads the rows of a table changed since its sync token, or all of them sorted by update time when it has none, and keeps the sync token Coda returns for the next poll.
func (w *rowWatch) readRows(ctx context.Context, t *watchedTable) ([]watchedRow, error) {
	path := docPath(t.docID) + "/tables/" + pathID(t.tableID) + "/rows"
	q := url.Values{"limit": {pageLimit}}
	if t.syncToken != "" {
		q.Set("syncToken", t.syncToken)
	} else {
		q.Set("sortBy", "updatedAt")
	}
	var all []watchedRow
	for range maxPollPages {
		var out struct {
			Items         []watchedRow `json:"items"`
			NextPageToken string       `json:"nextPageToken"`
			NextSyncToken string       `json:"nextSyncToken"`
		}
		if err := w.c.get(ctx, path, q, &out); err != nil {
			switch statusOf(err) {
			case http.StatusNotFound:
				return nil, status.Errorf(codes.NotFound, "Coda has no table %s in doc %s the token can see", t.tableID, t.docID)
			case http.StatusBadRequest, http.StatusGone:
				if t.syncToken != "" {
					// The sync token has expired; read the table whole again.
					t.syncToken = ""
					return w.readRows(ctx, t)
				}
			}
			return nil, fmt.Errorf("reading rows of Coda table %s of doc %s: %w", t.tableID, t.docID, err)
		}
		all = append(all, out.Items...)
		if out.NextPageToken == "" {
			t.syncToken = out.NextSyncToken
			return all, nil
		}
		q = url.Values{"pageToken": {out.NextPageToken}}
	}
	log.Warn().Str("table", t.tableID).Msg("Coda table has more changed rows than one poll reads; the rest wait for the next poll")
	t.syncToken = ""
	return all, nil
}

func (w *rowWatch) pollOnce(ctx context.Context) error {
	pollAt := w.now()
	from := w.last.Add(-overlap)
	seen := map[string]bool{}
	for _, t := range w.tables {
		// Whom a doc is shared with is read again in each poll.
		if !seen[t.docID] {
			seen[t.docID] = true
			if err := visible(ctx, w.c, w.config, t.docID, status.Errorf(codes.NotFound, "Coda has no table %s in doc %s the token can see", t.tableID, t.docID)); err != nil {
				return wireError(err)
			}
		}
		rows, err := w.readRows(ctx, t)
		if err != nil {
			return err
		}
		// Events go out oldest row first.
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].CreatedAt < rows[j].CreatedAt })
		for _, r := range rows {
			if err := w.handle(t, r, from); err != nil {
				return err
			}
		}
	}
	w.last = pollAt
	// A row added before the next poll's reach can no longer pass the creation check, so it is forgotten.
	for id, at := range w.reported {
		if at.Before(pollAt.Add(-overlap)) {
			delete(w.reported, id)
		}
	}
	return nil
}

func (w *rowWatch) handle(t *watchedTable, r watchedRow, from time.Time) error {
	if !idPattern.MatchString(r.ID) {
		return nil
	}
	createdAt, err := time.Parse(time.RFC3339Nano, r.CreatedAt)
	if err != nil || createdAt.Before(w.since) || createdAt.Before(from) {
		return nil
	}
	key := t.docID + "/" + t.tableID + "/" + r.ID
	if _, ok := w.reported[key]; ok {
		return nil
	}
	w.reported[key] = createdAt
	ns := t.docID + "/" + t.tableID
	return w.emit(pluginsdk.TriggerEvent{
		Trigger:     triggerRowAdded,
		Target:      pluginsdk.TriggerTarget{Kind: kindRow, Namespace: ns, Name: r.ID},
		Facts:       map[string]any{"doc_id": t.docID, "table_id": t.tableID, "row_id": r.ID},
		ObservedAt:  createdAt.UTC(),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerRowAdded, ns, r.ID),
		Detail:      oneLine(r.Name),
	})
}
