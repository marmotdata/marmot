package rocketchat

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
	// historyPage is how many messages one history call asks for, and maxHistoryPages how many pages one poll of a channel reads before it waits for the next.
	historyPage     = 100
	maxHistoryPages = 10
	// seenFor is how long a reported or skipped message is remembered.
	seenFor = 24 * time.Hour
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMessagePosted,
		Version: 1,
		Title:   "Message posted",
		Description: "Fires once for each new message in a watched channel that mentions the bot or contains one of the keywords, from when the watch starts. Messages by the bot itself, system messages and direct messages are never reported. " +
			"The message's text travels only as untrusted detail; its author travels by display name.",
		Targets:    []pluginsdk.TargetKind{kindMessage},
		Conditions: []string{conditionMention, conditionKeyword},
		Params: []pluginsdk.ToolParam{
			{Name: "channels", Description: "Channels or private groups to watch, as #name. Each must be one the pipeline catalogs", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 401, Pattern: channelPattern},
			{Name: "keywords", Description: "Words or phrases that make a message fire, matched without regard to case", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 100},
			{Name: "mentions", Description: "Fire when a message mentions the bot by @username. Defaults to true", Type: pluginsdk.ParamBool},
			{Name: "poll_seconds", Description: "How often to ask Rocket.Chat. Defaults to 60", Type: pluginsdk.ParamInt, Min: 15, Max: 600},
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
		r, err := e.resolve(ctx, ref, false)
		if err != nil {
			return wireError(err)
		}
		w.channels = append(w.channels, watchedChannel{r: *r})
	}
	return w.run(ctx)
}

type watchedChannel struct {
	r room
	// oldest is the time of the newest message seen in the channel, the cursor the next poll reads from.
	oldest time.Time
}

// messageWatch polls Rocket.Chat for one message_posted trigger.
type messageWatch struct {
	sv       *server
	emit     func(pluginsdk.TriggerEvent) error
	now      func() time.Time
	refs     []string
	keywords []string
	mentions bool
	poll     time.Duration
	channels []watchedChannel
	// start is when the watch began; older messages are never reported.
	start time.Time
	// seen holds the messages already considered, by ID, with their time, because the cursor is inclusive.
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

func endsWatch(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden
}

func (w *messageWatch) run(ctx context.Context) error {
	w.start = w.now()
	// The newest message in each channel when the watch starts is where polling begins; it and anything older is never reported.
	for i := range w.channels {
		wc := &w.channels[i]
		wc.oldest = w.start
		list, err := w.fetch(ctx, wc, time.Time{}, 1, 0)
		if err != nil {
			if endsWatch(err) {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			return err
		}
		for _, m := range list {
			if t, ok := parseTS(m.TS); ok {
				wc.oldest = t
				w.seen[m.ID] = t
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
			log.Warn().Err(err).Msg("Rocket.Chat poll failed; trying again at the next poll")
		}
	}
}

func parseTS(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	return t, err == nil
}

// fetch reads one page of a channel's history, newest first, from oldest on, inclusive. The history endpoints take a room ID, so a direct message can never be in the answer.
func (w *messageWatch) fetch(ctx context.Context, wc *watchedChannel, oldest time.Time, count, offset int) ([]message, error) {
	path := "/v1/channels.history"
	if wc.r.Type == roomPrivate {
		path = "/v1/groups.history"
	}
	q := url.Values{"roomId": {wc.r.ID}, "count": {strconv.Itoa(count)}, "offset": {strconv.Itoa(offset)}}
	if !oldest.IsZero() {
		q.Set("oldest", oldest.UTC().Format("2006-01-02T15:04:05.000Z"))
		q.Set("inclusive", "true")
	}
	var out struct {
		Messages []message `json:"messages"`
	}
	if err := w.sv.c.get(ctx, path, q, &out); err != nil {
		return nil, fmt.Errorf("reading the messages of %s: %w", wc.r.label(), err)
	}
	return out.Messages, nil
}

func (w *messageWatch) pollOnce(ctx context.Context) error {
	for i := range w.channels {
		wc := &w.channels[i]
		var batch []message
		for page := 0; page < maxHistoryPages; page++ {
			list, err := w.fetch(ctx, wc, wc.oldest, historyPage, page*historyPage)
			if err != nil {
				return err
			}
			batch = append(batch, list...)
			if len(list) < historyPage {
				break
			}
		}
		type dated struct {
			m *message
			t time.Time
		}
		var fresh []dated
		for j := range batch {
			m := &batch[j]
			t, ok := parseTS(m.TS)
			if _, done := w.seen[m.ID]; done || !ok {
				continue
			}
			w.seen[m.ID] = t
			fresh = append(fresh, dated{m, t})
		}
		slices.SortStableFunc(fresh, func(a, b dated) int { return a.t.Compare(b.t) })
		for _, d := range fresh {
			if d.t.After(wc.oldest) {
				wc.oldest = d.t
			}
			if err := w.consider(wc, d.m, d.t); err != nil {
				return err
			}
		}
	}
	w.forget()
	return nil
}

// consider reports a message once, when it is new, by someone else, not a system message, and names a keyword or the bot.
func (w *messageWatch) consider(wc *watchedChannel, m *message, at time.Time) error {
	if at.Before(w.start) || m.Type != "" || m.RoomID != wc.r.ID || m.Author.ID == w.sv.me.ID {
		return nil
	}
	condition, keyword := "", ""
	if w.mentions && slices.Contains(m.Mentions, mention{ID: w.sv.me.ID}) {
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
		"channel":    wc.r.label(),
		"channel_id": wc.r.ID,
		"message_id": m.ID,
	}
	if keyword != "" {
		facts["keyword"] = capText(keyword, pluginsdk.MaxTriggerFactLength)
	}
	author := oneLine(m.Author.Name)
	if author == "" {
		author = oneLine(m.Author.Username)
	}
	if author != "" {
		facts["author"] = capText(author, pluginsdk.MaxTriggerFactLength)
	}
	return w.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: wc.r.Name, Name: m.ID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMessagePosted, m.ID),
		Detail:      m.Text,
	})
}

// forget drops considered messages older than the watch could see again.
func (w *messageWatch) forget() {
	cutoff := w.now().Add(-seenFor)
	for id, at := range w.seen {
		if at.Before(cutoff) {
			delete(w.seen, id)
		}
	}
	for i := range w.channels {
		// The cursor never falls behind what forget keeps, so a forgotten message is never read again.
		if w.channels[i].oldest.Before(cutoff) {
			w.channels[i].oldest = cutoff
		}
	}
}
