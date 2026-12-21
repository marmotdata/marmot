package discord

import (
	"context"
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
	// historyPage is how many messages one history call asks for, Discord's most, and maxHistoryPages how many pages one poll of a channel reads before it waits for the next.
	historyPage     = 100
	maxHistoryPages = 10
	// discordEpoch is the first millisecond of 2015, from which a snowflake counts its time.
	discordEpoch = 1420070400000
)

// Message types the trigger reads: a plain message and a reply. Joins, pins, boosts and the like are left out.
const (
	msgDefault = 0
	msgReply   = 19
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMessagePosted,
		Version: 1,
		Title:   "Message posted",
		Description: "Fires once for each new message in a watched channel that mentions the bot or contains one of the keywords, from when the watch starts. Messages by the bot itself, server events such as joins and direct messages are never reported. " +
			"The message's text travels only as untrusted detail; its author travels by display name.",
		Targets:    []pluginsdk.TargetKind{kindMessage},
		Conditions: []string{conditionMention, conditionKeyword},
		Params: []pluginsdk.ToolParam{
			{Name: "channels", Description: "Text or announcement channels to watch, as #name. Each must be one the pipeline catalogs", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 101, Pattern: channelPattern},
			{Name: "keywords", Description: "Words or phrases that make a message fire, matched without regard to case. Needs the bot's Message Content intent", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 100},
			{Name: "mentions", Description: "Fire when a message mentions the bot. Defaults to true", Type: pluginsdk.ParamBool},
			{Name: "poll_seconds", Description: "How often to ask Discord. Defaults to 60", Type: pluginsdk.ParamInt, Min: 15, Max: 600},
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
	e, err := s.engine(rawConfig, "")
	if err != nil {
		return wireError(err)
	}
	w, err := newMessageWatch(params)
	if err != nil {
		return err
	}
	w.emit = emit
	w.c = e.c
	if s.tick > 0 {
		w.poll = s.tick
	}
	var me struct {
		ID string `json:"id"`
	}
	if err := e.c.call(ctx, "GET", "/users/@me", nil, &me); err != nil {
		return wireError(fmt.Errorf("reading the bot's identity: %w", err))
	}
	w.botID = me.ID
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
	ch channel
	// after is the id of the newest message seen in the channel, the cursor the next poll reads after.
	after uint64
}

// messageWatch polls Discord for one message_posted trigger.
type messageWatch struct {
	c        *client
	emit     func(pluginsdk.TriggerEvent) error
	botID    string
	refs     []string
	keywords []string
	mentions bool
	poll     time.Duration
	channels []watchedChannel
}

func newMessageWatch(params map[string]any) (*messageWatch, error) {
	req := pluginsdk.ToolRequest{Params: params}
	refs, _ := params["channels"].([]string)
	if len(refs) == 0 {
		return nil, status.Error(codes.InvalidArgument, "channels: name at least one channel to watch")
	}
	w := &messageWatch{refs: refs, mentions: true, poll: defaultPollSeconds * time.Second}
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

// endsWatch reports whether an error means the bot can no longer read the channel, which ends the watch.
func endsWatch(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden || s == http.StatusNotFound
}

// postedMessage is the part of a channel message the trigger reads.
type postedMessage struct {
	ID        string `json:"id"`
	ChannelID string `json:"channel_id"`
	Type      int    `json:"type"`
	Content   string `json:"content"`
	Author    struct {
		ID         string `json:"id"`
		Username   string `json:"username"`
		GlobalName string `json:"global_name"`
	} `json:"author"`
	Mentions []mentionedUser `json:"mentions"`
}

// mentionedUser is a user a message mentions; only the id is read.
type mentionedUser struct {
	ID string `json:"id"`
}

// snowflakeFor is the smallest snowflake for a time, the cursor an empty channel starts from.
func snowflakeFor(t time.Time) uint64 {
	ms := t.UnixMilli() - discordEpoch
	if ms < 0 {
		return 0
	}
	return uint64(ms) << 22
}

// snowflakeTime is when a snowflake was made.
func snowflakeTime(id uint64) time.Time {
	return time.UnixMilli(int64(id>>22) + discordEpoch).UTC()
}

func (w *messageWatch) run(ctx context.Context) error {
	// The newest message in each channel when the watch starts is where polling begins; it and anything older is never reported. An empty channel starts from now.
	for i := range w.channels {
		wc := &w.channels[i]
		wc.after = snowflakeFor(time.Now())
		list, err := w.fetch(ctx, wc, 0, 1)
		if err != nil {
			if endsWatch(err) {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			return err
		}
		for _, m := range list {
			if id, err := strconv.ParseUint(m.ID, 10, 64); err == nil {
				wc.after = id
			}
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
			// A token or channel the bot can no longer read ends the watch; anything else is retried on the next poll.
			if endsWatch(err) {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Discord poll failed; trying again at the next poll")
		}
	}
}

// fetch reads up to limit messages of a channel after a message id, or the newest ones when after is zero. The channel id is one the watch resolved in the server, so a direct message can never be in the answer.
func (w *messageWatch) fetch(ctx context.Context, wc *watchedChannel, after uint64, limit int) ([]postedMessage, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if after > 0 {
		q.Set("after", strconv.FormatUint(after, 10))
	}
	var out []postedMessage
	if err := w.c.call(ctx, "GET", "/channels/"+wc.ch.ID+"/messages?"+q.Encode(), nil, &out); err != nil {
		if statusOf(err) == http.StatusForbidden {
			return nil, fmt.Errorf("reading the messages of #%s needs the View Channels and Read Message History permissions there: %w", wc.ch.Name, err)
		}
		return nil, fmt.Errorf("reading the messages of #%s: %w", wc.ch.Name, err)
	}
	return out, nil
}

func (w *messageWatch) pollOnce(ctx context.Context) error {
	for i := range w.channels {
		wc := &w.channels[i]
		for page := 0; page < maxHistoryPages; page++ {
			list, err := w.fetch(ctx, wc, wc.after, historyPage)
			if err != nil {
				return err
			}
			type keyed struct {
				m  *postedMessage
				id uint64
			}
			var fresh []keyed
			for j := range list {
				id, err := strconv.ParseUint(list[j].ID, 10, 64)
				if err != nil || id <= wc.after {
					continue
				}
				fresh = append(fresh, keyed{&list[j], id})
			}
			// Discord answers newest first; ids grow with time, so sorting by id reports them in the order they were posted.
			slices.SortFunc(fresh, func(a, b keyed) int {
				switch {
				case a.id < b.id:
					return -1
				case a.id > b.id:
					return 1
				}
				return 0
			})
			for _, k := range fresh {
				// The cursor moves past each message before it is considered, so a message is never reported twice.
				wc.after = k.id
				if err := w.consider(wc, k.m, snowflakeTime(k.id)); err != nil {
					return err
				}
			}
			if len(list) < historyPage {
				break
			}
		}
	}
	return nil
}

// consider reports a message once, when it is by someone else, a plain message or a reply, and names a keyword or the bot.
func (w *messageWatch) consider(wc *watchedChannel, m *postedMessage, at time.Time) error {
	if (m.Type != msgDefault && m.Type != msgReply) || m.Author.ID == w.botID || (m.ChannelID != "" && m.ChannelID != wc.ch.ID) {
		return nil
	}
	condition, keyword := "", ""
	if w.mentions && slices.Contains(m.Mentions, mentionedUser{ID: w.botID}) {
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
	facts := map[string]any{
		"condition":  condition,
		"channel":    "#" + wc.ch.Name,
		"channel_id": wc.ch.ID,
		"message_id": m.ID,
	}
	if keyword != "" {
		facts["keyword"] = capText(keyword, pluginsdk.MaxTriggerFactLength)
	}
	author := oneLine(m.Author.GlobalName)
	if author == "" {
		author = oneLine(m.Author.Username)
	}
	if author != "" {
		facts["author"] = capText(author, pluginsdk.MaxTriggerFactLength)
	}
	return w.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: namespace(&wc.ch), Name: m.ID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMessagePosted, m.ID),
		Detail:      capText(m.Content, pluginsdk.MaxTriggerDetail),
	})
}

// namespace names a channel in an event's target: its name, or its id when the name is not plain ASCII, which a target must be.
func namespace(ch *channel) string {
	if ch.Name == "" || len(ch.Name) > 80 {
		return ch.ID
	}
	for _, r := range ch.Name {
		if r <= ' ' || r > '~' {
			return ch.ID
		}
	}
	return ch.Name
}
