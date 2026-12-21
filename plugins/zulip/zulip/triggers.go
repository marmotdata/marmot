package zulip

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

// The trigger watches channels and reports messages that name a keyword or mention the bot. It only reads. Which channels it watches, and every parameter it takes, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerMessagePosted = "message_posted"

	conditionMention = "mention"
	conditionKeyword = "keyword"

	defaultPollSeconds = 60
	// pageSize is how many messages one poll asks for at a time, and maxPages how many pages one poll of a channel reads before it waits for the next.
	pageSize = 100
	maxPages = 10
	// seenFor is how long a reported message is remembered.
	seenFor = 24 * time.Hour
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMessagePosted,
		Version: 1,
		Title:   "Message posted",
		Description: "Fires once for each new message in a watched channel that mentions the bot or contains one of the keywords, from when the watch starts. Messages by the bot itself and direct messages are never reported. " +
			"The message's text travels only as untrusted detail; its author travels by display name.",
		Targets:    []pluginsdk.TargetKind{kindMessage},
		Conditions: []string{conditionMention, conditionKeyword},
		Params: []pluginsdk.ToolParam{
			{Name: "channels", Description: "Channels to watch, as #name. Each must be one the pipeline catalogs", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 241, Pattern: channelPattern},
			{Name: "keywords", Description: "Words or phrases that make a message fire, matched without regard to case", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 100},
			{Name: "mentions", Description: "Fire when a message mentions the bot, by name or through a group it is in. Defaults to true", Type: pluginsdk.ParamBool},
			{Name: "poll_seconds", Description: "How often to ask Zulip. Defaults to 60", Type: pluginsdk.ParamInt, Min: 15, Max: 600},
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
	w, err := newMessageWatch(params)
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
	e := &engine{config: config, sv: sv}
	for _, ref := range w.refs {
		ch, err := e.resolve(ctx, ref, false)
		if err != nil {
			return wireError(err)
		}
		w.channels = append(w.channels, watchedChannel{ch: *ch})
	}
	return w.run(ctx)
}

type watchedChannel struct {
	ch subscription
	// anchor is the newest message ID seen in the channel.
	anchor int64
}

// messageWatch polls Zulip for one message_posted trigger.
type messageWatch struct {
	sv       *server
	emit     func(pluginsdk.TriggerEvent) error
	now      func() time.Time
	refs     []string
	keywords []string
	mentions bool
	poll     time.Duration
	channels []watchedChannel
	// start is when the watch began, in Unix seconds; older messages are never reported.
	start int64
	// seen holds the messages already reported, by ID, with their timestamp.
	seen map[int64]int64
}

func newMessageWatch(params map[string]any) (*messageWatch, error) {
	req := pluginsdk.ToolRequest{Params: params}
	refs, _ := params["channels"].([]string)
	if len(refs) == 0 {
		return nil, status.Error(codes.InvalidArgument, "channels: name at least one channel to watch")
	}
	w := &messageWatch{refs: refs, mentions: true, poll: defaultPollSeconds * time.Second, seen: map[int64]int64{}}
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

func (w *messageWatch) run(ctx context.Context) error {
	w.start = w.now().Unix()
	// The newest message in each channel when the watch starts is where polling begins.
	for i := range w.channels {
		list, err := w.fetch(ctx, &w.channels[i], "newest", 1, 0)
		if err != nil {
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			return err
		}
		for _, m := range list.Messages {
			w.channels[i].anchor = max(w.channels[i].anchor, m.ID)
		}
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
			// A key that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Zulip poll failed; trying again at the next poll")
		}
	}
}

type messageList struct {
	FoundNewest bool      `json:"found_newest"`
	Messages    []message `json:"messages"`
}

// fetch reads messages in one channel around an anchor, as raw markdown. The narrow names the channel, so a direct message can never be in the answer.
func (w *messageWatch) fetch(ctx context.Context, wc *watchedChannel, anchor string, before, after int) (*messageList, error) {
	narrow, _ := json.Marshal([]map[string]any{{"operator": "channel", "operand": wc.ch.StreamID}}) // always encodes
	q := url.Values{
		"anchor":         {anchor},
		"num_before":     {strconv.Itoa(before)},
		"num_after":      {strconv.Itoa(after)},
		"narrow":         {string(narrow)},
		"apply_markdown": {"false"},
	}
	if anchor != "newest" {
		q.Set("include_anchor", "false")
	}
	var list messageList
	if err := w.sv.c.get(ctx, "/messages", q, &list); err != nil {
		return nil, fmt.Errorf("reading the messages of #%s: %w", wc.ch.Name, err)
	}
	return &list, nil
}

func (w *messageWatch) pollOnce(ctx context.Context) error {
	for i := range w.channels {
		wc := &w.channels[i]
		for page := 0; page < maxPages; page++ {
			list, err := w.fetch(ctx, wc, strconv.FormatInt(wc.anchor, 10), 0, pageSize)
			if err != nil {
				return err
			}
			slices.SortFunc(list.Messages, func(a, b message) int { return cmp.Compare(a.ID, b.ID) })
			for j := range list.Messages {
				m := &list.Messages[j]
				if m.ID <= wc.anchor {
					continue
				}
				wc.anchor = m.ID
				if err := w.consider(wc, m); err != nil {
					return err
				}
			}
			if list.FoundNewest || len(list.Messages) == 0 {
				break
			}
		}
	}
	w.forget()
	return nil
}

// consider reports a message once, when it is new, by someone else and names a keyword or the bot.
func (w *messageWatch) consider(wc *watchedChannel, m *message) error {
	if _, done := w.seen[m.ID]; done || m.Timestamp < w.start || (m.Type != "stream" && m.Type != "channel") || m.StreamID != wc.ch.StreamID || m.SenderID == w.sv.me.UserID {
		return nil
	}
	condition, keyword := "", ""
	if w.mentions && slices.Contains(m.Flags, "mentioned") {
		condition = conditionMention
	} else {
		text := strings.ToLower(m.Content)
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
	w.seen[m.ID] = m.Timestamp
	id := strconv.FormatInt(m.ID, 10)
	facts := map[string]any{
		"condition":  condition,
		"channel":    "#" + wc.ch.Name,
		"channel_id": strconv.FormatInt(wc.ch.StreamID, 10),
		"message_id": id,
	}
	if t := capText(oneLine(m.Subject), pluginsdk.MaxTriggerFactLength); t != "" {
		facts["topic"] = t
	}
	if keyword != "" {
		facts["keyword"] = capText(keyword, pluginsdk.MaxTriggerFactLength)
	}
	if author := oneLine(m.SenderFullName); author != "" {
		facts["author"] = capText(author, pluginsdk.MaxTriggerFactLength)
	}
	return w.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: wc.ch.Name, Name: id},
		Facts:       facts,
		ObservedAt:  time.Unix(m.Timestamp, 0),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMessagePosted, id),
		Detail:      m.Content,
	})
}

// forget drops reported messages older than the watch could see again.
func (w *messageWatch) forget() {
	cutoff := w.now().Add(-seenFor).Unix()
	for id, at := range w.seen {
		if at < cutoff {
			delete(w.seen, id)
		}
	}
}
