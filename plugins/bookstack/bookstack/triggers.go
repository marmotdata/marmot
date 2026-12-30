package bookstack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The trigger watches books and reports pages saved in them, by polling the page listing for pages updated since the last look. It only reads, and never the audit log, which needs an admin's token. Which books it watches, and every parameter it takes, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerPageUpdated = "page_updated"
	defaultPollSeconds = 60
	// startSlack lets a page saved just before the watch's first look count, so a clock a little ahead of the wiki's loses nothing.
	startSlack = 5 * time.Second
	// overlap is how far back each poll asks, past the newest save it has seen: BookStack keeps times to the second, so saves within the same second as the last one seen are asked for again and told apart by the seen set.
	overlap = 2 * time.Second
	// maxSeen bounds the saves remembered for telling repeats apart.
	maxSeen = 10000
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerPageUpdated,
		Version: 1,
		Title:   "Page updated",
		Description: "Fires once for each save of a published page in a watched book, a new page included, from when the watch starts. Drafts and templates are never reported. " +
			"The page's name travels only as untrusted detail.",
		Targets: []pluginsdk.TargetKind{kindPage},
		Params: []pluginsdk.ToolParam{
			{Name: "books", Description: "Books to watch, by slug", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 255, Pattern: slugParamPattern},
			{Name: "poll_seconds", Description: "How often to ask BookStack. Defaults to 60", Type: pluginsdk.ParamInt, Min: 15, Max: 3600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs one trigger until ctx ends. A book it cannot watch fails the watch before any poll, so a runner whose policy names one learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerPageUpdated {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	slugs, _ := params["books"].([]string)
	if len(slugs) == 0 {
		return status.Error(codes.InvalidArgument, "books: name at least one book to watch")
	}
	pw := &pageWatch{emit: emit, now: time.Now, poll: defaultPollSeconds * time.Second, seen: map[string]bool{}}
	if n, ok := (pluginsdk.ToolRequest{Params: params}).IntParam("poll_seconds"); ok {
		pw.poll = time.Duration(n) * time.Second
	}
	if s.watchInterval > 0 {
		pw.poll = s.watchInterval
	}
	pw.w = newWiki(config, s.client(config))
	all, err := pw.w.listBooks(ctx)
	if err != nil {
		return wireError(err)
	}
	for i := range slugs {
		slugs[i] = strings.ToLower(strings.TrimSpace(slugs[i]))
	}
	if pw.books, err = resolveBooks("books", slugs, all); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	// A token that is told nothing of who may see the books could never report a page.
	for _, b := range pw.books {
		if _, err := pw.w.hidden(ctx, bookItems(b.ID)); err != nil {
			return wireError(err)
		}
	}
	return pw.run(ctx)
}

// pageWatch polls BookStack for one page_updated trigger.
type pageWatch struct {
	w     *wiki
	books []listedEntity
	emit  func(pluginsdk.TriggerEvent) error
	now   func() time.Time
	poll  time.Duration
	// since is the newest save seen, or the watch's start; each poll asks from a little before it.
	since time.Time
	// start is when the watch began, less the slack; nothing saved before it is reported.
	start time.Time
	// seen holds the saves already reported or passed over, as page ID and save time.
	seen map[string]bool
}

func (pw *pageWatch) run(ctx context.Context) error {
	pw.since = pw.now().Add(-startSlack).UTC()
	pw.start = pw.since
	if err := pw.pollOnce(ctx); err != nil {
		return wireError(err)
	}
	ticker := time.NewTicker(pw.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := pw.pollOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A token that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden || errors.Is(err, errBlind) {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("BookStack poll failed; trying again at the next poll")
		}
	}
}

func (pw *pageWatch) pollOnce(ctx context.Context) error {
	from := pw.since.Add(-overlap).UTC().Format(time.DateTime)
	newest := pw.since
	// Who may see a page can change between two looks.
	pw.w.limits = newLimits(pw.w.c)
	for _, b := range pw.books {
		var pages []listedPage
		q := url.Values{
			"filter[book_id]":        {strconv.FormatInt(b.ID, 10)},
			"filter[updated_at:gte]": {from},
			"sort":                   {"+updated_at"},
		}
		err := list(ctx, pw.w.c, "/api/pages", q, func(items []listedPage) error {
			pages = append(pages, items...)
			return nil
		})
		if err != nil {
			return fmt.Errorf("listing the pages of %s: %w", b.Slug, err)
		}
		for i := range pages {
			p := &pages[i]
			updated, err := time.Parse(time.RFC3339Nano, p.UpdatedAt)
			if err != nil || updated.Before(pw.since.Add(-overlap)) {
				continue
			}
			key := strconv.FormatInt(p.ID, 10) + "@" + p.UpdatedAt
			if pw.seen[key] {
				continue
			}
			passed := updated.Before(pw.start) || p.Draft || p.Template || p.BookID != b.ID
			if !passed {
				if passed, err = pw.w.hidden(ctx, pageItems(p.ID, p.ChapterID, b.ID)); err != nil {
					return err
				}
			}
			if len(pw.seen) >= maxSeen {
				pw.seen = map[string]bool{}
			}
			pw.seen[key] = true
			if updated.After(newest) {
				newest = updated
			}
			if passed {
				continue
			}
			if err := pw.report(b, p, updated); err != nil {
				return err
			}
		}
	}
	pw.since = newest
	return nil
}

func (pw *pageWatch) report(b listedEntity, p *listedPage, updated time.Time) error {
	facts := map[string]any{
		"book":    b.Slug,
		"book_id": b.ID,
		"page_id": p.ID,
		"new":     p.CreatedAt == p.UpdatedAt,
		// The permalink, which BookStack keeps when the page is renamed or moved.
		"url": capText(pw.w.link("/link/"+strconv.FormatInt(p.ID, 10)), pluginsdk.MaxTriggerFactLength),
	}
	if p.ChapterID != 0 {
		facts["chapter_id"] = p.ChapterID
	}
	return pw.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: kindPage, Namespace: pw.w.host() + "/books/" + strconv.FormatInt(b.ID, 10), Name: strconv.FormatInt(p.ID, 10)},
		Facts:       facts,
		ObservedAt:  updated,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerPageUpdated, pw.w.host()+"/"+strconv.FormatInt(p.ID, 10)+"/"+updated.UTC().Format(time.RFC3339)),
		Detail:      oneLine(p.Name),
	})
}
