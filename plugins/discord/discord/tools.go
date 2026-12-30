package discord

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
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
const kindMessage pluginsdk.TargetKind = "discord/message"

const (
	// maxFields is the most fields a Discord embed holds.
	maxFields         = 25
	maxFieldNameBytes = 256
	maxTitleBytes     = 256
	// receiptHexLen is how much of the receipt's HMAC is kept: 128 bits.
	receiptHexLen = 32
)

// channelPattern is a channel named the way people write it, with its #.
// Tools take names only, so the allow-list in tools.channels reads as the
// names people know.
const channelPattern = `#[^\s#<>@:,]{1,100}`

var channelParam = pluginsdk.ToolParam{
	Name: "channel", Description: "Text or announcement channel to post in, by name with its #, such as #sales. It must be one the pipeline catalogs and tools.channels lists, and a name two channels share is refused",
	Type: pluginsdk.ParamString, Required: true, MaxLength: 101, Pattern: channelPattern,
}

// ToolSpecs is the plugin's tool manifest. The tools post only to text and
// announcement channels the runner's tools.channels allows and the pipeline
// catalogs, and delete only what they posted. None reads a message's
// content apart from the one being deleted, and none can reach a direct
// message.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolSendMessage,
			Version: 1,
			Title:   "Send a message",
			Description: "Posts a message as the bot to a channel of the Discord server listed in tools.channels, never a direct message, with a footer naming the task run. With a title it is posted as an embed, linked to url when given. Mentions in the text, @everyone and @here included, never notify anyone. " +
				"Undone by deleting the message, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				{Name: "text", Description: "The message, in Discord markdown. Short and specific", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "title", Description: "A title, which posts the message as an embed", Type: pluginsdk.ParamString, MaxLength: maxTitleBytes},
				{Name: "url", Description: "A link the title opens, such as the Marmot page the message is about", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: `https://[^\s<>"]+`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteMessage,
		},
		{
			Name:    toolPostReport,
			Version: 1,
			Title:   "Post a report",
			Description: "Posts a report as an embed to a channel of the Discord server listed in tools.channels, never a direct message, with a footer naming the task run: a title, a markdown body and an optional table of fields, such as today's figures. Mentions never notify anyone. " +
				"Undone by deleting the report, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				{Name: "title", Description: "Report title, such as Sales, 4 December", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTitleBytes},
				{Name: "body", Description: "Markdown. A short summary of what the figures show, with links to the evidence", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "fields", Description: "Optional figures, one per line as Name: value, such as Orders: 1,204. At most 25", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "url", Description: "A link the title opens, such as the task's result in Marmot", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: `https://[^\s<>"]+`},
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
			Description: "Deletes a message send_message or post_report posted, named by the channel, message and receipt they returned. Undone by posting the same text again as a new message, when the bot can read it.",
			Targets:     []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				{Name: "channel_id", Description: "Channel id the message is in", Type: pluginsdk.ParamString, Required: true, MaxLength: 21, Pattern: `[0-9]{15,21}`},
				{Name: "message_id", Description: "Message id", Type: pluginsdk.ParamString, Required: true, MaxLength: 21, Pattern: `[0-9]{15,21}`},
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
	// ErrOutOfScope is returned for a channel tools.channels or the pipeline's filters leave out, or one a message cannot be posted to.
	ErrOutOfScope = errors.New("outside what this pipeline's tools may post to")
	// ErrNotOurs is returned for a message the tools did not post.
	ErrNotOurs = errors.New("not posted by this plugin's tools")
	// ErrNoChannel is returned for a channel the server does not have, or has more than one of.
	ErrNoChannel = errors.New("no such channel")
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
	return &engine{config: config, token: token, c: newClient(s.api, token), origin: origin}, nil
}

// state is what a tool looked at, and the plan made from it.
type state struct {
	req     pluginsdk.ToolRequest
	channel *channel
	// message is what a post sends.
	message map[string]any
	// text is a deleted message's content, when the bot could read it.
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
	msg, preview, err := e.render(req)
	if err != nil {
		return nil, err
	}
	after, _ := json.Marshal(map[string]any{"channel": "#" + ch.Name, "message": preview}) // a map of strings always encodes
	what := "message"
	if req.Tool == toolPostReport {
		what = "report"
	}
	st := &state{req: req, channel: ch, message: msg}
	st.plan = &pluginsdk.ToolPlan{
		Target:       "#" + ch.Name,
		TargetKind:   kindMessage,
		Summary:      fmt.Sprintf("Post a %s to #%s", what, ch.Name),
		After:        after,
		Diff:         preview,
		Precondition: "channel:" + ch.ID + ":" + ch.Name,
	}
	if ch.hidden {
		st.plan.Warnings = append(st.plan.Warnings, "#"+ch.Name+" is a private channel: everyone in it will see the "+what)
	}
	return st, nil
}

// resolve finds a text or announcement channel by its name and checks the pipeline catalogs it. A post also needs the channel in tools.channels; the trigger resolves the channels it watches without it, because tools.channels bounds posts only.
func (e *engine) resolve(ctx context.Context, name string, forPost bool) (*channel, error) {
	want := strings.TrimPrefix(name, "#")
	chans, err := listChannels(ctx, e.c, e.config.GuildID)
	if err != nil {
		return nil, fmt.Errorf("listing Discord channels: %w", err)
	}
	var found []channel
	for _, ch := range chans {
		if strings.EqualFold(ch.Name, want) && slices.Contains(postable, ch.Type) {
			found = append(found, ch)
		}
	}
	switch {
	case len(found) == 0:
		return nil, fmt.Errorf("%w: the server has no text channel called #%s", ErrNoChannel, want)
	case len(found) > 1:
		return nil, fmt.Errorf("%w: the server has %d channels called #%s; rename one", ErrNoChannel, len(found), want)
	}
	ch := found[0]
	g, err := getGuild(ctx, e.c, e.config.GuildID)
	if err != nil {
		return nil, fmt.Errorf("reading the Discord server: %w", err)
	}
	ch.hidden = ch.private(g.ID, g.everyone())
	if !e.config.keep(ch.Name) || (ch.hidden && !e.config.IncludePrivate) {
		return nil, fmt.Errorf("%w: #%s is left out by the pipeline's channel settings", ErrOutOfScope, ch.Name)
	}
	if forPost && !e.config.allowed(ch.Name) {
		return nil, fmt.Errorf("%w: #%s is not in the pipeline's tools.channels setting", ErrOutOfScope, ch.Name)
	}
	return &ch, nil
}

// askedBy words what asked for the tool, a task run, a chat turn or an MCP call.
func (e *engine) askedBy() string {
	origin, _ := pluginsdk.ParseOrigin(e.origin) // an origin that can't be read is worded as Marmot alone
	return origin.Label()
}

// footer stamps what asked for the post, so a message can be traced to it.
func (e *engine) footer() string {
	return "Sent by " + noMentions(oneLine(e.askedBy()))
}

// wordJoiner is an invisible character that breaks a mention where it is put and reads the same.
const wordJoiner = "\u2060"

// bareMention is an @ that starts a word or a mention, as in @everyone, @here or <@123>, and not one inside an address or a link such as https://example.com/@ada.
var bareMention = regexp.MustCompile(`(^|[^A-Za-z0-9_./:@-])@`)

// noMentions breaks every @ that starts a word or a <@id> mention with a word joiner after it, so the text itself names nobody, on top of allowed_mentions, which stops Discord notifying anyone whatever the text says.
func noMentions(s string) string {
	return bareMention.ReplaceAllString(s, "${1}@"+wordJoiner)
}

// restoreMentions undoes noMentions, for the text a delete's undo posts again.
func restoreMentions(s string) string {
	return strings.ReplaceAll(s, "@"+wordJoiner, "@")
}

// render builds the message a post sends and a plain preview of it.
// allowed_mentions with no parse list means nothing in it pings anyone,
// whatever the text says, and noMentions breaks the mentions in the text
// as well.
func (e *engine) render(req pluginsdk.ToolRequest) (map[string]any, string, error) {
	msg := map[string]any{"allowed_mentions": map[string]any{"parse": []string{}}}
	title, link := req.StringParam("title"), req.StringParam("url")
	if req.Tool == toolSendMessage && title == "" {
		text := req.StringParam("text")
		msg["content"] = noMentions(text) + "\n-# " + e.footer()
		return msg, text, nil
	}
	embed := map[string]any{"title": noMentions(oneLine(title)), "footer": map[string]any{"text": e.footer()}}
	if link != "" {
		embed["url"] = link
	}
	preview := oneLine(title)
	if req.Tool == toolSendMessage {
		embed["description"] = noMentions(req.StringParam("text"))
		preview += "\n\n" + req.StringParam("text")
	} else {
		body := req.StringParam("body")
		embed["description"] = noMentions(body)
		preview += "\n\n" + body
		fields, err := parseFields(req.StringParam("fields"))
		if err != nil {
			return nil, "", err
		}
		if len(fields) > 0 {
			var rows []map[string]any
			preview += "\n"
			for _, f := range fields {
				rows = append(rows, map[string]any{"name": noMentions(f[0]), "value": noMentions(f[1]), "inline": true})
				preview += "\n" + f[0] + ": " + f[1]
			}
			embed["fields"] = rows
		}
	}
	msg["embeds"] = []any{embed}
	return msg, preview, nil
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
		out = append(out, [2]string{capText(name, maxFieldNameBytes), value})
	}
	return out, nil
}

func (e *engine) post(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	var posted struct {
		ID string `json:"id"`
	}
	if err := e.c.call(ctx, "POST", "/channels/"+st.channel.ID+"/messages", st.message, &posted); err != nil {
		if statusOf(err) == http.StatusForbidden {
			return nil, wireError(fmt.Errorf("the bot may not post in #%s; give it the View Channels and Send Messages permissions there: %w", st.channel.Name, err))
		}
		return nil, wireError(fmt.Errorf("posting to #%s: %w", st.channel.Name, err))
	}
	after, _ := json.Marshal(map[string]string{"channel_id": st.channel.ID, "message_id": posted.ID}) // strings always encode
	return &pluginsdk.ToolResult{
		Target:     "#" + st.channel.Name,
		TargetKind: kindMessage,
		Summary:    "Posted to #" + st.channel.Name,
		After:      after,
		Undo: &pluginsdk.ToolRequest{Tool: toolDeleteMessage, Params: map[string]any{
			"channel_id": st.channel.ID, "message_id": posted.ID, "receipt": receipt(e.token, st.channel.ID, posted.ID),
		}},
	}, nil
}

// receipt proves a message was posted by these tools with this bot: an
// HMAC keyed by the bot token, over the channel and message. Nothing
// without the token can make one, so delete_message cannot be pointed at
// someone else's message, or at the bot's chat notifications.
func receipt(token, channelID, messageID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-discord post receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(channelID + "\x00" + messageID))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

type message struct {
	ID              string            `json:"id"`
	Content         string            `json:"content"`
	EditedTimestamp string            `json:"edited_timestamp"`
	Embeds          []json.RawMessage `json:"embeds"`
}

func (e *engine) lookDelete(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	chID, msgID := req.StringParam("channel_id"), req.StringParam("message_id")
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(receipt(e.token, chID, msgID))) {
		return nil, fmt.Errorf("%w: the receipt does not match the message", ErrNotOurs)
	}
	var ch channel
	if err := e.c.call(ctx, "GET", "/channels/"+chID, nil, &ch); err != nil {
		return nil, fmt.Errorf("reading the channel: %w", err)
	}
	// A receipt is only ever made for a server channel, but the check
	// costs nothing and keeps direct messages out for certain.
	if ch.Type == chanDM || ch.Type == chanGroupDM || ch.GuildID != e.config.GuildID {
		return nil, fmt.Errorf("%w: the channel is not in this server", ErrOutOfScope)
	}
	st := &state{req: req, channel: &ch}
	precondition := "message:" + chID + ":" + msgID
	var warnings []string
	var msg message
	err := e.c.call(ctx, "GET", "/channels/"+chID+"/messages/"+msgID, nil, &msg)
	switch {
	case err == nil:
		precondition += ":" + msg.EditedTimestamp
		if len(msg.Embeds) == 0 && msg.Content != "" {
			st.text = stripFooter(msg.Content)
		}
	case statusOf(err) == http.StatusNotFound:
		return nil, fmt.Errorf("the message is no longer there: %w", err)
	case statusOf(err) == http.StatusForbidden:
		// Reading needs Read Message History, which the plugin does not ask for.
		warnings = append(warnings, "the bot cannot read #"+ch.Name+"'s history, so deleting the message cannot be undone by posting it again")
	default:
		return nil, fmt.Errorf("reading the message: %w", err)
	}
	if st.text == "" && err == nil {
		warnings = append(warnings, "the message is an embed, so deleting it cannot be undone by posting it again")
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

// footerStart returns where the footer that follows before starts in content, whichever kind of caller it names, or -1.
func footerStart(content, before string) int {
	start := -1
	for _, caller := range []string{"a Marmot task (run ", "Ask Marmot (turn ", "a Marmot MCP client (call "} {
		start = max(start, strings.LastIndex(content, before+"Sent by "+caller))
	}
	return start
}

// stripFooter removes the footer line render added and restores the mentions it broke, so posting the text again does not stamp the old run.
func stripFooter(content string) string {
	if i := footerStart(content, "\n-# "); i >= 0 {
		content = content[:i]
	}
	return restoreMentions(content)
}

func (e *engine) delete(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	chID, msgID := st.req.StringParam("channel_id"), st.req.StringParam("message_id")
	if err := e.c.call(ctx, "DELETE", "/channels/"+chID+"/messages/"+msgID, nil, nil); err != nil {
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
