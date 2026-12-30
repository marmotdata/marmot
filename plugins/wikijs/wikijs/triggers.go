package wikijs

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// One trigger polls the wiki's most recently changed pages: page_updated reports each page created or changed under the watched paths after the watch starts, once for each new updatedAt. It reads the page list, and the page rules of groups to leave out what only some may see, never page text, history or comments. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerPageUpdated = "page_updated"
	defaultPollSeconds = 300
	// startSlack lets a change made just before the watch's first look count, so a clock a little ahead of the wiki's loses nothing.
	startSlack = 5 * time.Second
	// watchWindow is how many of the most recently changed pages one poll reads.
	watchWindow = 200
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerPageUpdated, Version: 1, Title: "Page updated",
		Description: "Fires once for each change to a page at or under a watched path after the watch starts, a new page included, by the page's last change time. Wiki.js also counts a page as changed when a page it links to is created or deleted. Polls the 200 most recently changed pages every poll_seconds, and leaves out unpublished and private pages and those only some people may see unless the config includes them. The page's title travels only as untrusted detail.",
		Targets:     []pluginsdk.TargetKind{kindPage},
		Params: []pluginsdk.ToolParam{
			{Name: "paths", Description: "Paths to watch, such as engineering/runbooks; each covers the pages below it", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 255, Pattern: pathChars},
			{Name: "locale", Description: "Watch only pages in this locale, such as en", Type: pluginsdk.ParamString, MaxLength: 12, Pattern: localeParamPattern},
			{Name: "poll_seconds", Description: "Seconds between polls, from 15 to 86400. Defaults to 300", Type: pluginsdk.ParamInt, Min: 15, Max: 86400},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs a trigger until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerPageUpdated {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	raw, _ := params["paths"].([]string)
	if len(raw) == 0 {
		return status.Error(codes.InvalidArgument, "page_updated needs at least one path")
	}
	paths, err := cleanPaths("paths", raw)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	locale, _ := params["locale"].(string)
	every := defaultPollSeconds * time.Second
	if n, ok := (pluginsdk.ToolRequest{Params: params}).IntParam("poll_seconds"); ok && n > 0 {
		every = time.Duration(n) * time.Second
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	c := s.client(ctx, config, userAgentBase+" triggers")
	if err := c.checkSignIn(ctx); err != nil {
		return wireError(err)
	}
	w := &watch{config: config, client: c, paths: paths, locale: strings.TrimSpace(locale), emit: emit, last: map[int64]string{}, start: time.Now().Add(-startSlack)}
	for {
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if forbidden(err) {
				return wireError(err)
			}
			log.Warn().Err(err).Msg("Wiki.js poll failed; trying again at the next poll")
		}
		if err := sleepCtx(ctx, every); err != nil {
			return nil
		}
	}
}

type watchItem struct {
	ID          int64  `json:"id"`
	Path        string `json:"path"`
	Locale      string `json:"locale"`
	Title       string `json:"title"`
	IsPublished bool   `json:"isPublished"`
	IsPrivate   bool   `json:"isPrivate"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`

	Tags []string `json:"tags"`
}

type watch struct {
	config *Config
	client *client
	paths  []string
	locale string
	emit   func(pluginsdk.TriggerEvent) error
	// start is when the watch began, less a little slack; older changes are never reported.
	start time.Time
	// last holds the change time last seen for each page, so a change is reported once.
	last map[int64]string
}

const watchQuery = `query($limit: Int) { pages { list(limit: $limit, orderBy: UPDATED, orderByDirection: DESC) { id path locale title isPublished isPrivate createdAt updatedAt tags } } }`

func (w *watch) poll(ctx context.Context) error {
	var resp struct {
		Pages struct {
			List []watchItem `json:"list"`
		} `json:"pages"`
	}
	if err := w.client.query(ctx, watchQuery, map[string]any{"limit": watchWindow}, &resp); err != nil {
		return fmt.Errorf("listing recently changed pages: %w", err)
	}
	// Who may see a page is read again in each poll.
	var limits *limits
	if !w.config.IncludeLimited {
		var err error
		if limits, err = readLimits(ctx, w.client); err != nil {
			return err
		}
	}
	items := resp.Pages.List
	// Report oldest first.
	sort.SliceStable(items, func(i, j int) bool { return items[i].UpdatedAt < items[j].UpdatedAt })
	for _, it := range items {
		if w.last[it.ID] == it.UpdatedAt {
			continue
		}
		w.last[it.ID] = it.UpdatedAt
		t, err := time.Parse(time.RFC3339, it.UpdatedAt)
		if err != nil || !t.After(w.start) || !w.watched(&it) || limits.limited(it.Locale, it.Path, it.Tags) {
			continue
		}
		if err := w.fire(&it, t); err != nil {
			return err
		}
	}
	return nil
}

func (w *watch) watched(it *watchItem) bool {
	if w.locale != "" && it.Locale != w.locale {
		return false
	}
	if !underAny(it.Path, w.paths) {
		return false
	}
	if !it.IsPublished && !w.config.IncludeUnpublished {
		return false
	}
	return !it.IsPrivate || w.config.IncludePrivate
}

func (w *watch) fire(it *watchItem, at time.Time) error {
	id := strconv.FormatInt(it.ID, 10)
	facts := map[string]any{
		"page_id":    it.ID,
		"locale":     capFact(it.Locale),
		"path":       capFact(it.Path),
		"updated_at": capFact(it.UpdatedAt),
		"created":    w.createdSinceStart(it),
		"url":        capFact(w.config.pageURL(it.Locale, it.Path)),
	}
	if err := w.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: kindPage, Namespace: w.config.host(), Name: id},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerPageUpdated, w.config.host(), id, it.UpdatedAt),
		Detail:      oneLine(it.Title),
	}); err != nil {
		return fmt.Errorf("emitting a page_updated event: %w", err)
	}
	return nil
}

// createdSinceStart says whether the page was created after the watch started, so the change is a new page.
func (w *watch) createdSinceStart(it *watchItem) bool {
	t, err := time.Parse(time.RFC3339, it.CreatedAt)
	return err == nil && t.After(w.start)
}

// capFact cuts a value to the length a fact may have, on a character boundary, without control characters.
func capFact(s string) string {
	return capText(oneLine(s), pluginsdk.MaxTriggerFactLength)
}
