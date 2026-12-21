package gitbook

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// One trigger polls each watched space's current revision: page_changed reports each new revision once, with how many pages it created, edited, moved or deleted. It reads the space and the revision's list of changes, never page text, change request content or comments. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerPageChanged  = "page_changed"
	defaultWatchMinutes = 5
	maxWatchMinutes     = 1440
	// maxChanges is how many of a revision's changes one poll asks for.
	maxChanges = 100
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerPageChanged, Version: 1, Title: "Pages changed",
		Description: "Fires once for each new revision of a watched space after the watch starts, with how many pages the revision created, edited, moved or deleted. Polls each space every interval_minutes.",
		Targets:     []pluginsdk.TargetKind{kindSpace},
		Params: []pluginsdk.ToolParam{
			{Name: "spaces", Description: "IDs of the spaces to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 64, Pattern: idChars},
			{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs a trigger until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerPageChanged {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := s.client(ctx, config, "marmot-plugin-gitbook/triggers")
	if err != nil {
		return err
	}
	spaces, _ := params["spaces"].([]string)
	if len(spaces) == 0 {
		return status.Error(codes.InvalidArgument, "page_changed needs at least one space")
	}
	for _, id := range spaces {
		if !idPattern.MatchString(id) {
			return status.Error(codes.InvalidArgument, fmt.Sprintf("%q is not a space ID", id))
		}
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	w := &watch{client: c, revisions: map[string]string{}, emit: emit}
	for {
		if err := w.poll(ctx, spaces); err != nil {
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
	// revisions holds each space's revision at the last poll; a space is absent until its first poll, which only records it.
	revisions map[string]string
	emit      func(pluginsdk.TriggerEvent) error
}

func fatal(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

type watchedSpace struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Revision string `json:"revision"`
	URLs     struct {
		App string `json:"app"`
	} `json:"urls"`
}

type revisionChanges struct {
	Changes []struct {
		Type string `json:"type"`
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	} `json:"changes"`
	More int `json:"more"`
}

// poll reads each space's revision and fires once for each new one. A space that cannot be read is logged and tried again at the next poll, except when GitBook refuses the token, which polling again will not fix.
func (w *watch) poll(ctx context.Context, spaces []string) error {
	for _, id := range spaces {
		var sp watchedSpace
		if err := w.client.get(ctx, "/spaces/"+pathID(id), nil, &sp); err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("space", id).Msg("Could not read a space; trying again at the next poll")
			continue
		}
		previous, seen := w.revisions[id]
		if sp.Revision == "" || (seen && previous == sp.Revision) {
			continue
		}
		if !seen {
			w.revisions[id] = sp.Revision
			continue
		}
		if !idPattern.MatchString(sp.Revision) {
			continue
		}
		var changes revisionChanges
		q := url.Values{"limit": {fmt.Sprint(maxChanges)}}
		if err := w.client.get(ctx, "/spaces/"+pathID(id)+"/revisions/"+pathID(sp.Revision)+"/changes", q, &changes); err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("space", id).Msg("Could not read a revision's changes; trying again at the next poll")
			continue
		}
		if err := w.fire(id, &sp, previous, &changes); err != nil {
			return err
		}
		w.revisions[id] = sp.Revision
	}
	return ctx.Err()
}

// fire reports one new revision of a space.
func (w *watch) fire(id string, sp *watchedSpace, previous string, changes *revisionChanges) error {
	pages := map[string]bool{}
	for _, c := range changes.Changes {
		if strings.HasPrefix(c.Type, "page_") && c.Page.ID != "" {
			pages[c.Page.ID] = true
		}
	}
	facts := map[string]any{
		"space_id":          id,
		"title":             capFact(sp.Title),
		"revision_id":       capFact(sp.Revision),
		"previous_revision": capFact(previous),
		"changed_pages":     int64(len(pages)),
		// GitBook lists at most maxChanges changes and counts the rest, which may include files and variables as well as pages.
		"more_changes": int64(changes.More),
	}
	if link := cleanURL(sp.URLs.App); link != "" {
		facts["url"] = capFact(link)
	}
	if err := w.emit(pluginsdk.TriggerEvent{
		Trigger:     triggerPageChanged,
		Target:      pluginsdk.TriggerTarget{Kind: kindSpace, Name: id},
		Facts:       facts,
		ObservedAt:  time.Now(),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerPageChanged, id, sp.Revision),
	}); err != nil {
		return fmt.Errorf("emitting a page_changed event: %w", err)
	}
	return nil
}

// capFact cuts a value to the length a fact may have, on a character boundary, without control characters.
func capFact(s string) string {
	return capText(oneLine(s), pluginsdk.MaxTriggerFactLength)
}
