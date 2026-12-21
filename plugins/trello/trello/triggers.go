package trello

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

// Triggers watch Trello boards through their actions and report cards created and moved between lists as typed events. They ask only for those two kinds of action, without the member objects Trello would otherwise attach. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerCardCreated = "card_created"
	triggerCardMoved   = "card_moved"
	defaultPollSeconds = 120
	// overlap is how far back each poll reaches before the last one, so an action Trello records late is still seen; actions already seen are skipped by ID.
	overlap = 5 * time.Minute
	// actionPageSize is how many actions one page asks for, Trello's largest page.
	actionPageSize = 1000
	// maxActionPages bounds one board's pages in one poll.
	maxActionPages = 10

	actionFilter = "createCard,updateCard:idList"
	actionFields = "id,type,date,data"
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	boards := pluginsdk.ToolParam{Name: "boards", Description: "IDs of the boards to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 24, Pattern: idChars}
	poll := pluginsdk.ToolParam{Name: "poll_seconds", Description: "How often to read the boards' actions. Defaults to 120", Type: pluginsdk.ParamInt, Min: 30, Max: 3600}
	return []pluginsdk.TriggerSpec{
		{
			Name:    triggerCardCreated,
			Version: 1,
			Title:   "Card created",
			Description: "Fires once for each card created on a watched board after the watch starts, read from the board's actions and de-duplicated by action. " +
				"The event names the board, card and list by ID; the card name travels only as untrusted detail.",
			Targets: []pluginsdk.TargetKind{kindCard},
			Params:  []pluginsdk.ToolParam{boards, poll},
		},
		{
			Name:    triggerCardMoved,
			Version: 1,
			Title:   "Card moved",
			Description: "Fires once for each card moved from one list to another on a watched board after the watch starts, read from the board's actions and de-duplicated by action. " +
				"The event names the board, card and both lists by ID; the card name travels only as untrusted detail.",
			Targets: []pluginsdk.TargetKind{kindCard},
			Params: []pluginsdk.ToolParam{
				boards, poll,
				{Name: "to_lists", Description: "Fire only when the card moves to one of these lists, by ID. Leave empty for every move", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 24, Pattern: idChars},
			},
		},
	}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Trello will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerCardCreated && trigger != triggerCardMoved {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newActionWatch(trigger, params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-trello/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

type actionWatch struct {
	c       *client
	trigger string
	emit    func(pluginsdk.TriggerEvent) error
	now     func() time.Time
	boards  []string
	toLists []string
	poll    time.Duration
	// since is when the watch started: older actions never fire.
	since time.Time
	// last is when the previous poll ran.
	last time.Time
	// seen holds the IDs of actions already handled, with their time, so an action fires once however many polls see it.
	seen map[string]time.Time
}

func newActionWatch(trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*actionWatch, error) {
	boards, _ := params["boards"].([]string)
	if len(boards) == 0 {
		return nil, status.Error(codes.InvalidArgument, "boards: name at least one board to watch")
	}
	for _, b := range boards {
		if !idPattern.MatchString(b) {
			return nil, status.Errorf(codes.InvalidArgument, "boards: %q is not a Trello board ID", b)
		}
	}
	toLists, _ := params["to_lists"].([]string)
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now()
	return &actionWatch{
		trigger: trigger, emit: emit, now: now, boards: boards, toLists: toLists,
		poll: time.Duration(pollSeconds) * time.Second, since: start, last: start, seen: map[string]time.Time{},
	}, nil
}

func (w *actionWatch) run(ctx context.Context) error {
	if err := w.pollOnce(ctx); err != nil {
		return err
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
			log.Warn().Err(err).Msg("Trello poll failed; trying again at the next poll")
		}
	}
}

type ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// action decodes only what the triggers use: the card, the board and the lists. Every other value Trello sends with an action is dropped here.
type action struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Date string `json:"date"`
	Data struct {
		Card       *ref `json:"card"`
		Board      *ref `json:"board"`
		List       *ref `json:"list"`
		ListBefore *ref `json:"listBefore"`
		ListAfter  *ref `json:"listAfter"`
	} `json:"data"`
}

func (w *actionWatch) pollOnce(ctx context.Context) error {
	pollAt := w.now()
	from := w.last.Add(-overlap)
	for _, b := range w.boards {
		if err := w.pollBoard(ctx, b, from); err != nil {
			return err
		}
	}
	w.last = pollAt
	// Actions older than the next poll's reach can no longer come back, so they are forgotten.
	for id, at := range w.seen {
		if at.Before(pollAt.Add(-2 * overlap)) {
			delete(w.seen, id)
		}
	}
	return nil
}

func (w *actionWatch) pollBoard(ctx context.Context, boardID string, from time.Time) error {
	var actions []action
	before := ""
	for page := 1; ; page++ {
		if page > maxActionPages {
			log.Warn().Str("board", boardID).Msg("Trello board has more actions than one poll reads; the rest wait for the next poll")
			break
		}
		q := url.Values{
			"filter": {actionFilter}, "fields": {actionFields}, "since": {from.UTC().Format("2006-01-02T15:04:05Z")},
			"limit": {strconv.Itoa(actionPageSize)}, "member": {"false"}, "memberCreator": {"false"},
		}
		if before != "" {
			q.Set("before", before)
		}
		var out []action
		if err := w.c.get(ctx, "/boards/"+pathID(boardID)+"/actions", q, &out); err != nil {
			if s := statusOf(err); s == http.StatusNotFound || s == http.StatusBadRequest {
				return status.Errorf(codes.NotFound, "Trello has no board %s the token can see", boardID)
			}
			return fmt.Errorf("reading the actions of Trello board %s: %w", boardID, err)
		}
		actions = append(actions, out...)
		if len(out) < actionPageSize || !idPattern.MatchString(out[len(out)-1].ID) {
			break
		}
		before = out[len(out)-1].ID
	}
	// Trello lists newest first; events go out oldest first.
	slices.Reverse(actions)
	for _, a := range actions {
		if err := w.handle(boardID, a); err != nil {
			return err
		}
	}
	return nil
}

func (w *actionWatch) handle(boardID string, a action) error {
	if !idPattern.MatchString(a.ID) {
		return nil
	}
	if _, ok := w.seen[a.ID]; ok {
		return nil
	}
	at, err := time.Parse(time.RFC3339, a.Date)
	if err != nil {
		return nil
	}
	at = at.UTC()
	w.seen[a.ID] = at
	if at.Before(w.since) {
		return nil
	}
	card := a.Data.Card
	if card == nil || !idPattern.MatchString(card.ID) {
		return nil
	}
	facts := map[string]any{"board_id": boardID, "card_id": card.ID}
	switch w.trigger {
	case triggerCardCreated:
		if a.Type != "createCard" {
			return nil
		}
		if l := a.Data.List; l != nil && idPattern.MatchString(l.ID) {
			facts["list_id"] = l.ID
		}
	case triggerCardMoved:
		if a.Type != "updateCard" || a.Data.ListBefore == nil || a.Data.ListAfter == nil {
			return nil
		}
		fromList, toList := a.Data.ListBefore.ID, a.Data.ListAfter.ID
		if !idPattern.MatchString(fromList) || !idPattern.MatchString(toList) || fromList == toList {
			return nil
		}
		if len(w.toLists) > 0 && !slices.ContainsFunc(w.toLists, func(id string) bool { return strings.EqualFold(id, toList) }) {
			return nil
		}
		facts["from_list_id"] = fromList
		facts["to_list_id"] = toList
	}
	return w.emit(pluginsdk.TriggerEvent{
		Trigger:     w.trigger,
		Target:      pluginsdk.TriggerTarget{Kind: kindCard, Namespace: boardID, Name: card.ID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(w.trigger, boardID, a.ID),
		Detail:      oneLine(card.Name),
	})
}
