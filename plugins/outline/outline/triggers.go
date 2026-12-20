package outline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// One trigger polls each watched collection's documents, most recently changed first: document_changed reports each document published or changed in the collections a runner's policy names. It reads the document list rather than Outline's event feed, because Outline records an edit's revision without its collection and lets only admins read the workspace-wide feed. It only reads. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerDocumentChanged = "document_changed"
	conditionPublished     = "document_published"
	conditionUpdated       = "document_updated"
	defaultWatchMinutes    = 5
	maxWatchMinutes        = 1440
	// maxWatchPages bounds how far back one poll reads a busy collection.
	maxWatchPages = 20
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerDocumentChanged, Version: 1, Title: "Document published or changed",
		Description: "Fires once for each document published, and once a poll for each published document changed, after the watch starts in the collections named. Polls each collection's documents every interval_minutes.",
		Targets:     []pluginsdk.TargetKind{kindDocument},
		Conditions:  []string{conditionPublished, conditionUpdated},
		Params: []pluginsdk.ToolParam{
			{Name: "collections", Description: "IDs of the collections to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 36, Pattern: uuidChars},
			{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs a trigger until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerDocumentChanged {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := s.client(config, "marmot-plugin-outline/triggers")
	if err != nil {
		return err
	}
	collections, _ := params["collections"].([]string)
	if len(collections) == 0 {
		return status.Error(codes.InvalidArgument, "document_changed needs at least one collection")
	}
	for i, id := range collections {
		if !uuidPattern.MatchString(id) {
			return status.Error(codes.InvalidArgument, fmt.Sprintf("%q is not a collection ID", id))
		}
		collections[i] = strings.ToLower(id)
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	w := &watch{client: c, config: config, marks: map[string]*time.Time{}, emitted: map[string]bool{}, emit: emit}
	for {
		if err := w.poll(ctx, collections); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := sleepCtx(ctx, every); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		}
	}
}

type watch struct {
	client *client
	config *Config
	// marks holds, per collection, the latest change already read; nil until the first poll, which only records it.
	marks map[string]*time.Time
	// emitted holds the document changes already reported, by document and change time.
	emitted map[string]bool
	emit    func(pluginsdk.TriggerEvent) error
}

func fatal(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func parseTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

// changed reads a collection's documents, most recently changed first, until it reaches the collection's mark.
func (w *watch) changed(ctx context.Context, collection string, mark *time.Time) ([]document, error) {
	var out []document
	for page := 0; page < maxWatchPages; page++ {
		var docs []document
		if err := w.client.call(ctx, "documents.list", map[string]any{"collectionId": collection, "sort": "updatedAt", "direction": "DESC", "offset": page * pageSize, "limit": pageSize}, &docs); err != nil {
			return nil, err
		}
		for _, d := range docs {
			updated, ok := parseTime(d.UpdatedAt)
			if !ok {
				continue
			}
			if mark == nil || updated.Before(*mark) {
				return append(out, d), nil
			}
			out = append(out, d)
		}
		if len(docs) < pageSize {
			return out, nil
		}
	}
	return out, nil
}

// poll reads each collection's changed documents and fires once for each change. A collection that cannot be read is logged and tried again at the next poll, except when Outline refuses the key, which polling again will not fix.
func (w *watch) poll(ctx context.Context, collections []string) error {
	for _, collection := range collections {
		mark := w.marks[collection]
		docs, err := w.changed(ctx, collection, mark)
		if err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("collection", collection).Msg("Could not read a collection's documents; trying again at the next poll")
			continue
		}
		// Marks are Outline's own times, so a clock that differs from Marmot's loses nothing.
		var latest time.Time
		if mark != nil {
			latest = *mark
		}
		for i := range docs {
			d := &docs[i]
			updated, ok := parseTime(d.UpdatedAt)
			if !ok {
				continue
			}
			if updated.After(latest) {
				latest = updated
			}
			key := d.ID + "@" + d.UpdatedAt
			if mark == nil || !updated.After(*mark) || w.emitted[key] || !d.published() || !uuidPattern.MatchString(d.ID) || !strings.EqualFold(d.CollectionID, collection) {
				continue
			}
			if err := w.fire(collection, d, updated, *mark); err != nil {
				return err
			}
			w.emitted[key] = true
		}
		w.marks[collection] = &latest
	}
	return ctx.Err()
}

// fire reports one change to a published document: published when it was published after the previous poll's mark, else updated.
func (w *watch) fire(collection string, d *document, updated, mark time.Time) error {
	condition := conditionUpdated
	if published, ok := parseTime(*d.PublishedAt); ok && published.After(mark) {
		condition = conditionPublished
	}
	facts := map[string]any{
		"condition":     condition,
		"collection_id": collection,
		"document_id":   d.ID,
		"title":         capFact(d.Title),
		"updated_at":    d.UpdatedAt,
	}
	if d.UpdatedBy != nil && oneLine(d.UpdatedBy.Name) != "" {
		facts["updated_by"] = capFact(d.UpdatedBy.Name)
	}
	if link := d.path(); strings.HasPrefix(link, "/") {
		facts["url"] = capFact(w.config.URL + link)
	}
	if err := w.emit(pluginsdk.TriggerEvent{
		Trigger:     triggerDocumentChanged,
		Target:      pluginsdk.TriggerTarget{Kind: kindDocument, Namespace: collection, Name: d.ID},
		Facts:       facts,
		ObservedAt:  updated,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerDocumentChanged, d.ID, d.UpdatedAt),
	}); err != nil {
		return fmt.Errorf("emitting a document_changed event: %w", err)
	}
	return nil
}

// capFact cuts a value to the length a fact may have, on a character boundary, without control characters.
func capFact(s string) string {
	return capText(oneLine(s), pluginsdk.MaxTriggerFactLength)
}
