package slack

import (
	"context"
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

// The trigger watches channels and reports messages that name a keyword or mention the app. It only reads. Which channels it watches, and every parameter it takes, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerMessagePosted = "message_posted"

	conditionMention = "mention"
	conditionKeyword = "keyword"

	defaultPollSeconds = 60
	// historyPage is how many messages one history call asks for, and maxHistoryPages how many pages one poll of a channel reads before it waits for the next.
	historyPage     = 100
	maxHistoryPages = 10
	// seenFor is how long a reported or skipped message is remembered.
	seenFor = 24 * time.Hour
)

// reported are the message subtypes the trigger reads: people's messages, other apps' messages, messages with files and thread replies sent to the channel. Joins, topic changes and the like are left out.
var reported = []string{"", "bot_message", "file_share", "me_message", "thread_broadcast"}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMessagePosted,
		Version: 1,
		Title:   "Message posted",
		Description: "Fires once for each new message in a watched channel that mentions the app or contains one of the keywords, from when the watch starts. Messages by the app itself, channel events such as joins, replies kept inside a thread and direct messages are never reported. " +
			"The message's text travels only as untrusted detail; its author travels by display name when Slack gives one.",
		Targets:    []pluginsdk.TargetKind{kindMessage},
		Conditions: []string{conditionMention, conditionKeyword},
		Params: []pluginsdk.ToolParam{
			{Name: "channels", Description: "Channels to watch, as #name. Each must be one the pipeline catalogs", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 81, Pattern: channelPattern},
			{Name: "keywords", Description: "Words or phrases that make a message fire, matched without regard to case", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 100},
			{Name: "mentions", Description: "Fire when a message mentions the app. Defaults to true", Type: pluginsdk.ParamBool},
			{Name: "poll_seconds", Description: "How often to ask Slack. Defaults to 60", Type: pluginsdk.ParamInt, Min: 15, Max: 600},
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
	id, err := whoAmI(ctx, e.c)
	if err != nil {
		return wireError(fmt.Errorf("reading the app's identity: %w", err))
	}
	w.userID, w.botID = id.UserID, id.BotID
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
	// oldest is the ts of the newest message seen in the channel, the cursor the next poll reads after.
	oldest string
}

// messageWatch polls Slack for one message_posted trigger.
type messageWatch struct {
	c        *client
	emit     func(pluginsdk.TriggerEvent) error
	userID   string
	botID    string
	refs     []string
	keywords []string
	mentions bool
	poll     time.Duration
	channels []watchedChannel
	// seen holds the messages already considered, by channel and ts, with when they were posted.
	seen map[string]time.Time
}

func newMessageWatch(params map[string]any) (*messageWatch, error) {
	req := pluginsdk.ToolRequest{Params: params}
	refs, _ := params["channels"].([]string)
	if len(refs) == 0 {
		return nil, status.Error(codes.InvalidArgument, "channels: name at least one channel to watch")
	}
	w := &messageWatch{refs: refs, mentions: true, poll: defaultPollSeconds * time.Second, seen: map[string]time.Time{}}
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

// endsWatch reports whether an error means the token can no longer read, which ends the watch.
func endsWatch(err error) bool {
	switch codeOf(err) {
	case "not_authed", "invalid_auth", "account_inactive", "token_revoked", "missing_scope", "not_in_channel", "channel_not_found":
		return true
	}
	return false
}

// slackMessage is the part of a message in a channel's history the trigger reads.
type slackMessage struct {
	TS      string `json:"ts"`
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	User    string `json:"user"`
	BotID   string `json:"bot_id"`
	Text    string `json:"text"`
	// Username is what an app's message is posted as.
	Username string `json:"username"`
	Profile  *struct {
		DisplayName string `json:"display_name"`
		RealName    string `json:"real_name"`
	} `json:"user_profile"`
}

// tsTime reads a message's ts, seconds and microseconds since the epoch, as a time.
func tsTime(ts string) (time.Time, bool) {
	sec, frac, _ := strings.Cut(ts, ".")
	s, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || s <= 0 {
		return time.Time{}, false
	}
	var us int64
	if frac != "" {
		f := (frac + "000000")[:6]
		if us, err = strconv.ParseInt(f, 10, 64); err != nil {
			return time.Time{}, false
		}
	}
	return time.Unix(s, us*1000).UTC(), true
}

// tsAfter reports whether ts a is later than ts b. Both are fixed-width microsecond stamps, so comparing their times is exact.
func tsAfter(a, b string) bool {
	ta, okA := tsTime(a)
	tb, okB := tsTime(b)
	return okA && (!okB || ta.After(tb))
}

func (w *messageWatch) run(ctx context.Context) error {
	// The newest message in each channel when the watch starts is where polling begins; it and anything older is never reported. An empty channel starts from now.
	for i := range w.channels {
		wc := &w.channels[i]
		wc.oldest = fmt.Sprintf("%d.000000", time.Now().Unix())
		list, _, err := w.fetch(ctx, wc, "", 1, "")
		if err != nil {
			if endsWatch(err) {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			return err
		}
		for _, m := range list {
			if t, ok := tsTime(m.TS); ok {
				wc.oldest = m.TS
				w.seen[wc.ch.ID+"/"+m.TS] = t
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
			// A token that stops working ends the watch; anything else is retried on the next poll.
			if endsWatch(err) {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Slack poll failed; trying again at the next poll")
		}
	}
}

// fetch reads one page of a channel's history after oldest, newest first. conversations.history takes a channel id the watch resolved, so a direct message can never be in the answer.
func (w *messageWatch) fetch(ctx context.Context, wc *watchedChannel, oldest string, limit int, cursor string) ([]slackMessage, string, error) {
	q := url.Values{"channel": {wc.ch.ID}, "limit": {strconv.Itoa(limit)}}
	if oldest != "" {
		q.Set("oldest", oldest)
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var out struct {
		Messages []slackMessage `json:"messages"`
		HasMore  bool           `json:"has_more"`
		Meta     struct {
			NextCursor string `json:"next_cursor"`
		} `json:"response_metadata"`
	}
	if err := w.c.get(ctx, "conversations.history", q, &out); err != nil {
		if codeOf(err) == "missing_scope" {
			return nil, "", fmt.Errorf("reading the messages of #%s needs the channels:history scope, and groups:history for a private channel: %w", wc.ch.Name, err)
		}
		return nil, "", fmt.Errorf("reading the messages of #%s: %w", wc.ch.Name, err)
	}
	next := ""
	if out.HasMore {
		next = out.Meta.NextCursor
	}
	return out.Messages, next, nil
}

func (w *messageWatch) pollOnce(ctx context.Context) error {
	for i := range w.channels {
		wc := &w.channels[i]
		var batch []slackMessage
		cursor := ""
		for page := 0; page < maxHistoryPages; page++ {
			list, next, err := w.fetch(ctx, wc, wc.oldest, historyPage, cursor)
			if err != nil {
				return err
			}
			batch = append(batch, list...)
			if cursor = next; cursor == "" {
				break
			}
		}
		type dated struct {
			m *slackMessage
			t time.Time
		}
		var fresh []dated
		for j := range batch {
			m := &batch[j]
			t, ok := tsTime(m.TS)
			key := wc.ch.ID + "/" + m.TS
			if _, done := w.seen[key]; done || !ok || !tsAfter(m.TS, wc.oldest) {
				continue
			}
			w.seen[key] = t
			fresh = append(fresh, dated{m, t})
		}
		slices.SortStableFunc(fresh, func(a, b dated) int { return a.t.Compare(b.t) })
		for _, d := range fresh {
			if tsAfter(d.m.TS, wc.oldest) {
				wc.oldest = d.m.TS
			}
			if err := w.consider(wc, d.m, d.t); err != nil {
				return err
			}
		}
	}
	w.forget()
	return nil
}

// mentionsApp reports whether a message mentions the app's bot user, written by Slack as <@U123> or <@U123|name>.
func (w *messageWatch) mentionsApp(text string) bool {
	return w.userID != "" && (strings.Contains(text, "<@"+w.userID+">") || strings.Contains(text, "<@"+w.userID+"|"))
}

// consider reports a message once, when it is by someone else, of a subtype people post, and names a keyword or the app.
func (w *messageWatch) consider(wc *watchedChannel, m *slackMessage, at time.Time) error {
	if !slices.Contains(reported, m.Subtype) || (m.Type != "" && m.Type != "message") || (w.userID != "" && m.User == w.userID) || (w.botID != "" && m.BotID == w.botID) {
		return nil
	}
	condition, keyword := "", ""
	if w.mentions && w.mentionsApp(m.Text) {
		condition = conditionMention
	} else {
		text := strings.ToLower(m.Text)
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
		"message_id": m.TS,
	}
	if keyword != "" {
		facts["keyword"] = capText(keyword, pluginsdk.MaxTriggerFactLength)
	}
	author := ""
	if m.Profile != nil {
		if author = oneLine(m.Profile.DisplayName); author == "" {
			author = oneLine(m.Profile.RealName)
		}
	}
	if author == "" {
		author = oneLine(m.Username)
	}
	if author != "" {
		facts["author"] = capText(author, pluginsdk.MaxTriggerFactLength)
	}
	return w.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: namespace(&wc.ch), Name: m.TS},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMessagePosted, wc.ch.ID, m.TS),
		Detail:      capText(m.Text, pluginsdk.MaxTriggerDetail),
	})
}

// namespace names a channel in an event's target: its name, or its id when the name is not plain ASCII, which a target must be.
func namespace(ch *channel) string {
	for _, r := range ch.Name {
		if r <= ' ' || r > '~' {
			return ch.ID
		}
	}
	if ch.Name == "" || len(ch.Name) > 80 {
		return ch.ID
	}
	return ch.Name
}

// forget drops considered messages older than a day; the cursor only moves forward, so a forgotten message is never read again.
func (w *messageWatch) forget() {
	cutoff := time.Now().Add(-seenFor)
	for id, at := range w.seen {
		if at.Before(cutoff) {
			delete(w.seen, id)
		}
	}
}
