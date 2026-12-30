package sharepoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Two triggers poll Microsoft Graph's delta queries: new_file reports each file added to the libraries a runner's policy names, and channel_keyword each new channel message that mentions one of its keywords. They only read. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerNewFile        = "new_file"
	triggerChannelKeyword = "channel_keyword"
	conditionNewFile      = "file_added"
	conditionKeyword      = "keyword_mentioned"
	defaultWatchMinutes   = 5
	maxWatchMinutes       = 1440
)

// channelRefPattern is a watched channel written as <team-id>/<channel-id>.
const channelRefPattern = uuidChars + `/19:[A-Za-z0-9_-]{1,128}@thread\.[a-z0-9]{1,16}`

var channelRefRe = regexp.MustCompile(`^(` + uuidChars + `)/(19:[A-Za-z0-9_-]{1,128}@thread\.[a-z0-9]{1,16})$`)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	interval := pluginsdk.ToolParam{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes}
	return []pluginsdk.TriggerSpec{
		{
			Name: triggerNewFile, Version: 1, Title: "New file",
			Description: "Fires once for each file added, after the watch starts, to the libraries named, in any of their folders. Files that only some people may see are left out unless the pipeline includes them. Polls each library's changes every interval_minutes.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Conditions:  []string{conditionNewFile},
			Params: []pluginsdk.ToolParam{
				{Name: "libraries", Description: "IDs of the drives (document libraries or OneDrives) to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 128, Pattern: `[A-Za-z0-9!_-]{1,128}`},
				interval,
			},
		},
		{
			Name: triggerChannelKeyword, Version: 1, Title: "Channel message mentions a keyword",
			Description: "Fires once for each top-level message posted, after the watch starts, in the channels named whose text contains one of the keywords, ignoring case. Polls each channel's changes every interval_minutes.",
			Targets:     []pluginsdk.TargetKind{kindMessage},
			Conditions:  []string{conditionKeyword},
			Params: []pluginsdk.ToolParam{
				{Name: "channels", Description: "Channels to watch, each as <team-id>/<channel-id>", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 200, Pattern: channelRefPattern},
				{Name: "keywords", Description: "Words or phrases to look for, such as orders pipeline", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 32, MaxLength: 100},
				interval,
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs a trigger until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerNewFile && trigger != triggerChannelKeyword {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-sharepoint/triggers")
	if err != nil {
		return err
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	w := &watch{client: c, includeLimited: config.IncludeLimited, since: time.Now().UTC(), emitted: map[string]bool{}, links: map[string]string{}, emit: emit}
	var poll func(context.Context) error
	if trigger == triggerNewFile {
		libraries, _ := params["libraries"].([]string)
		if len(libraries) == 0 {
			return status.Error(codes.InvalidArgument, "new_file needs at least one library")
		}
		for _, l := range libraries {
			if !driveIDPattern.MatchString(l) {
				return status.Error(codes.InvalidArgument, fmt.Sprintf("%q is not a drive ID", l))
			}
		}
		poll = func(ctx context.Context) error { return w.pollFiles(ctx, libraries) }
	} else {
		channels, _ := params["channels"].([]string)
		keywords, _ := params["keywords"].([]string)
		if len(channels) == 0 || len(keywords) == 0 {
			return status.Error(codes.InvalidArgument, "channel_keyword needs at least one channel and one keyword")
		}
		for _, ch := range channels {
			if !channelRefRe.MatchString(ch) {
				return status.Error(codes.InvalidArgument, fmt.Sprintf("%q is not <team-id>/<channel-id>", ch))
			}
		}
		poll = func(ctx context.Context) error { return w.pollMessages(ctx, channels, keywords) }
	}
	for {
		if err := poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := c.sleep(ctx, every); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		}
	}
}

type watch struct {
	client *client
	// includeLimited reports files that only some may see too.
	includeLimited bool
	since          time.Time
	emitted        map[string]bool
	// links holds each watched drive's or channel's delta link, where the next poll starts.
	links map[string]string
	emit  func(pluginsdk.TriggerEvent) error
}

func fatal(err error) bool {
	s := statusOf(err)
	return errors.Is(err, errBlind) || s == http.StatusUnauthorized || s == http.StatusForbidden || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// delta follows a delta query from start to its delta link, sending the headers with each request, and returns the elements and that link.
func delta[T any](ctx context.Context, c *client, start string, headers map[string]string) ([]T, string, error) {
	var all []T
	next := start
	for page := 0; page < maxPages; page++ {
		var out struct {
			Value     []T    `json:"value"`
			NextLink  string `json:"@odata.nextLink"`
			DeltaLink string `json:"@odata.deltaLink"`
		}
		_, raw, err := c.send(ctx, request{method: http.MethodGet, path: next, headers: headers})
		if err != nil {
			return nil, "", err
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, "", fmt.Errorf("GET %s: decoding the response: %w", redactPath(start), err)
		}
		all = append(all, out.Value...)
		if out.DeltaLink != "" {
			return all, out.DeltaLink, nil
		}
		if out.NextLink == "" {
			return all, "", fmt.Errorf("GET %s: the answer carried neither a next nor a delta link", redactPath(start))
		}
		next = out.NextLink
	}
	return nil, "", fmt.Errorf("GET %s: more than %d pages", redactPath(start), maxPages)
}

// pollFiles reads each library's changes since the last poll. The first poll asks only for the current position, so files already there are never reported. A library that cannot be read is logged and tried again at the next poll, except when Graph refuses the plugin's identity, which polling again will not fix.
func (w *watch) pollFiles(ctx context.Context, libraries []string) error {
	// Who may see a file is asked for again in each poll.
	limits := newLimits(w.client, false)
	for _, drive := range libraries {
		link, ok := w.links[drive]
		if !ok {
			if !w.includeLimited {
				if _, err := limits.library(ctx, drive, ""); err != nil {
					if fatal(err) {
						return err
					}
					log.Warn().Err(err).Str("drive", drive).Msg("Could not start watching a library; trying again at the next poll")
					continue
				}
			}
			_, deltaLink, err := delta[driveItem](ctx, w.client, "/drives/"+drive+"/root/delta?token=latest", nil)
			if err != nil {
				if fatal(err) {
					return err
				}
				log.Warn().Err(err).Str("drive", drive).Msg("Could not start watching a library; trying again at the next poll")
				continue
			}
			w.links[drive] = deltaLink
			continue
		}
		items, deltaLink, err := delta[driveItem](ctx, w.client, link, nil)
		if err != nil {
			if statusOf(err) == http.StatusGone {
				// The delta link expired; start again from the current position.
				delete(w.links, drive)
				continue
			}
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("drive", drive).Msg("Could not read a library's changes; trying again at the next poll")
			continue
		}
		unread := false
		for i := range items {
			item := &items[i]
			if item.File == nil || item.Deleted != nil || !itemIDPattern.MatchString(item.ID) || w.emitted[drive+"/"+item.ID] {
				continue
			}
			created, err := time.Parse(time.RFC3339Nano, item.CreatedDateTime)
			if err != nil || created.Before(w.since) {
				continue
			}
			if !w.includeLimited {
				limited, err := limits.file(ctx, drive, item.ID)
				if err != nil {
					if fatal(err) {
						return err
					}
					log.Warn().Err(err).Str("drive", drive).Msg("Could not read who may see a new file; trying again at the next poll")
					unread = true
					continue
				}
				if limited {
					continue
				}
			}
			facts := map[string]any{
				"condition": conditionNewFile,
				"drive_id":  drive,
				"item_id":   item.ID,
				"name":      capFact(item.Name),
			}
			if item.File.MimeType != "" {
				facts["mime_type"] = capFact(item.File.MimeType)
			}
			if by := item.CreatedBy.name(); by != "" {
				facts["created_by"] = capFact(by)
			}
			if strings.HasPrefix(item.WebURL, "https://") {
				facts["url"] = capFact(item.WebURL)
			}
			ev := pluginsdk.TriggerEvent{
				Trigger:     triggerNewFile,
				Target:      pluginsdk.TriggerTarget{Kind: kindFile, Namespace: drive, Name: item.ID},
				Facts:       facts,
				ObservedAt:  created,
				Fingerprint: pluginsdk.TriggerFingerprint(triggerNewFile, drive, item.ID),
			}
			if err := w.emit(ev); err != nil {
				return fmt.Errorf("emitting a new_file event: %w", err)
			}
			w.emitted[drive+"/"+item.ID] = true
		}
		if !unread {
			w.links[drive] = deltaLink
		}
	}
	return ctx.Err()
}

// pollMessages reads each channel's message changes since the last poll. The first poll asks for the messages changed after the watch started.
func (w *watch) pollMessages(ctx context.Context, channels, keywords []string) error {
	for _, ref := range channels {
		m := channelRefRe.FindStringSubmatch(ref)
		team, ch := strings.ToLower(m[1]), m[2]
		start, ok := w.links[ref]
		if !ok {
			start = "/teams/" + team + "/channels/" + ch + "/messages/delta?$filter=lastModifiedDateTime%20gt%20" + w.since.Format("2006-01-02T15:04:05Z")
		}
		messages, deltaLink, err := delta[chatMessage](ctx, w.client, start, nil)
		if err != nil {
			if statusOf(err) == http.StatusGone {
				delete(w.links, ref)
				continue
			}
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Str("channel", ref).Msg("Could not read a channel's messages; trying again at the next poll")
			continue
		}
		w.links[ref] = deltaLink
		for i := range messages {
			msg := &messages[i]
			if msg.MessageType != "" && msg.MessageType != "message" || msg.DeletedDateTime != nil && *msg.DeletedDateTime != "" {
				continue
			}
			if msg.ID == "" || len(msg.ID) > 64 || w.emitted[ref+"/"+msg.ID] {
				continue
			}
			created, err := time.Parse(time.RFC3339Nano, msg.CreatedDateTime)
			if err != nil || created.Before(w.since) {
				continue
			}
			text := msg.text()
			keyword := matchKeyword(text+" "+msg.Subject, keywords)
			if keyword == "" {
				continue
			}
			facts := map[string]any{
				"condition":  conditionKeyword,
				"team_id":    team,
				"channel_id": ch,
				"message_id": msg.ID,
				"keyword":    capFact(keyword),
			}
			if from := msg.From.name(); from != "" {
				facts["from"] = capFact(from)
			}
			if strings.HasPrefix(msg.WebURL, "https://") {
				facts["url"] = capFact(msg.WebURL)
			}
			ev := pluginsdk.TriggerEvent{
				Trigger:     triggerChannelKeyword,
				Target:      pluginsdk.TriggerTarget{Kind: kindMessage, Namespace: team, Name: msg.ID},
				Facts:       facts,
				ObservedAt:  created,
				Fingerprint: pluginsdk.TriggerFingerprint(triggerChannelKeyword, team, ch, msg.ID),
				// The message text is written by whoever posted it.
				Detail: text,
			}
			if err := w.emit(ev); err != nil {
				return fmt.Errorf("emitting a channel_keyword event: %w", err)
			}
			w.emitted[ref+"/"+msg.ID] = true
		}
	}
	return ctx.Err()
}

// matchKeyword returns the first keyword the text contains, ignoring case.
func matchKeyword(text string, keywords []string) string {
	lower := strings.ToLower(text)
	for _, k := range keywords {
		if k = strings.TrimSpace(k); k != "" && strings.Contains(lower, strings.ToLower(k)) {
			return k
		}
	}
	return ""
}

// capFact cuts a value to the length a fact may have, on a character boundary, without control characters.
func capFact(s string) string {
	return capText(oneLine(s), pluginsdk.MaxTriggerFactLength)
}
