package rocketchat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tool names, the same as the other chat plugins' so agents use one vocabulary.
const (
	toolSendMessage   = "send_message"
	toolPostReport    = "post_report"
	toolDeleteMessage = "delete_message"
)

// kindMessage is the one kind of object the tools change and the trigger reports.
const kindMessage pluginsdk.TargetKind = "rocketchat/message"

const (
	maxFields       = 25
	maxFieldNameLen = 150
	maxTitleLen     = 150
	receiptHexLen   = 32
	// idPattern is a Rocket.Chat room or message ID: 17 random letters and digits, or 24 hex digits.
	idPattern = `[A-Za-z0-9]{1,64}`
)

// Receipt kinds. A plain message can be posted again from its text, so its delete can be undone; anything with a heading, link or fields cannot. The kind is bound into the receipt, so delete_message learns it without trusting the caller.
const (
	receiptPlain = "plain"
	receiptRich  = "rich"
)

// channelPattern is a channel named the way people write it, with its #. Room names are unique in a workspace, so a name is enough, and tools take names only, so the allow-list in tools.channels reads as the names people know.
const channelPattern = `#[^\s#@/\x00-\x1f\x7f]{1,100}`

var (
	channelParam = pluginsdk.ToolParam{
		Name: "channel", Description: "Channel or private group to post in, by name with its #, such as #sales",
		Type: pluginsdk.ParamString, Required: true, MaxLength: 401, Pattern: channelPattern,
	}
	urlParam = `https://[^\s<>()\[\]"]+`
)

// ToolSpecs is the plugin's tool manifest. The tools post only to channels the runner's tools.channels allows and the pipeline catalogues, and delete only what they posted. None reaches a direct message.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolSendMessage,
			Version: 1,
			Title:   "Send a message",
			Description: "Posts a message as the bot to an unarchived channel listed in tools.channels, never a direct message, with a footer naming the task run. A title adds a heading and url a link under it, and @-mentions in the text, @all and @here included, never notify anyone. " +
				"Undone by deleting the message, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				{Name: "text", Description: "The message, in Rocket.Chat markdown. Short and specific", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "title", Description: "A heading shown above the text", Type: pluginsdk.ParamString, MaxLength: maxTitleLen},
				{Name: "url", Description: "A link shown under the text, such as the Marmot page the message is about", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: urlParam},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteMessage,
		},
		{
			Name:    toolPostReport,
			Version: 1,
			Title:   "Post a report",
			Description: "Posts a report to an unarchived channel listed in tools.channels, never a direct message, with a footer naming the task run: an attachment with a title, a markdown body and optional fields, such as today's figures. @-mentions never notify anyone. " +
				"Undone by deleting the report, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				{Name: "title", Description: "Report title, such as Sales, 4 December", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTitleLen},
				{Name: "body", Description: "Rocket.Chat markdown. A short summary of what the figures show, with links to the evidence", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "fields", Description: "Optional figures, one per line as Name: value, such as Orders: 1,204. At most 25", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "url", Description: "A link the title opens, such as the task's result in Marmot", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: urlParam},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteMessage,
		},
		{
			// Here as the inverse of the two posts. It deletes only a message one of them made, proven by the receipt they returned, which nothing else can make, and only when the bot wrote it.
			Name:        toolDeleteMessage,
			Version:     1,
			Title:       "Delete a posted message",
			Description: "Deletes a message send_message or post_report posted, named by the channel, message and receipt they returned, so it cannot delete anyone else's message. A message posted before the access token changed must be deleted in Rocket.Chat. Undone by posting a plain message's text again.",
			Targets:     []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				{Name: "channel_id", Description: "Room ID of the channel the message is in", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idPattern},
				{Name: "message_id", Description: "The message's ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idPattern},
				{Name: "receipt", Description: "The receipt the post returned", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSendMessage,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool previews a post or a delete without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, wireError(err)
	}
	st, err := e.look(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return st.plan, nil
}

// ExecuteTool posts or deletes, after checking nothing changed since the plan.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, wireError(err)
	}
	st, err := e.look(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	if st.plan.Precondition != req.Precondition {
		return nil, wireError(ErrStale)
	}
	if req.Tool == toolDeleteMessage {
		return e.delete(ctx, st)
	}
	return e.post(ctx, st)
}

var (
	// ErrStale is returned when the channel or message changed after the tool was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a channel tools.channels or the pipeline's filters leave out, an archived channel or a direct message.
	ErrOutOfScope = errors.New("outside what this pipeline's tools may post to")
	// ErrNotOurs is returned for a message the tools did not post.
	ErrNotOurs = errors.New("not posted by this plugin's tools")
	// ErrNotFound is returned for a channel or message the bot cannot see.
	ErrNotFound = errors.New("not found")
	// ErrBadInput is returned for parameters the tool cannot use.
	ErrBadInput = errors.New("invalid input")
)

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, ErrBadInput):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}

type engine struct {
	config *Config
	sv     *server
	origin string
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	sv, err := s.connect(ctx, config)
	if err != nil {
		return nil, err
	}
	return &engine{config: config, sv: sv, origin: origin}, nil
}

// state is what a tool looked at, and the plan made from it.
type state struct {
	req       pluginsdk.ToolRequest
	channelID string
	name      string
	// body is what a post sends, and kind its receipt kind.
	body map[string]any
	kind string
	// text is a deleted plain message's text.
	text string
	plan *pluginsdk.ToolPlan
}

func (s *state) label() string { return "#" + s.name }

func (e *engine) look(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	if req.Tool == toolDeleteMessage {
		return e.lookDelete(ctx, req)
	}
	r, err := e.resolve(ctx, req.StringParam("channel"), true)
	if err != nil {
		return nil, err
	}
	st := &state{req: req, channelID: r.ID, name: r.Name}
	body, preview, kind, err := e.render(req, r.ID)
	if err != nil {
		return nil, err
	}
	st.body, st.kind = body, kind
	what := "message"
	if req.Tool == toolPostReport {
		what = "report"
	}
	after, _ := json.Marshal(map[string]any{"channel": st.label(), "message": preview}) // strings always encode
	st.plan = &pluginsdk.ToolPlan{
		Target:       st.label(),
		TargetKind:   kindMessage,
		Summary:      fmt.Sprintf("Post a %s to %s", what, st.label()),
		After:        after,
		Diff:         preview,
		Precondition: "channel:" + r.ID + ":" + r.Name,
	}
	if r.Type == roomPrivate {
		st.plan.Warnings = append(st.plan.Warnings, st.label()+" is a private group: everyone in it will see the "+what)
	}
	if r.ReadOnly {
		st.plan.Warnings = append(st.plan.Warnings, st.label()+" is read-only: the post fails unless the bot may post in read-only rooms")
	}
	return st, nil
}

// allowed reports whether tools.channels lets the tools post to a channel.
func (c *Config) allowed(name string) bool {
	return matchAny(c.Tools.Channels, name)
}

// resolve finds a channel or private group the bot belongs to by its name, and checks the pipeline catalogues it. The trigger resolves the channels it watches without tools.channels, which bounds posts only.
func (e *engine) resolve(ctx context.Context, ref string, forPost bool) (*room, error) {
	name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ref), "#"))
	rooms, err := e.sv.rooms(ctx, true)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(rooms, func(r room) bool { return strings.EqualFold(r.Name, name) })
	if i < 0 {
		return nil, fmt.Errorf("%w: the bot belongs to no channel called #%s", ErrNotFound, name)
	}
	r := &rooms[i]
	switch {
	case r.Archived:
		return nil, fmt.Errorf("%w: %s is archived", ErrOutOfScope, r.label())
	case !e.config.keep(r):
		return nil, fmt.Errorf("%w: %s is left out by the pipeline's channel settings", ErrOutOfScope, r.label())
	case forPost && !e.config.allowed(r.Name):
		return nil, fmt.Errorf("%w: %s is not in the pipeline's tools.channels setting", ErrOutOfScope, r.label())
	}
	if r.TeamID != "" && !e.config.IncludePrivate {
		teams, err := e.sv.teams(ctx)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(teams, func(t team) bool { return t.ID == r.TeamID && t.private() }) {
			return nil, fmt.Errorf("%w: %s is in a private team, which the pipeline leaves out", ErrOutOfScope, r.label())
		}
	}
	return r, nil
}

// wordJoiner is an invisible character that breaks Rocket.Chat's markdown syntax where it is put and reads the same.
const wordJoiner = "\u2060"

// noMentions breaks every @-mention, so nothing a post says can notify a person, a channel or everyone: Rocket.Chat reads @name, @all and @here only when the name follows the @ directly, and a word joiner after each @ stops that.
func noMentions(s string) string {
	return strings.ReplaceAll(s, "@", "@"+wordJoiner)
}

// restoreMentions undoes noMentions, for the text a delete's undo posts again.
func restoreMentions(s string) string {
	return strings.ReplaceAll(s, "@"+wordJoiner, "@")
}

// noCommand keeps a message from starting with a slash, which Rocket.Chat clients read as a slash command such as /kick.
func noCommand(s string) string {
	if strings.HasPrefix(s, "/") {
		return wordJoiner + s
	}
	return s
}

// askedBy words what asked for the tool, a task run, a chat turn or an MCP call.
func (e *engine) askedBy() string {
	origin, _ := pluginsdk.ParseOrigin(e.origin) // an origin that can't be read is worded as Marmot alone
	return origin.Label()
}

func (e *engine) footer() string {
	return "_Sent by " + noMentions(markdownEscape(oneLine(e.askedBy()))) + "_"
}

// markdownEscape escapes the characters that would end or restyle a span of Rocket.Chat markdown.
func markdownEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "[", `\[`, "]", `\]`).Replace(s)
}

// render builds the chat.postMessage body a post sends, a plain preview of it and its receipt kind.
func (e *engine) render(req pluginsdk.ToolRequest, roomID string) (map[string]any, string, string, error) {
	title, link := oneLine(req.StringParam("title")), req.StringParam("url")
	body := map[string]any{"roomId": roomID}
	if req.Tool == toolSendMessage {
		text := req.StringParam("text")
		if strings.TrimSpace(text) == "" {
			return nil, "", "", fmt.Errorf("%w: text is empty", ErrBadInput)
		}
		var b strings.Builder
		preview := ""
		kind := receiptPlain
		if title != "" {
			b.WriteString("**" + noMentions(markdownEscape(capText(title, maxTitleLen))) + "**\n\n")
			preview = title + "\n\n"
			kind = receiptRich
		}
		b.WriteString(noMentions(text))
		preview += text
		if link != "" {
			b.WriteString("\n\n[Open link](" + link + ")")
			kind = receiptRich
		}
		b.WriteString("\n\n" + e.footer())
		body["text"] = noCommand(b.String())
		return body, preview, kind, nil
	}
	text := req.StringParam("body")
	preview := title + "\n\n" + text
	fields, err := parseFields(req.StringParam("fields"))
	if err != nil {
		return nil, "", "", err
	}
	attachment := map[string]any{
		"title": noMentions(capText(title, maxTitleLen)),
		"text":  noMentions(text),
	}
	if link != "" {
		attachment["title_link"] = link
	}
	if len(fields) > 0 {
		var list []any
		preview += "\n"
		for _, f := range fields {
			list = append(list, map[string]any{"title": noMentions(f[0]), "value": noMentions(f[1]), "short": true})
			preview += "\n" + f[0] + ": " + f[1]
		}
		attachment["fields"] = list
	}
	body["text"] = e.footer()
	body["attachments"] = []any{attachment}
	return body, preview, receiptRich, nil
}

// parseFields reads a report's fields, one "Name: value" per line.
func parseFields(s string) ([][2]string, error) {
	var out [][2]string
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || name == "" || value == "" {
			return nil, fmt.Errorf("%w: each line of fields is Name: value, and %q is not", ErrBadInput, capText(line, 60))
		}
		if len(out) == maxFields {
			return nil, fmt.Errorf("%w: a report has at most %d fields", ErrBadInput, maxFields)
		}
		out = append(out, [2]string{capText(name, maxFieldNameLen), value})
	}
	return out, nil
}

// message is the part of a Rocket.Chat message the plugin reads. The author's username is decoded only as a fallback display name.
type message struct {
	ID       string `json:"_id"`
	RoomID   string `json:"rid"`
	Text     string `json:"msg"`
	Type     string `json:"t"`
	TS       string `json:"ts"`
	EditedAt string `json:"editedAt"`
	Author   struct {
		ID       string `json:"_id"`
		Username string `json:"username"`
		Name     string `json:"name"`
	} `json:"u"`
	Mentions []mention `json:"mentions"`
}

// mention is one user a message mentions: the bot's ID, or all or here.
type mention struct {
	ID string `json:"_id"`
}

func (e *engine) post(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	var made struct {
		Message message `json:"message"`
	}
	if err := e.sv.c.call(ctx, http.MethodPost, "/v1/chat.postMessage", st.body, &made); err != nil {
		return nil, wireError(fmt.Errorf("posting to %s: %w", st.label(), err))
	}
	chID, msgID := st.channelID, made.Message.ID
	if msgID == "" {
		return nil, fmt.Errorf("posting to %s: Rocket.Chat returned no message ID", st.label())
	}
	after, _ := json.Marshal(map[string]string{"channel_id": chID, "message_id": msgID}) // strings always encode
	return &pluginsdk.ToolResult{
		Target:     st.label(),
		TargetKind: kindMessage,
		Summary:    "Posted to " + st.label(),
		After:      after,
		Undo: &pluginsdk.ToolRequest{Tool: toolDeleteMessage, Params: map[string]any{
			"channel_id": chID, "message_id": msgID, "receipt": receipt(e.sv.c.token, st.kind, chID, msgID),
		}},
	}, nil
}

// receipt proves a message was posted by these tools with this token: an HMAC keyed by the token, over the receipt kind, the room and the message. Nothing without the token can make one, so delete_message cannot be pointed at someone else's message, or at the bot's other messages. A changed token makes older receipts unusable, which only means an old message must be deleted by hand.
func receipt(token, kind, channelID, messageID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-rocketchat message receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(kind + "\x00" + channelID + "\x00" + messageID))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

func (e *engine) lookDelete(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	chID, msgID, got := req.StringParam("channel_id"), req.StringParam("message_id"), req.StringParam("receipt")
	kind := ""
	for _, k := range []string{receiptPlain, receiptRich} {
		if hmac.Equal([]byte(got), []byte(receipt(e.sv.c.token, k, chID, msgID))) {
			kind = k
		}
	}
	if kind == "" {
		return nil, fmt.Errorf("%w: the receipt does not match the message", ErrNotOurs)
	}
	var out struct {
		Message message `json:"message"`
	}
	if err := e.sv.c.get(ctx, "/v1/chat.getMessage", url.Values{"msgId": {msgID}}, &out); err != nil {
		// Rocket.Chat answers 400 for a message that is gone.
		if s := statusOf(err); s == http.StatusBadRequest || s == http.StatusNotFound {
			return nil, fmt.Errorf("%w: the message is no longer there", ErrNotFound)
		}
		return nil, fmt.Errorf("reading the message: %w", err)
	}
	p := out.Message
	switch {
	case p.ID != msgID:
		return nil, fmt.Errorf("%w: the message is no longer there", ErrNotFound)
	case p.RoomID != chID:
		return nil, fmt.Errorf("%w: the message is not in that channel", ErrNotOurs)
	case p.Author.ID != e.sv.me.ID:
		return nil, fmt.Errorf("%w: the bot did not write the message", ErrNotOurs)
	}
	var info struct {
		Room room `json:"room"`
	}
	if err := e.sv.c.get(ctx, "/v1/rooms.info", url.Values{"roomId": {chID}}, &info); err != nil {
		return nil, fmt.Errorf("reading the channel: %w", err)
	}
	if info.Room.Type != roomPublic && info.Room.Type != roomPrivate {
		return nil, fmt.Errorf("%w: a direct message", ErrOutOfScope)
	}
	name := oneLine(info.Room.Name)
	if name == "" {
		name = chID
	}
	st := &state{req: req, channelID: chID, name: name}
	var warnings []string
	if text, ok := plainText(p.Text); kind == receiptPlain && p.EditedAt == "" && ok {
		st.text = text
	} else {
		warnings = append(warnings, "the message has a heading, a link or fields, or was edited, so deleting it cannot be undone by posting it again")
	}
	st.plan = &pluginsdk.ToolPlan{
		Target:       st.label(),
		TargetKind:   kindMessage,
		Summary:      "Delete a message posted to " + st.label(),
		Precondition: fmt.Sprintf("message:%s:%s:%s", chID, msgID, p.EditedAt),
		Warnings:     warnings,
	}
	if st.text != "" {
		st.plan.Before, _ = json.Marshal(map[string]string{"text": st.text}) // strings always encode
		st.plan.Diff = "- " + strings.ReplaceAll(st.text, "\n", "\n- ")
	}
	return st, nil
}

// footerStart returns where the footer that follows before starts in content, whichever kind of caller it names, or -1.
func footerStart(content, before string) int {
	start := -1
	for _, caller := range []string{"a Marmot task (run ", "Ask Marmot (turn ", "a Marmot MCP client (call "} {
		start = max(start, strings.LastIndex(content, before+"Sent by "+caller))
	}
	return start
}

// plainText recovers the text send_message was given from a plain message: the message without its footer, with the mentions it broke restored.
func plainText(content string) (string, bool) {
	i := footerStart(content, "\n\n_")
	if i < 0 || !strings.HasSuffix(content, ")_") {
		return "", false
	}
	text := content[:i]
	if strings.HasPrefix(text, wordJoiner+"/") {
		text = strings.TrimPrefix(text, wordJoiner)
	}
	text = restoreMentions(text)
	return text, strings.TrimSpace(text) != ""
}

func (e *engine) delete(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	msgID := st.req.StringParam("message_id")
	if err := e.sv.c.call(ctx, http.MethodPost, "/v1/chat.delete", map[string]string{"roomId": st.channelID, "msgId": msgID}, nil); err != nil {
		return nil, wireError(fmt.Errorf("deleting the message: %w", err))
	}
	result := &pluginsdk.ToolResult{
		Target:     st.label(),
		TargetKind: kindMessage,
		Summary:    "Deleted a message from " + st.label(),
		Before:     st.plan.Before,
	}
	if st.text != "" && len(st.text) <= pluginsdk.MaxStringParamLength {
		result.Undo = &pluginsdk.ToolRequest{Tool: toolSendMessage, Params: map[string]any{"channel": st.label(), "text": st.text}}
	}
	return result, nil
}
