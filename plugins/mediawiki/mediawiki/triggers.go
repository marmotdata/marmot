package mediawiki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// One trigger reads the wiki's recent changes: page_changed reports each page created or edited after the watch starts in the namespaces or categories a runner's policy names. It follows list=recentchanges from the last change it saw, by timestamp, and drops changes it already reported by their recent-change ID. It only reads. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerPageChanged  = "page_changed"
	conditionCreated    = "page_created"
	conditionEdited     = "page_edited"
	defaultWatchMinutes = 5
	maxWatchMinutes     = 1440
	// maxWatchBatches bounds how far one poll reads a busy wiki's changes; the rest are read at the next poll.
	maxWatchBatches = 20
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerPageChanged, Version: 1, Title: "Page created or edited",
		Description: "Fires once for each page created or edited, after the watch starts, in the namespaces or categories named. User pages are never watched, and talk pages only through namespaces. Pages only some may read are left out unless the config includes them. Reads the wiki's recent changes every interval_minutes; the edit summary is in the event's untrusted detail.",
		Targets:     []pluginsdk.TargetKind{kindPage},
		Conditions:  []string{conditionCreated, conditionEdited},
		Params: []pluginsdk.ToolParam{
			{Name: "namespaces", Description: "IDs of the namespaces to watch, such as 0 for the main namespace", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 6, Pattern: `[0-9]{1,6}`},
			{Name: "categories", Description: "Names of the categories whose pages to watch, without the namespace prefix", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 255, Pattern: titleChars},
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
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	rawNS, _ := params["namespaces"].([]string)
	categories, _ := params["categories"].([]string)
	if len(rawNS) == 0 && len(categories) == 0 {
		return status.Error(codes.InvalidArgument, "page_changed needs at least one namespace or category")
	}
	var namespaces []int
	for _, raw := range rawNS {
		id, err := strconv.Atoi(raw)
		if err != nil {
			return status.Error(codes.InvalidArgument, fmt.Sprintf("%q is not a namespace ID", raw))
		}
		if why := forbiddenNamespace(id); why != "" {
			return status.Error(codes.InvalidArgument, fmt.Sprintf("namespace %d cannot be watched: %s", id, why))
		}
		namespaces = append(namespaces, id)
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	c := s.client(config, userAgentBase+" triggers")
	st, err := readSite(ctx, c, config.URL)
	if err != nil {
		return err
	}
	l, err := s.limits(ctx, config, c)
	if err != nil {
		return wireError(err)
	}
	w := &watch{client: c, site: st, limits: l, namespaces: namespaces, emit: emit}
	for _, name := range categories {
		w.categories = append(w.categories, st.categoryName(name))
	}
	for {
		if err := w.poll(ctx); err != nil {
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

type change struct {
	Type          string `json:"type"`
	NS            int    `json:"ns"`
	Title         string `json:"title"`
	PageID        int64  `json:"pageid"`
	RevID         int64  `json:"revid"`
	RCID          int64  `json:"rcid"`
	User          string `json:"user"`
	Anon          bool   `json:"anon"`
	Temp          bool   `json:"temp"`
	UserHidden    bool   `json:"userhidden"`
	Bot           bool   `json:"bot"`
	Minor         bool   `json:"minor"`
	Comment       string `json:"comment"`
	CommentHidden bool   `json:"commenthidden"`
	Timestamp     string `json:"timestamp"`
}

type watch struct {
	client     *client
	site       *site
	limits     *limits
	namespaces []int
	categories []string
	// started is set once the first poll has recorded where the feed stands.
	started bool
	// mark is the timestamp of the latest change seen, and lastRCID its recent-change ID: changes at or before it were seen.
	mark     string
	lastRCID int64
	emit     func(pluginsdk.TriggerEvent) error
}

func fatal(err error) bool {
	return denied(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// watched says whether a change's namespace can fire: a listed namespace, or with categories any namespace but user and talk ones, which categories then narrow.
func (w *watch) watchedNamespace(ns int) bool {
	if forbiddenNamespace(ns) != "" {
		return false
	}
	if slices.Contains(w.namespaces, ns) {
		return true
	}
	return len(w.categories) > 0 && ns%2 == 0
}

// poll reads the changes since the mark and fires once for each change to a watched page. A read that fails is logged and tried again at the next poll, except when the wiki refuses the credentials, which polling again will not fix.
func (w *watch) poll(ctx context.Context) error {
	if !w.started {
		if err := w.start(ctx); err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Msg("Could not read the wiki's recent changes; trying again at the next poll")
			return ctx.Err()
		}
		w.started = true
		return ctx.Err()
	}
	changes, err := w.read(ctx)
	if err != nil {
		if fatal(err) {
			return err
		}
		log.Warn().Err(err).Msg("Could not read the wiki's recent changes; trying again at the next poll")
		return ctx.Err()
	}
	var fresh []change
	for _, ch := range changes {
		if ch.RCID <= w.lastRCID {
			continue
		}
		if ch.Timestamp > w.mark {
			w.mark = ch.Timestamp
		}
		w.lastRCID = max(w.lastRCID, ch.RCID)
		if ch.PageID == 0 || !w.watchedNamespace(ch.NS) {
			continue
		}
		fresh = append(fresh, ch)
	}
	inCategory, err := w.categorized(ctx, fresh)
	if err != nil {
		if fatal(err) {
			return err
		}
		log.Warn().Err(err).Msg("Could not read the categories of changed pages; their changes are skipped")
	}
	var titles []string
	for _, ch := range fresh {
		if !slices.Contains(titles, ch.Title) {
			titles = append(titles, ch.Title)
		}
	}
	limited, err := w.limits.limited(ctx, titles)
	if err != nil {
		if fatal(err) {
			return err
		}
		log.Warn().Err(err).Msg("Could not read who may see the changed pages; their changes are skipped")
		return ctx.Err()
	}
	for _, ch := range fresh {
		if limited[ch.Title] {
			continue
		}
		if !slices.Contains(w.namespaces, ch.NS) && !inCategory[ch.PageID] {
			continue
		}
		if err := w.fire(&ch); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// start records where the feed stands, so only later changes fire.
func (w *watch) start(ctx context.Context) error {
	var out struct {
		Query struct {
			RecentChanges []change `json:"recentchanges"`
		} `json:"query"`
	}
	if err := w.client.get(ctx, url.Values{"action": {"query"}, "list": {"recentchanges"}, "rcdir": {"older"}, "rclimit": {"1"}, "rcprop": {"ids|timestamp"}}, &out); err != nil {
		return err
	}
	if len(out.Query.RecentChanges) > 0 {
		w.mark = out.Query.RecentChanges[0].Timestamp
		w.lastRCID = out.Query.RecentChanges[0].RCID
	}
	return nil
}

// read lists edits and page creations from the mark on, oldest first.
func (w *watch) read(ctx context.Context) ([]change, error) {
	params := url.Values{
		"list":    {"recentchanges"},
		"rcdir":   {"newer"},
		"rctype":  {"edit|new"},
		"rcprop":  {"title|ids|timestamp|user|comment|flags"},
		"rclimit": {"100"},
	}
	if w.mark != "" {
		params.Set("rcstart", w.mark)
	}
	// Without categories the wiki filters by namespace itself.
	if len(w.categories) == 0 {
		parts := make([]string, len(w.namespaces))
		for i, id := range w.namespaces {
			parts[i] = strconv.Itoa(id)
		}
		params.Set("rcnamespace", strings.Join(parts, "|"))
	}
	var out []change
	batches := 0
	stop := errors.New("enough for one poll")
	err := w.client.query(ctx, params, func(raw json.RawMessage) error {
		var q struct {
			RecentChanges []change `json:"recentchanges"`
		}
		if err := json.Unmarshal(raw, &q); err != nil {
			return fmt.Errorf("decoding recent changes: %w", err)
		}
		out = append(out, q.RecentChanges...)
		batches++
		if batches >= maxWatchBatches {
			return stop
		}
		return nil
	})
	if err != nil && err != stop {
		return nil, err
	}
	return out, nil
}

// categorized returns which changed pages are in a watched category now.
func (w *watch) categorized(ctx context.Context, changes []change) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(w.categories) == 0 {
		return out, nil
	}
	var ids []string
	for _, ch := range changes {
		if !slices.Contains(w.namespaces, ch.NS) {
			id := strconv.FormatInt(ch.PageID, 10)
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	cats := make([]string, len(w.categories))
	for i, c := range w.categories {
		cats[i] = w.site.categoryTitle(c)
	}
	for len(ids) > 0 {
		n := min(batchSize, len(ids))
		set := newPageSet()
		if err := w.client.query(ctx, url.Values{"pageids": {strings.Join(ids[:n], "|")}, "prop": {"categories"}, "clcategories": {strings.Join(cats, "|")}, "cllimit": {"max"}}, set.add); err != nil {
			return out, err
		}
		for _, p := range set.list() {
			if len(p.Categories) > 0 {
				out[p.PageID] = true
			}
		}
		ids = ids[n:]
	}
	return out, nil
}

// fire reports one change to a watched page.
func (w *watch) fire(ch *change) error {
	condition := conditionEdited
	if ch.Type == "new" {
		condition = conditionCreated
	}
	facts := map[string]any{
		"condition":    condition,
		"namespace_id": int64(ch.NS),
		"page_id":      ch.PageID,
		"revision_id":  ch.RevID,
		"title":        capFact(ch.Title),
		"timestamp":    ch.Timestamp,
		"url":          capFact(w.site.pageURL(ch.Title)),
		"minor":        ch.Minor,
		"bot":          ch.Bot,
	}
	if !ch.Anon && !ch.Temp && !ch.UserHidden && oneLine(ch.User) != "" {
		facts["user"] = capFact(ch.User)
	}
	observed, err := time.Parse(time.RFC3339, ch.Timestamp)
	if err != nil {
		observed = time.Now().UTC()
	}
	detail := ""
	if !ch.CommentHidden {
		detail = stripControl(ch.Comment)
	}
	pageID := strconv.FormatInt(ch.PageID, 10)
	if err := w.emit(pluginsdk.TriggerEvent{
		Trigger:     triggerPageChanged,
		Target:      pluginsdk.TriggerTarget{Kind: kindPage, Namespace: strconv.Itoa(ch.NS), Name: pageID},
		Facts:       facts,
		ObservedAt:  observed,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerPageChanged, pageID, strconv.FormatInt(ch.RevID, 10)),
		Detail:      detail,
	}); err != nil {
		return fmt.Errorf("emitting a page_changed event: %w", err)
	}
	return nil
}

// capFact cuts a value to the length a fact may have, on a character boundary, without control characters.
func capFact(s string) string {
	return capText(oneLine(s), pluginsdk.MaxTriggerFactLength)
}
