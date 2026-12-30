package slack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tool names.
const (
	toolSendMessage   = "send_message"
	toolPostReport    = "post_report"
	toolDeleteMessage = "delete_message"
)

// kindMessage is the one kind of object the tools change.
const kindMessage pluginsdk.TargetKind = "slack/message"

const (
	maxFields = 25
	// fieldsPerSection is the most fields one Slack section block holds.
	fieldsPerSection = 10
	maxFieldNameLen  = 150
	// maxHeaderLen is the most a header block's text holds.
	maxHeaderLen = 150
	// maxSectionText is the most a section block's text holds.
	maxSectionText = 3000
	receiptHexLen  = 32
	// eventType marks the messages the tools post, in Slack message
	// metadata, with the run that posted them.
	eventType = "marmot_task_post"
)

// Kinds of post, in the metadata, so a delete knows whether the text can
// simply be posted again.
const (
	postMessage = "message"
	postTitled  = "titled"
	postReport  = "report"
)

// channelPattern is a channel named the way people write it, with its #.
// Tools take names only, so the allow-list in tools.channels reads as the
// names people know.
const channelPattern = `#[^\s#<>@:,|]{1,80}`

var channelParam = pluginsdk.ToolParam{
	Name: "channel", Description: "Channel to post in, by name with its #, such as #sales",
	Type: pluginsdk.ParamString, Required: true, MaxLength: 81, Pattern: channelPattern,
}

// ToolSpecs is the plugin's tool manifest. The tools post only to channels
// the runner's tools.channels allows and the pipeline keeps, and delete only
// what they posted. None reaches a direct message.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolSendMessage,
			Version: 1,
			Title:   "Send a message",
			Description: "Posts a message as the app to an unarchived channel listed in tools.channels, never a direct message, with a footer naming the task run. A title adds a header and url a link under it, and mentions in the text, @channel and @here included, never notify anyone. " +
				"Undone by deleting the message, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				{Name: "text", Description: "The message, in markdown. Short and specific", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "title", Description: "A header shown above the text", Type: pluginsdk.ParamString, MaxLength: maxHeaderLen},
				{Name: "url", Description: "A link shown under the text, such as the Marmot page the message is about", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: `https://[^\s<>|"]+`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteMessage,
		},
		{
			Name:    toolPostReport,
			Version: 1,
			Title:   "Post a report",
			Description: "Posts a report to an unarchived channel listed in tools.channels, never a direct message, with a footer naming the task run: a header, a markdown body and an optional table of fields, such as today's figures. Mentions never notify anyone. " +
				"Undone by deleting the report, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				{Name: "title", Description: "Report title, such as Sales, 4 December", Type: pluginsdk.ParamString, Required: true, MaxLength: maxHeaderLen},
				{Name: "body", Description: "Markdown. A short summary of what the figures show, with links to the evidence", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "fields", Description: "Optional figures, one per line as Name: value, such as Orders: 1,204. At most 25", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "url", Description: "A link shown under the report, such as the task's result in Marmot", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: `https://[^\s<>|"]+`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteMessage,
		},
		{
			// Here as the inverse of the two posts. It deletes only a
			// message one of them posted, proven by the receipt they
			// returned, which nothing else can make.
			Name:        toolDeleteMessage,
			Version:     1,
			Title:       "Delete a posted message",
			Description: "Deletes a message send_message or post_report posted, named by the channel, message and receipt they returned, so it cannot delete anyone else's message. A post made before the app's token rotated must be deleted in Slack. Undone by posting a plain message's text again, when the app can read the channel's history.",
			Targets:     []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				// C and G ids only: a direct message's id starts with D.
				{Name: "channel_id", Description: "Channel id the message is in", Type: pluginsdk.ParamString, Required: true, MaxLength: 24, Pattern: `[CG][A-Z0-9]{6,23}`},
				{Name: "message_id", Description: "The message's timestamp id", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: `[0-9]{9,12}\.[0-9]{6}`},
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
	e, err := s.engine(rawConfig, req.Origin)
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
	e, err := s.engine(rawConfig, req.Origin)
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
	// ErrNoChannel is returned for a channel or message the workspace does not have.
	ErrNoChannel = errors.New("not found")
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
	case errors.Is(err, ErrNoChannel):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, ErrBadInput):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch codeOf(err) {
	case "not_authed", "invalid_auth", "account_inactive", "token_revoked", "missing_scope", "not_in_channel", "restricted_action", "cant_delete_message":
		return status.Error(codes.PermissionDenied, err.Error())
	case "channel_not_found", "message_not_found":
		return status.Error(codes.NotFound, err.Error())
	case "is_archived":
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

type engine struct {
	config *Config
	token  string
	c      *client
	origin string
}

func (s *Source) engine(rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	return &engine{config: config, token: token, c: s.client(token), origin: origin}, nil
}

// state is what a tool looked at, and the plan made from it.
type state struct {
	req     pluginsdk.ToolRequest
	channel *channel
	// message is what a post sends.
	message map[string]any
	// text is a deleted plain message's text, when the app could read it.
	text string
	plan *pluginsdk.ToolPlan
}

func (e *engine) look(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	if req.Tool == toolDeleteMessage {
		return e.lookDelete(ctx, req)
	}
	ch, err := e.resolve(ctx, req.StringParam("channel"), true)
	if err != nil {
		return nil, err
	}
	msg, preview, err := e.render(req, ch.ID)
	if err != nil {
		return nil, err
	}
	what := "message"
	if req.Tool == toolPostReport {
		what = "report"
	}
	after, _ := json.Marshal(map[string]any{"channel": "#" + ch.Name, "message": preview}) // strings always encode
	st := &state{req: req, channel: ch, message: msg}
	st.plan = &pluginsdk.ToolPlan{
		Target:       "#" + ch.Name,
		TargetKind:   kindMessage,
		Summary:      fmt.Sprintf("Post a %s to #%s", what, ch.Name),
		After:        after,
		Diff:         preview,
		Precondition: "channel:" + ch.ID + ":" + ch.Name,
	}
	if !ch.IsMember {
		st.plan.Warnings = append(st.plan.Warnings, "the app is not in #"+ch.Name+": invite it there, or posting will fail")
	}
	if ch.IsPrivate {
		st.plan.Warnings = append(st.plan.Warnings, "#"+ch.Name+" is a private channel: everyone in it will see the "+what)
	}
	if ch.IsShared {
		st.plan.Warnings = append(st.plan.Warnings, "#"+ch.Name+" is shared with another organisation")
	}
	return st, nil
}

// resolve finds a channel by its name and checks the pipeline keeps it. A post also needs the channel in tools.channels; the trigger resolves the channels it watches without it, because tools.channels bounds posts only.
func (e *engine) resolve(ctx context.Context, name string, forPost bool) (*channel, error) {
	want := strings.ToLower(strings.TrimPrefix(name, "#"))
	chans, err := listChannels(ctx, e.c, e.config, false)
	if err != nil {
		return nil, fmt.Errorf("listing Slack channels: %w", err)
	}
	for i := range chans {
		ch := &chans[i]
		if strings.ToLower(ch.Name) != want {
			continue
		}
		switch {
		case ch.direct():
			return nil, fmt.Errorf("%w: a direct message", ErrOutOfScope)
		case ch.IsArchived:
			return nil, fmt.Errorf("%w: #%s is archived", ErrOutOfScope, ch.Name)
		case !e.config.keep(ch.Name) || (ch.IsPrivate && !e.config.IncludePrivate):
			return nil, fmt.Errorf("%w: #%s is left out by the pipeline's channel settings", ErrOutOfScope, ch.Name)
		case forPost && !e.config.allowed(ch.Name):
			return nil, fmt.Errorf("%w: #%s is not in the pipeline's tools.channels setting", ErrOutOfScope, ch.Name)
		}
		return ch, nil
	}
	return nil, fmt.Errorf("%w: the workspace has no channel called #%s that the app can see", ErrNoChannel, want)
}

var (
	mdLink    = regexp.MustCompile(`\[([^\]\n]+)\]\((https://[^\s()<>|]+)\)`)
	mdBold    = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	mdHeading = regexp.MustCompile(`(?m)^#{1,6}[ \t]+(.+)$`)
)

// escape makes text safe to put in Slack mrkdwn: <, > and & are the only
// characters Slack reads as markup, so with them escaped no text can
// write a mention such as <!channel> or <@U123>, or hide a link.
func escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// wordJoiner is an invisible character that breaks a mention where it is put and reads the same.
const wordJoiner = "\u2060"

// bareMention is an @ that starts a word, as in @here, @channel or @ada, and not one inside an address or a link such as https://example.com/@ada.
var bareMention = regexp.MustCompile(`(^|[^A-Za-z0-9_./:@-])@`)

// noMentions breaks every @ that starts a word with a word joiner after it, so a client or a mrkdwn parser that turns plain @here, @channel or @name into a mention cannot, whatever the text says.
func noMentions(s string) string {
	return bareMention.ReplaceAllString(s, "${1}@"+wordJoiner)
}

// mrkdwn turns the markdown a model writes into Slack's mrkdwn: links,
// bold and headings; everything else reads the same in both.
func mrkdwn(s string) string {
	s = noMentions(escape(s))
	s = mdLink.ReplaceAllString(s, "<$2|$1>")
	s = mdBold.ReplaceAllString(s, "*$1*")
	return mdHeading.ReplaceAllString(s, "*$1*")
}

// sections splits text into section blocks within Slack's size limit.
func sections(text string) []any {
	var out []any
	for text != "" {
		part := capText(text, maxSectionText)
		if part == "" {
			break
		}
		out = append(out, map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": part}})
		text = text[len(part):]
	}
	return out
}

// askedBy words what asked for the tool, a task run, a chat turn or an MCP call.
func (e *engine) askedBy() string {
	origin, _ := pluginsdk.ParseOrigin(e.origin) // an origin that can't be read is worded as Marmot alone
	return origin.Label()
}

func (e *engine) footer(link string) map[string]any {
	text := "Sent by " + escape(e.askedBy())
	if link != "" {
		text = "<" + link + "|Open link> · " + text
	}
	return map[string]any{"type": "context", "elements": []any{map[string]any{"type": "mrkdwn", "text": text}}}
}

// render builds the chat.postMessage request a post sends and a plain
// preview of it. The run is stamped in the message's metadata as well as
// its footer, so a message can be traced to the run that posted it.
func (e *engine) render(req pluginsdk.ToolRequest, channelID string) (map[string]any, string, error) {
	title, link := oneLine(req.StringParam("title")), req.StringParam("url")
	payload := map[string]any{"origin": e.origin, "kind": postMessage}
	var blocks []any
	var fallback, preview string
	if title != "" {
		blocks = append(blocks, map[string]any{"type": "header", "text": map[string]any{"type": "plain_text", "text": capText(title, maxHeaderLen)}})
		fallback, preview = noMentions(escape(title)), title+"\n\n"
		payload["kind"] = postTitled
	}
	if req.Tool == toolSendMessage {
		text := req.StringParam("text")
		blocks = append(blocks, sections(mrkdwn(text))...)
		preview += text
		if title == "" {
			fallback = noMentions(escape(text))
			payload["text"] = text
		}
	} else {
		payload["kind"] = postReport
		body := req.StringParam("body")
		blocks = append(blocks, sections(mrkdwn(body))...)
		preview += body
		fields, err := parseFields(req.StringParam("fields"))
		if err != nil {
			return nil, "", err
		}
		var group []any
		for i, f := range fields {
			group = append(group, map[string]any{"type": "mrkdwn", "text": "*" + noMentions(escape(f[0])) + "*\n" + noMentions(escape(f[1]))})
			if len(group) == fieldsPerSection || i == len(fields)-1 {
				blocks = append(blocks, map[string]any{"type": "section", "fields": group})
				group = nil
			}
			if i == 0 {
				preview += "\n"
			}
			preview += "\n" + f[0] + ": " + f[1]
		}
	}
	blocks = append(blocks, e.footer(link))
	return map[string]any{
		"channel":      channelID,
		"text":         capText(fallback, maxSectionText),
		"blocks":       blocks,
		"unfurl_links": false,
		"unfurl_media": false,
		"metadata":     map[string]any{"event_type": eventType, "event_payload": payload},
	}, preview, nil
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

func (e *engine) post(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	var posted struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	}
	if err := e.c.post(ctx, "chat.postMessage", st.message, &posted); err != nil {
		if codeOf(err) == "not_in_channel" {
			return nil, wireError(fmt.Errorf("the app is not in #%s; invite it there first: %w", st.channel.Name, err))
		}
		return nil, wireError(fmt.Errorf("posting to #%s: %w", st.channel.Name, err))
	}
	if posted.Channel == "" {
		posted.Channel = st.channel.ID
	}
	after, _ := json.Marshal(map[string]string{"channel_id": posted.Channel, "message_id": posted.TS}) // strings always encode
	return &pluginsdk.ToolResult{
		Target:     "#" + st.channel.Name,
		TargetKind: kindMessage,
		Summary:    "Posted to #" + st.channel.Name,
		After:      after,
		Undo: &pluginsdk.ToolRequest{Tool: toolDeleteMessage, Params: map[string]any{
			"channel_id": posted.Channel, "message_id": posted.TS, "receipt": receipt(e.token, posted.Channel, posted.TS),
		}},
	}, nil
}

// receipt proves a message was posted by these tools with this token: an
// HMAC keyed by the bot token, over the channel and message. Nothing
// without the token can make one, so delete_message cannot be pointed at
// someone else's message, or at the app's chat notifications. A rotated
// token makes older receipts unusable, which only means an old post must
// be deleted by hand.
func receipt(token, channelID, messageID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-slack post receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(channelID + "\x00" + messageID))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

type historyMessage struct {
	TS     string `json:"ts"`
	Edited *struct {
		TS string `json:"ts"`
	} `json:"edited"`
	Metadata *struct {
		EventType    string `json:"event_type"`
		EventPayload struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		} `json:"event_payload"`
	} `json:"metadata"`
}

func (e *engine) lookDelete(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	chID, ts := req.StringParam("channel_id"), req.StringParam("message_id")
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(receipt(e.token, chID, ts))) {
		return nil, fmt.Errorf("%w: the receipt does not match the message", ErrNotOurs)
	}
	var info struct {
		Channel channel `json:"channel"`
	}
	if err := e.c.get(ctx, "conversations.info", url.Values{"channel": {chID}}, &info); err != nil {
		return nil, fmt.Errorf("reading the channel: %w", err)
	}
	ch := info.Channel
	if ch.direct() {
		return nil, fmt.Errorf("%w: a direct message", ErrOutOfScope)
	}
	st := &state{req: req, channel: &ch}
	precondition := "message:" + chID + ":" + ts
	var warnings []string
	var hist struct {
		Messages []historyMessage `json:"messages"`
	}
	err := e.c.get(ctx, "conversations.history", url.Values{
		"channel": {chID}, "latest": {ts}, "oldest": {ts}, "inclusive": {"true"}, "limit": {"1"}, "include_all_metadata": {"true"},
	}, &hist)
	switch {
	case err == nil:
		if len(hist.Messages) == 0 || hist.Messages[0].TS != ts {
			return nil, fmt.Errorf("%w: the message is no longer there", ErrNoChannel)
		}
		m := hist.Messages[0]
		if m.Edited != nil {
			precondition += ":" + m.Edited.TS
		}
		if m.Metadata != nil && m.Metadata.EventType == eventType && m.Metadata.EventPayload.Kind == postMessage {
			st.text = m.Metadata.EventPayload.Text
		} else {
			warnings = append(warnings, "the message has a header or fields, so deleting it cannot be undone by posting it again")
		}
	case codeOf(err) == "missing_scope" || codeOf(err) == "not_in_channel":
		// Reading needs channels:history or groups:history, which posting does not.
		warnings = append(warnings, "the app cannot read #"+ch.Name+"'s history, so deleting the message cannot be undone by posting it again")
	default:
		return nil, fmt.Errorf("reading the message: %w", err)
	}
	st.plan = &pluginsdk.ToolPlan{
		Target:       "#" + ch.Name,
		TargetKind:   kindMessage,
		Summary:      "Delete a message posted to #" + ch.Name,
		Precondition: precondition,
		Warnings:     warnings,
	}
	if st.text != "" {
		st.plan.Before, _ = json.Marshal(map[string]string{"text": st.text}) // strings always encode
		st.plan.Diff = "- " + strings.ReplaceAll(st.text, "\n", "\n- ")
	}
	return st, nil
}

func (e *engine) delete(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	chID, ts := st.req.StringParam("channel_id"), st.req.StringParam("message_id")
	if err := e.c.post(ctx, "chat.delete", map[string]any{"channel": chID, "ts": ts}, nil); err != nil {
		return nil, wireError(fmt.Errorf("deleting the message: %w", err))
	}
	result := &pluginsdk.ToolResult{
		Target:     "#" + st.channel.Name,
		TargetKind: kindMessage,
		Summary:    "Deleted a message from #" + st.channel.Name,
		Before:     st.plan.Before,
	}
	if st.text != "" && len(st.text) <= pluginsdk.MaxStringParamLength {
		result.Undo = &pluginsdk.ToolRequest{Tool: toolSendMessage, Params: map[string]any{"channel": "#" + st.channel.Name, "text": st.text}}
	}
	return result, nil
}
