package trello

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// commentFooterPrefix starts the line the plugin appends to every comment it posts, naming the task run.
	commentFooterPrefix = "\n\n[Posted by Marmot, " + pluginsdk.TaskRunOrigin

	toolCardFields  = "id,name,idBoard,idList,closed,dateLastActivity"
	toolListFields  = "id,name,closed,idBoard"
	toolBoardFields = "id,name,closed"
)

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-trello/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config, origin: origin}, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only Execute calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a write only if its target is still in the state its plan saw. Trello has no conditional writes, so the check is a fresh read of the card's dateLastActivity just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w (planned at %s, now %s)", p.target, ErrStale, req.Precondition, p.precondition)
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Undo: undo, Warnings: p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	var b, a json.RawMessage
	var err error
	if before != nil {
		if b, err = json.Marshal(before); err != nil {
			return nil, nil, err
		}
	}
	if after != nil {
		if a, err = json.Marshal(after); err != nil {
			return nil, nil, err
		}
	}
	return b, a, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolCreateCard:
		return e.createCard(ctx, req)
	case toolArchiveCard:
		return e.setClosed(ctx, req, true)
	case toolUnarchiveCard:
		return e.setClosed(ctx, req, false)
	case toolMoveCard:
		return e.moveCard(ctx, req)
	case toolAddComment:
		return e.addComment(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// digest is a short, opaque precondition over parts.
func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// receipt proves create_card made a card with this token: an HMAC keyed by the token over the card ID. Nothing without the token can make one, so the archive tools cannot be pointed at anyone else's card. A changed token makes older receipts unusable, which only means such a card must be archived in Trello.
func receipt(token, cardID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-trello card receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(strings.ToLower(cardID)))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

type toolCard struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	IDBoard          string `json:"idBoard"`
	IDList           string `json:"idList"`
	Closed           bool   `json:"closed"`
	DateLastActivity string `json:"dateLastActivity"`
}

type toolList struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Closed  bool   `json:"closed"`
	IDBoard string `json:"idBoard"`
}

func notFound(err error) bool {
	s := statusOf(err)
	// Trello answers 400 "invalid id" for an ID it does not know, and 401 for one the token cannot see.
	return s == http.StatusNotFound || s == http.StatusBadRequest || s == http.StatusUnauthorized
}

// sharedBoard reports whether a refusal may say what is on a board: one tools.boards names, or one discovery would catalogue.
func (e *engine) sharedBoard(ctx context.Context, id string) (bool, error) {
	if e.config.Tools.writable(id) {
		return true, nil
	}
	if !idPattern.MatchString(id) {
		return false, nil
	}
	var bd board
	if err := e.c.get(ctx, "/boards/"+pathID(id), url.Values{"fields": {"id,prefs"}}, &bd); err != nil {
		if notFound(err) {
			return false, nil
		}
		return false, err
	}
	return bd.shared(), nil
}

// scopedCard reads a card and refuses one the token cannot see and one on a board tools may not change.
func (e *engine) scopedCard(ctx context.Context, id string) (*toolCard, error) {
	var card toolCard
	if err := e.c.get(ctx, "/cards/"+pathID(id), url.Values{"fields": {toolCardFields}}, &card); err != nil {
		if notFound(err) {
			return nil, fmt.Errorf("card %s: %w", id, ErrNotFound)
		}
		return nil, err
	}
	if !strings.EqualFold(card.ID, id) {
		return nil, fmt.Errorf("card %s: %w", id, ErrNotFound)
	}
	if !e.config.Tools.writable(card.IDBoard) {
		if ok, err := e.sharedBoard(ctx, card.IDBoard); err != nil {
			return nil, fmt.Errorf("reading who may see card %s: %w", id, err)
		} else if !ok {
			return nil, fmt.Errorf("card %s: %w", id, ErrNotFound)
		}
		return nil, fmt.Errorf("card %s is on board %s, which is %w: allow it in tools.boards", id, card.IDBoard, ErrOutOfScope)
	}
	return &card, nil
}

// openList reads a list and refuses one that is not an open list of the board.
func (e *engine) openList(ctx context.Context, listID, boardID string) (*toolList, error) {
	var l toolList
	if err := e.c.get(ctx, "/lists/"+pathID(listID), url.Values{"fields": {toolListFields}}, &l); err != nil {
		if notFound(err) {
			return nil, fmt.Errorf("list %s: %w", listID, ErrNotFound)
		}
		return nil, err
	}
	if !strings.EqualFold(l.ID, listID) {
		return nil, fmt.Errorf("list %s: %w", listID, ErrNotFound)
	}
	if !strings.EqualFold(l.IDBoard, boardID) {
		if ok, err := e.sharedBoard(ctx, l.IDBoard); err != nil {
			return nil, fmt.Errorf("reading who may see list %s: %w", listID, err)
		} else if !ok {
			return nil, fmt.Errorf("list %s: %w", listID, ErrNotFound)
		}
		return nil, fmt.Errorf("list %s is on another board, not board %s: %w", listID, boardID, ErrState)
	}
	if l.Closed {
		return nil, fmt.Errorf("list %s is archived: %w", listID, ErrState)
	}
	return &l, nil
}

func (e *engine) createCard(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	boardID := req.StringParam("board_id")
	listID := req.StringParam("list_id")
	if !e.config.Tools.writable(boardID) {
		return nil, fmt.Errorf("board %s is %w: allow it in tools.boards", boardID, ErrOutOfScope)
	}
	var bd struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Closed bool   `json:"closed"`
	}
	if err := e.c.get(ctx, "/boards/"+pathID(boardID), url.Values{"fields": {toolBoardFields}}, &bd); err != nil {
		if notFound(err) {
			return nil, fmt.Errorf("board %s: %w", boardID, ErrNotFound)
		}
		return nil, err
	}
	if bd.Closed {
		return nil, fmt.Errorf("board %s is closed: %w", boardID, ErrState)
	}
	l, err := e.openList(ctx, listID, boardID)
	if err != nil {
		return nil, err
	}
	name := oneLine(req.StringParam("name"))
	if name == "" {
		return nil, fmt.Errorf("name is empty once control characters and spaces are dropped: %w", ErrState)
	}
	p := &prepared{
		target:       "board/" + boardID,
		kind:         kindBoard,
		summary:      fmt.Sprintf("Create card %q in list %q of board %q", name, oneLine(l.Name), oneLine(bd.Name)),
		after:        map[string]string{"name": name, "list_id": listID},
		precondition: "list:" + digest(strconv.FormatBool(bd.Closed), strconv.FormatBool(l.Closed), l.IDBoard),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var card struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			URL     string `json:"url"`
			IDBoard string `json:"idBoard"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/cards", url.Values{"idList": {listID}, "name": {name}, "pos": {"bottom"}}, &card); err != nil {
			return nil, nil, err
		}
		if !idPattern.MatchString(card.ID) {
			return nil, nil, fmt.Errorf("trello did not return the card it created in list %s", listID)
		}
		r := receipt(e.c.token, card.ID)
		undo := &pluginsdk.ToolRequest{Tool: toolArchiveCard, Params: map[string]any{"card_id": card.ID, "receipt": r}}
		return map[string]string{"card_id": card.ID, "name": oneLine(card.Name), "url": card.URL, "receipt": r}, undo, nil
	}
	return p, nil
}

func (e *engine) setClosed(ctx context.Context, req pluginsdk.ToolRequest, closed bool) (*prepared, error) {
	cardID := req.StringParam("card_id")
	// The receipt is checked before anything is read, so a card create_card did not make is never looked at.
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(receipt(e.c.token, cardID))) {
		return nil, fmt.Errorf("card %s is %w: the receipt does not match the card", cardID, ErrNotOurs)
	}
	card, err := e.scopedCard(ctx, cardID)
	if err != nil {
		return nil, err
	}
	if card.Closed == closed {
		state := "open"
		if closed {
			state = "archived"
		}
		return nil, fmt.Errorf("card %s is already %s: %w", cardID, state, ErrState)
	}
	verb, inverse := "Archive", toolUnarchiveCard
	if !closed {
		verb, inverse = "Restore", toolArchiveCard
	}
	r := req.StringParam("receipt")
	p := &prepared{
		target:       "card/" + card.ID,
		kind:         kindCard,
		summary:      fmt.Sprintf("%s card %q", verb, oneLine(card.Name)),
		before:       map[string]bool{"closed": card.Closed},
		after:        map[string]bool{"closed": closed},
		precondition: "card:" + digest(strconv.FormatBool(card.Closed), card.DateLastActivity),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var res toolCard
		if err := e.c.write(ctx, http.MethodPut, "/cards/"+pathID(card.ID), url.Values{"closed": {strconv.FormatBool(closed)}}, &res); err != nil {
			return nil, nil, err
		}
		return map[string]bool{"closed": closed}, &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"card_id": card.ID, "receipt": r}}, nil
	}
	return p, nil
}

func (e *engine) moveCard(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	card, err := e.scopedCard(ctx, req.StringParam("card_id"))
	if err != nil {
		return nil, err
	}
	if card.Closed {
		return nil, fmt.Errorf("card %s is archived: %w", card.ID, ErrState)
	}
	listID := req.StringParam("list_id")
	if strings.EqualFold(listID, card.IDList) {
		return nil, fmt.Errorf("card %s is already in list %s: %w", card.ID, listID, ErrState)
	}
	to, err := e.openList(ctx, listID, card.IDBoard)
	if err != nil {
		return nil, err
	}
	from := card.IDList
	p := &prepared{
		target:       "card/" + card.ID,
		kind:         kindCard,
		summary:      fmt.Sprintf("Move card %q to list %q", oneLine(card.Name), oneLine(to.Name)),
		before:       map[string]string{"list_id": from},
		after:        map[string]string{"list_id": to.ID},
		precondition: "card:" + digest(card.IDList, strconv.FormatBool(card.Closed), card.DateLastActivity),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var res toolCard
		if err := e.c.write(ctx, http.MethodPut, "/cards/"+pathID(card.ID), url.Values{"idList": {to.ID}, "pos": {"bottom"}}, &res); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolMoveCard, Params: map[string]any{"card_id": card.ID, "list_id": from}}
		return map[string]string{"list_id": to.ID}, undo, nil
	}
	return p, nil
}

func (e *engine) addComment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	card, err := e.scopedCard(ctx, req.StringParam("card_id"))
	if err != nil {
		return nil, err
	}
	if card.Closed {
		return nil, fmt.Errorf("card %s is archived: %w", card.ID, ErrState)
	}
	text := strings.TrimSpace(stripControl(req.StringParam("text"))) + commentFooterPrefix + strings.TrimPrefix(e.origin, pluginsdk.TaskRunOrigin) + "]"
	p := &prepared{
		target:       "card/" + card.ID,
		kind:         kindCard,
		summary:      fmt.Sprintf("Comment on card %q", oneLine(card.Name)),
		after:        map[string]string{"comment": text},
		precondition: "card:" + digest(strconv.FormatBool(card.Closed), card.DateLastActivity),
		warnings:     []string{"Trello notifies the card's watchers and anyone the comment mentions."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var res struct {
			ID string `json:"id"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/cards/"+pathID(card.ID)+"/actions/comments", url.Values{"text": {text}}, &res); err != nil {
			return nil, nil, err
		}
		return map[string]string{"comment_id": res.ID, "comment": text}, nil, nil
	}
	return p, nil
}
