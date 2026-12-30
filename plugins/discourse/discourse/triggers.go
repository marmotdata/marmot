package discourse

import (
	"context"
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

// The trigger watches categories and reports new topics in them. It only reads. Which categories it watches, and every parameter it takes, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerTopicCreated = "topic_created"
	defaultPollSeconds  = 60
	// startSlack lets a topic created just before the watch's first look count, so a clock a little ahead of the forum's loses nothing.
	startSlack = 5 * time.Second
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerTopicCreated,
		Version: 1,
		Title:   "Topic created",
		Description: "Fires once for each new public topic in a watched category, from when the watch starts. Topics the API user creates, unlisted topics and private messages are never reported. " +
			"The topic's title travels only as untrusted detail.",
		Targets: []pluginsdk.TargetKind{kindTopic},
		Params: []pluginsdk.ToolParam{
			{Name: "categories", Description: "Categories to watch, by slug or as parent/child. A subcategory's topics are reported only when it is listed itself", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 201, Pattern: categoryParamPattern},
			{Name: "poll_seconds", Description: "How often to ask Discourse. Defaults to 60", Type: pluginsdk.ParamInt, Min: 15, Max: 3600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs one trigger until ctx ends. A category it cannot watch fails the watch before any poll, so a runner whose policy names one learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerTopicCreated {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	refs, _ := params["categories"].([]string)
	if len(refs) == 0 {
		return status.Error(codes.InvalidArgument, "categories: name at least one category to watch")
	}
	w := &topicWatch{emit: emit, now: time.Now, poll: defaultPollSeconds * time.Second, seen: map[int64]bool{}, me: strings.ToLower(config.APIUsername)}
	if n, ok := (pluginsdk.ToolRequest{Params: params}).IntParam("poll_seconds"); ok {
		w.poll = time.Duration(n) * time.Second
	}
	if s.watchInterval > 0 {
		w.poll = s.watchInterval
	}
	w.f = newForum(config, s.client(config))
	if err := w.f.readCategories(ctx); err != nil {
		return wireError(err)
	}
	for i := range refs {
		refs[i] = strings.ToLower(strings.TrimSpace(refs[i]))
	}
	if w.cats, err = w.f.resolve("categories", refs); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return w.run(ctx)
}

// topicWatch polls Discourse for one topic_created trigger.
type topicWatch struct {
	f    *forum
	cats []*category
	emit func(pluginsdk.TriggerEvent) error
	now  func() time.Time
	poll time.Duration
	me   string
	// start is when the watch began; older topics are never reported.
	start time.Time
	// seen holds the topics already listed, by ID.
	seen map[int64]bool
}

func (w *topicWatch) run(ctx context.Context) error {
	w.start = w.now().Add(-startSlack)
	// The first look reports nothing older than the start, so a topic created while the watch opened is not missed.
	if err := w.pollOnce(ctx); err != nil {
		return wireError(err)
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
			log.Warn().Err(err).Msg("Discourse poll failed; trying again at the next poll")
		}
	}
}

func (w *topicWatch) pollOnce(ctx context.Context) error {
	for _, c := range w.cats {
		var l topicList
		path := "/c/" + w.f.ref(c) + "/" + strconv.FormatInt(c.ID, 10) + "/l/latest.json"
		if err := w.f.c.get(ctx, path, url.Values{"order": {"created"}, "no_subcategories": {"true"}}, &l); err != nil {
			return fmt.Errorf("listing the topics of %s: %w", w.f.ref(c), err)
		}
		users := map[int64]string{}
		for _, u := range l.Users {
			users[u.ID] = strings.ToLower(u.Username)
		}
		// Discourse lists newest first; report oldest first.
		topics := l.TopicList.Topics
		for i := len(topics) - 1; i >= 0; i-- {
			t := &topics[i]
			if w.seen[t.ID] {
				continue
			}
			w.seen[t.ID] = true
			if err := w.consider(ctx, c, t, users); err != nil {
				return err
			}
		}
	}
	return nil
}

// consider reports a topic once, when it is a new public topic in the watched category that someone other than the API user created.
func (w *topicWatch) consider(ctx context.Context, c *category, t *topicSummary, users map[int64]string) error {
	created, err := time.Parse(time.RFC3339, t.CreatedAt)
	if err != nil || created.Before(w.start) || t.Archetype != "regular" || !t.Visible || t.CategoryID != c.ID || t.ID == c.definitionTopic() {
		return nil
	}
	if w.me != "" {
		for _, p := range t.Posters {
			if strings.Contains(p.Description, "Original Poster") && users[p.UserID] == w.me {
				return nil
			}
		}
	}
	facts := map[string]any{
		"category":    w.f.ref(c),
		"category_id": c.ID,
		"topic_id":    t.ID,
		// The address without the slug, which Discourse makes from the title.
		"url": capText(w.f.link("/t/"+strconv.FormatInt(t.ID, 10)), pluginsdk.MaxTriggerFactLength),
	}
	if len(t.Tags) > 0 {
		// The topic is reported once, so when the tag groups cannot be read it goes without its tags.
		readable, err := w.f.readableTags(ctx)
		if err != nil {
			log.Warn().Err(err).Msg("Could not read which tags only some groups may see; reporting a topic without its tags")
		} else if tags := sortedLower(readable(t.Tags)); len(tags) > 0 {
			facts["tags"] = capText(strings.Join(tags, ","), pluginsdk.MaxTriggerFactLength)
		}
	}
	return w.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: kindTopic, Namespace: w.f.host() + "/c/" + strconv.FormatInt(c.ID, 10), Name: strconv.FormatInt(t.ID, 10)},
		Facts:       facts,
		ObservedAt:  created,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerTopicCreated, w.f.host()+"/"+strconv.FormatInt(t.ID, 10)),
		Detail:      oneLine(t.Title),
	})
}
