package zulip

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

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
const kindMessage pluginsdk.TargetKind = "zulip/message"

const (
	maxFields       = 25
	maxFieldNameLen = 150
	maxTitleLen     = 150
	// maxTopicRunes is Zulip's default longest topic.
	maxTopicRunes = 60
	defaultTopic  = "Marmot"
	receiptHexLen = 32
	// idPattern is a Zulip channel or message ID.
	idPattern = `[1-9][0-9]{0,18}`
)

// Receipt kinds. A plain message can be posted again from its text, so its delete can be undone; anything with a heading, link or fields cannot. The kind is bound into the receipt, so delete_message learns it without trusting the caller.
const (
	receiptPlain = "plain"
	receiptRich  = "rich"
)

// channelPattern is a channel named the way people write it, with its #. Zulip channel names hold up to 60 characters, spaces included. Tools take names only, so the allow-list in tools.channels reads as the names people know.
const channelPattern = `#[^\x00-\x1f\x7f]{1,60}`

var (
	channelParam = pluginsdk.ToolParam{
		Name: "channel", Description: "Channel to post in, by name with its #, such as #sales",
		Type: pluginsdk.ParamString, Required: true, MaxLength: 241, Pattern: channelPattern,
	}
	topicParam = pluginsdk.ToolParam{
		Name: "topic", Description: "Topic to post under, such as Daily sales. Defaults to Marmot",
		Type: pluginsdk.ParamString, MaxLength: 240, Pattern: `[^\x00-\x1f\x7f]{1,60}`,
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
			Description: "Posts a message as the bot to an unarchived channel listed in tools.channels, never a direct message, with a footer naming the task run. A title adds a heading and url a link under it, and @-mentions in the text, @**all** and the other wildcards included, never notify anyone. " +
				"Undone by deleting the message, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				topicParam,
				{Name: "text", Description: "The message, in Zulip markdown. Short and specific", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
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
			Description: "Posts a report to an unarchived channel listed in tools.channels, never a direct message, with a footer naming the task run: a title, a markdown body and an optional table of fields, such as today's figures. @-mentions never notify anyone. " +
				"Undone by deleting the report, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				topicParam,
				{Name: "title", Description: "Report title, such as Sales, 4 December", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTitleLen},
				{Name: "body", Description: "Zulip markdown. A short summary of what the figures show, with links to the evidence", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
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
			Description: "Deletes a message send_message or post_report posted, named by the channel, message and receipt they returned, so it cannot delete anyone else's message. A message posted before the API key changed must be deleted in Zulip. Undone by posting a plain message's text again.",
			Targets:     []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				{Name: "channel_id", Description: "ID of the channel the message is in", Type: pluginsdk.ParamString, Required: true, MaxLength: 19, Pattern: idPattern},
				{Name: "message_id", Description: "The message's ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 19, Pattern: idPattern},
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
	channelID int64
	name      string
	// form is what a post sends, and kind its receipt kind.
	form url.Values
	kind string
	// text and topic are a deleted plain message's text and topic.
	text  string
	topic string
	plan  *pluginsdk.ToolPlan
}

func (s *state) label() string { return "#" + s.name }

func (e *engine) look(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	if req.Tool == toolDeleteMessage {
		return e.lookDelete(ctx, req)
	}
	ch, err := e.resolve(ctx, req.StringParam("channel"), true)
	if err != nil {
		return nil, err
	}
	st := &state{req: req, channelID: ch.StreamID, name: ch.Name}
	content, preview, kind, err := e.render(req)
	if err != nil {
		return nil, err
	}
	topic := strings.TrimSpace(req.StringParam("topic"))
	if topic == "" {
		topic = defaultTopic
	}
	if utf8.RuneCountInString(topic) > maxTopicRunes {
		return nil, fmt.Errorf("%w: a topic has at most %d characters", ErrBadInput, maxTopicRunes)
	}
	topic = noMentions(oneLine(topic))
	st.kind = kind
	st.form = url.Values{"type": {"stream"}, "to": {strconv.FormatInt(ch.StreamID, 10)}, "topic": {topic}, "content": {content}}
	what := "message"
	if req.Tool == toolPostReport {
		what = "report"
	}
	after, _ := json.Marshal(map[string]any{"channel": st.label(), "topic": topic, "message": preview}) // strings always encode
	st.plan = &pluginsdk.ToolPlan{
		Target:       st.label(),
		TargetKind:   kindMessage,
		Summary:      fmt.Sprintf("Post a %s to %s under %s", what, st.label(), topic),
		After:        after,
		Diff:         preview,
		Precondition: "channel:" + strconv.FormatInt(ch.StreamID, 10) + ":" + ch.Name,
	}
	if ch.InviteOnly {
		st.plan.Warnings = append(st.plan.Warnings, st.label()+" is a private channel: everyone in it will see the "+what)
	}
	if ch.WebPublic {
		st.plan.Warnings = append(st.plan.Warnings, st.label()+" is web-public: anyone on the internet can read the "+what)
	}
	return st, nil
}

// allowed reports whether tools.channels lets the tools post to a channel.
func (c *Config) allowed(channelName string) bool {
	return slices.ContainsFunc(c.Tools.Channels, func(p string) bool {
		return globMatch(strings.TrimPrefix(strings.TrimSpace(p), "#"), channelName)
	})
}

// resolve finds a channel the bot is subscribed to by its name. The trigger resolves the channels it watches without tools.channels, which bounds posts only.
func (e *engine) resolve(ctx context.Context, ref string, forPost bool) (*subscription, error) {
	name := strings.TrimSpace(strings.TrimPrefix(ref, "#"))
	subs, err := e.sv.subscriptions(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(subs, func(s subscription) bool { return strings.EqualFold(s.Name, name) })
	if i < 0 {
		return nil, fmt.Errorf("%w: the bot is subscribed to no channel called #%s", ErrNotFound, name)
	}
	ch := &subs[i]
	label := "#" + ch.Name
	switch {
	case ch.Archived:
		return nil, fmt.Errorf("%w: %s is archived", ErrOutOfScope, label)
	case !e.config.keep(ch):
		return nil, fmt.Errorf("%w: %s is left out by the pipeline's channel settings", ErrOutOfScope, label)
	case forPost && !e.config.allowed(ch.Name):
		return nil, fmt.Errorf("%w: %s is not in the pipeline's tools.channels setting", ErrOutOfScope, label)
	}
	return ch, nil
}

// wordJoiner is an invisible character that breaks Zulip's markdown syntax where it is put and reads the same.
const wordJoiner = "\u2060"

// noMentions breaks every @-mention, so nothing a post says can notify a person, a group or everyone: Zulip reads @**Name**, @*group* and the wildcards @**all**, @**everyone**, @**channel**, @**stream** and @**topic** only when the stars follow the @ directly, and a word joiner after each @ stops that.
func noMentions(s string) string {
	return strings.ReplaceAll(s, "@", "@"+wordJoiner)
}

// restoreMentions undoes noMentions, for the text a delete's undo posts again.
func restoreMentions(s string) string {
	return strings.ReplaceAll(s, "@"+wordJoiner, "@")
}

// noCommand keeps a message from starting with a slash, which Zulip reads as a widget command such as /poll.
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
	return "*Sent by " + noMentions(markdownEscape(oneLine(e.askedBy()))) + "*"
}

// markdownEscape escapes the characters that would end or restyle a span of Zulip markdown.
func markdownEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "`", "\\`", "|", `\|`, "[", `\[`, "]", `\]`).Replace(s)
}

// render builds a post's content, a plain preview of it and its receipt kind.
func (e *engine) render(req pluginsdk.ToolRequest) (string, string, string, error) {
	title, link := oneLine(req.StringParam("title")), req.StringParam("url")
	if req.Tool == toolSendMessage {
		text := req.StringParam("text")
		if strings.TrimSpace(text) == "" {
			return "", "", "", fmt.Errorf("%w: text is empty", ErrBadInput)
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
		return noCommand(b.String()), preview, kind, nil
	}
	body := req.StringParam("body")
	preview := title + "\n\n" + body
	fields, err := parseFields(req.StringParam("fields"))
	if err != nil {
		return "", "", "", err
	}
	var b strings.Builder
	heading := noMentions(markdownEscape(capText(title, maxTitleLen)))
	if link != "" {
		heading = "[" + heading + "](" + link + ")"
	}
	b.WriteString("**" + heading + "**\n\n")
	b.WriteString(noMentions(body))
	if len(fields) > 0 {
		b.WriteString("\n\n| Name | Value |\n| --- | --- |")
		preview += "\n"
		for _, f := range fields {
			b.WriteString("\n| " + noMentions(markdownEscape(f[0])) + " | " + noMentions(strings.ReplaceAll(f[1], "|", `\|`)) + " |")
			preview += "\n" + f[0] + ": " + f[1]
		}
	}
	b.WriteString("\n\n" + e.footer())
	return b.String(), preview, receiptRich, nil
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

// message is the part of a Zulip message the plugin reads. The sender's email in the same answers is never decoded.
type message struct {
	ID               int64           `json:"id"`
	Type             string          `json:"type"`
	StreamID         int64           `json:"stream_id"`
	SenderID         int64           `json:"sender_id"`
	SenderFullName   string          `json:"sender_full_name"`
	Subject          string          `json:"subject"`
	Content          string          `json:"content"`
	Timestamp        int64           `json:"timestamp"`
	LastEditAt       int64           `json:"last_edit_timestamp"`
	Flags            []string        `json:"flags"`
	DisplayRecipient json.RawMessage `json:"display_recipient"`
}

func (e *engine) post(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	var made struct {
		ID int64 `json:"id"`
	}
	// The key is the same for every retry of this one call, so a Zulip server that honours it never posts twice.
	if err := e.sv.c.call(ctx, http.MethodPost, "/messages", st.form, map[string]string{"Idempotency-Key": newUUID()}, &made); err != nil {
		return nil, wireError(fmt.Errorf("posting to %s: %w", st.label(), err))
	}
	chID, msgID := strconv.FormatInt(st.channelID, 10), strconv.FormatInt(made.ID, 10)
	after, _ := json.Marshal(map[string]string{"channel_id": chID, "message_id": msgID}) // strings always encode
	return &pluginsdk.ToolResult{
		Target:     st.label(),
		TargetKind: kindMessage,
		Summary:    "Posted to " + st.label(),
		After:      after,
		Undo: &pluginsdk.ToolRequest{Tool: toolDeleteMessage, Params: map[string]any{
			"channel_id": chID, "message_id": msgID, "receipt": receipt(e.sv.c.apiKey, st.kind, chID, msgID),
		}},
	}, nil
}

// newUUID is a random version 4 UUID, the form Zulip's Idempotency-Key takes.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand never fails on supported platforms
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// receipt proves a message was posted by these tools with this API key: an HMAC keyed by the key, over the receipt kind, the channel and the message. Nothing without the key can make one, so delete_message cannot be pointed at someone else's message, or at the bot's other messages. A changed key makes older receipts unusable, which only means an old message must be deleted by hand.
func receipt(apiKey, kind, channelID, messageID string) string {
	k := hmac.New(sha256.New, []byte(apiKey))
	k.Write([]byte("marmot-plugin-zulip message receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(kind + "\x00" + channelID + "\x00" + messageID))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

func (e *engine) lookDelete(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	chID, msgID, got := req.StringParam("channel_id"), req.StringParam("message_id"), req.StringParam("receipt")
	kind := ""
	for _, k := range []string{receiptPlain, receiptRich} {
		if hmac.Equal([]byte(got), []byte(receipt(e.sv.c.apiKey, k, chID, msgID))) {
			kind = k
		}
	}
	if kind == "" {
		return nil, fmt.Errorf("%w: the receipt does not match the message", ErrNotOurs)
	}
	var out struct {
		Message message `json:"message"`
	}
	if err := e.sv.c.get(ctx, "/messages/"+url.PathEscape(msgID), url.Values{"apply_markdown": {"false"}}, &out); err != nil {
		// Zulip answers 400 "Invalid message(s)" for a message that is gone.
		if ae := apiErrorOf(err); ae != nil && (ae.Status == http.StatusNotFound || (ae.Status == http.StatusBadRequest && strings.Contains(strings.ToLower(ae.Message), "invalid message"))) {
			return nil, fmt.Errorf("%w: the message is no longer there", ErrNotFound)
		}
		return nil, fmt.Errorf("reading the message: %w", err)
	}
	p := out.Message
	switch {
	case p.Type != "stream" && p.Type != "channel":
		return nil, fmt.Errorf("%w: a direct message", ErrOutOfScope)
	case strconv.FormatInt(p.StreamID, 10) != chID:
		return nil, fmt.Errorf("%w: the message is not in that channel", ErrNotOurs)
	case p.SenderID != e.sv.me.UserID:
		return nil, fmt.Errorf("%w: the bot did not write the message", ErrNotOurs)
	}
	var name string
	if err := json.Unmarshal(p.DisplayRecipient, &name); err != nil || oneLine(name) == "" {
		name = chID
	}
	st := &state{req: req, channelID: p.StreamID, name: oneLine(name), topic: oneLine(p.Subject)}
	var warnings []string
	if text, ok := e.plainText(p.Content); kind == receiptPlain && p.LastEditAt == 0 && ok {
		st.text = text
	} else {
		warnings = append(warnings, "the message has a heading, a link or fields, or was edited, so deleting it cannot be undone by posting it again")
	}
	st.plan = &pluginsdk.ToolPlan{
		Target:       st.label(),
		TargetKind:   kindMessage,
		Summary:      "Delete a message posted to " + st.label(),
		Precondition: fmt.Sprintf("message:%s:%s:%d", chID, msgID, p.LastEditAt),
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

// plainText recovers the text send_message was given from a plain message's raw content: the content without its footer, with the mentions it broke restored.
func (e *engine) plainText(content string) (string, bool) {
	i := footerStart(content, "\n\n*")
	if i < 0 || !strings.HasSuffix(content, ")*") {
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
	if err := e.sv.c.call(ctx, http.MethodDelete, "/messages/"+url.PathEscape(msgID), nil, nil, nil); err != nil {
		return nil, wireError(fmt.Errorf("deleting the message: %w", err))
	}
	result := &pluginsdk.ToolResult{
		Target:     st.label(),
		TargetKind: kindMessage,
		Summary:    "Deleted a message from " + st.label(),
		Before:     st.plan.Before,
	}
	if st.text != "" && len(st.text) <= pluginsdk.MaxStringParamLength {
		params := map[string]any{"channel": st.label(), "text": st.text}
		if st.topic != "" && utf8.RuneCountInString(st.topic) <= maxTopicRunes {
			params["topic"] = restoreMentions(st.topic)
		}
		result.Undo = &pluginsdk.ToolRequest{Tool: toolSendMessage, Params: params}
	}
	return result, nil
}
