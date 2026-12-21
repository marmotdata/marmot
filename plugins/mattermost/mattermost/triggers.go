package mattermost

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The trigger watches channels and reports posts that name a keyword or mention the account. It only reads. Which channels it watches, and every parameter it takes, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerMessagePosted = "message_posted"

	conditionMention = "mention"
	conditionKeyword = "keyword"

	defaultPollSeconds = 60
	// seenFor is how long a reported post is remembered after the poll window has moved past it, so an edit that brings it back into a later answer is not reported twice.
	seenFor = 24 * time.Hour
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMessagePosted,
		Version: 1,
		Title:   "Message posted",
		Description: "Fires once for each new post in a watched channel that mentions the account or contains one of the keywords, from when the watch starts. Posts by the account itself, system messages and direct or group messages are never reported. " +
			"The post's text travels only as untrusted detail; its author travels by display name.",
		Targets:    []pluginsdk.TargetKind{kindMessage},
		Conditions: []string{conditionMention, conditionKeyword},
		Params: []pluginsdk.ToolParam{
			{Name: "channels", Description: "Channels to watch, as #name or team/#name. Each must be one the pipeline catalogs", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 130, Pattern: channelPattern},
			{Name: "keywords", Description: "Words or phrases that make a post fire, matched without regard to case", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 100},
			{Name: "mentions", Description: "Fire when a post mentions the account by @username. Defaults to true", Type: pluginsdk.ParamBool},
			{Name: "poll_seconds", Description: "How often to ask Mattermost. Defaults to 60", Type: pluginsdk.ParamInt, Min: 15, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs one trigger until ctx ends. A channel it cannot watch fails the watch before any poll, so a runner whose policy names one learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerMessagePosted {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newPostWatch(params)
	if err != nil {
		return err
	}
	w.emit = emit
	w.now = time.Now
	if s.now != nil {
		w.now = s.now
	}
	if s.tick > 0 {
		w.poll = s.tick
	}
	sv, err := s.connect(ctx, config)
	if err != nil {
		return wireError(err)
	}
	w.sv = sv
	if w.mentions {
		w.mention = regexp.MustCompile(`(?i)(^|[^a-z0-9._-])@` + regexp.QuoteMeta(sv.me.Username) + `($|[^a-z0-9_-]|\.($|\s))`)
	}
	e := &engine{config: config, sv: sv}
	for _, ref := range w.refs {
		t, ch, err := e.resolve(ctx, ref, false)
		if err != nil {
			return wireError(err)
		}
		w.channels = append(w.channels, watchedChannel{team: t.Name, ch: *ch})
	}
	return w.run(ctx)
}

type watchedChannel struct {
	team string
	ch   channel
	// since is the newest update time seen in the channel, in Unix milliseconds.
	since int64
}

// postWatch polls Mattermost for one message_posted trigger.
type postWatch struct {
	sv       *server
	emit     func(pluginsdk.TriggerEvent) error
	now      func() time.Time
	refs     []string
	keywords []string
	mentions bool
	mention  *regexp.Regexp
	poll     time.Duration
	channels []watchedChannel
	// start is when the watch began; older posts are never reported.
	start int64
	// seen holds the posts already reported, by ID, with their creation time.
	seen  map[string]int64
	names map[string]string
}

func newPostWatch(params map[string]any) (*postWatch, error) {
	req := pluginsdk.ToolRequest{Params: params}
	refs, _ := params["channels"].([]string)
	if len(refs) == 0 {
		return nil, status.Error(codes.InvalidArgument, "channels: name at least one channel to watch")
	}
	w := &postWatch{refs: refs, mentions: true, poll: defaultPollSeconds * time.Second, seen: map[string]int64{}, names: map[string]string{}}
	if v, ok := params["mentions"].(bool); ok {
		w.mentions = v
	}
	if n, ok := req.IntParam("poll_seconds"); ok {
		w.poll = time.Duration(n) * time.Second
	}
	if kw, ok := params["keywords"].([]string); ok {
		for _, k := range kw {
			if k = strings.ToLower(oneLine(k)); k != "" {
				w.keywords = append(w.keywords, k)
			}
		}
	}
	if !w.mentions && len(w.keywords) == 0 {
		return nil, status.Error(codes.InvalidArgument, "keywords: give at least one keyword, or leave mentions on")
	}
	return w, nil
}

func (w *postWatch) run(ctx context.Context) error {
	w.start = w.now().UnixMilli()
	for i := range w.channels {
		w.channels[i].since = w.start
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
			log.Warn().Err(err).Msg("Mattermost poll failed; trying again at the next poll")
		}
	}
}

type postList struct {
	Order []string        `json:"order"`
	Posts map[string]post `json:"posts"`
}

func (w *postWatch) pollOnce(ctx context.Context) error {
	for i := range w.channels {
		wc := &w.channels[i]
		var list postList
		if err := w.sv.c.get(ctx, "/channels/"+url.PathEscape(wc.ch.ID)+"/posts", url.Values{"since": {strconv.FormatInt(wc.since, 10)}}, &list); err != nil {
			return fmt.Errorf("reading the posts of %s/#%s: %w", wc.team, wc.ch.Name, err)
		}
		// Mattermost lists newest first; report oldest first.
		for j := len(list.Order) - 1; j >= 0; j-- {
			p, ok := list.Posts[list.Order[j]]
			if !ok {
				continue
			}
			wc.since = max(wc.since, p.UpdateAt, p.CreateAt)
			if err := w.consider(ctx, wc, &p); err != nil {
				return err
			}
		}
	}
	w.forget()
	return nil
}

// consider reports a post once, when it is new, by someone else and names a keyword or the account.
func (w *postWatch) consider(ctx context.Context, wc *watchedChannel, p *post) error {
	if _, done := w.seen[p.ID]; done || p.CreateAt < w.start || p.DeleteAt > 0 || p.Type != "" || p.UserID == w.sv.me.ID || p.ChannelID != wc.ch.ID {
		return nil
	}
	condition, keyword := "", ""
	if w.mention != nil && w.mention.MatchString(p.Message) {
		condition = conditionMention
	} else {
		text := strings.ToLower(p.Message)
		for _, k := range w.keywords {
			if strings.Contains(text, k) {
				condition, keyword = conditionKeyword, k
				break
			}
		}
	}
	if condition == "" {
		return nil
	}
	w.seen[p.ID] = p.CreateAt
	facts := map[string]any{
		"condition":  condition,
		"team":       wc.team,
		"channel":    "#" + wc.ch.Name,
		"channel_id": wc.ch.ID,
		"post_id":    p.ID,
		"reply":      p.RootID != "",
	}
	if keyword != "" {
		facts["keyword"] = capText(keyword, pluginsdk.MaxTriggerFactLength)
	}
	if p.RootID != "" {
		facts["root_id"] = p.RootID
	}
	if author := w.author(ctx, p.UserID); author != "" {
		facts["author"] = capText(author, pluginsdk.MaxTriggerFactLength)
	}
	return w.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: wc.team + "/" + wc.ch.Name, Name: p.ID},
		Facts:       facts,
		ObservedAt:  time.UnixMilli(p.CreateAt),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMessagePosted, p.ID),
		Detail:      p.Message,
	})
}

// author is a post's author's display name, looked up once per person. A lookup that fails leaves the name out rather than the event.
func (w *postWatch) author(ctx context.Context, id string) string {
	if n, ok := w.names[id]; ok {
		return n
	}
	var u user
	if err := w.sv.c.get(ctx, "/users/"+url.PathEscape(id), nil, &u); err != nil {
		log.Warn().Err(err).Msg("Could not read a post author's name")
		return ""
	}
	w.names[id] = u.displayName()
	return w.names[id]
}

// forget drops reported posts older than any poll window can bring back.
func (w *postWatch) forget() {
	cutoff := w.now().Add(-seenFor).UnixMilli()
	for id, at := range w.seen {
		if at < cutoff {
			delete(w.seen, id)
		}
	}
}
