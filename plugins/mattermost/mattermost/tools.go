package mattermost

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
	"path"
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
const kindMessage pluginsdk.TargetKind = "mattermost/message"

const (
	maxFields       = 25
	maxFieldNameLen = 150
	maxTitleLen     = 150
	receiptHexLen   = 32
	// idPattern is a Mattermost ID: 26 lowercase letters and digits.
	idPattern = `[a-z0-9]{26}`
)

// Post props the tools set. propOrigin names the task run, propKind what was posted and propText a plain message's text, so its delete can be undone.
const (
	propOrigin = "marmot_task_run"
	propKind   = "marmot_kind"
	propText   = "marmot_text"

	postMessage = "message"
	postTitled  = "titled"
	postReport  = "report"
)

// channelPattern is a channel named the way people write it, with its #, and with its team first when the account is in more than one team. Tools take names only, so the allow-list in tools.channels reads as the names people know.
const channelPattern = `([a-z0-9][a-z0-9_-]{0,63}/)?#[a-z0-9_-]{1,64}`

var channelParam = pluginsdk.ToolParam{
	Name: "channel", Description: "Channel to post in, by name with its #, such as #sales, or team/#sales when the account is in more than one team",
	Type: pluginsdk.ParamString, Required: true, MaxLength: 130, Pattern: channelPattern,
}

// ToolSpecs is the plugin's tool manifest. The tools post only to channels the runner's tools.channels allows and the pipeline catalogues, and delete only what they posted. None reaches a direct or group message.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:    toolSendMessage,
			Version: 1,
			Title:   "Send a message",
			Description: "Posts a message as the account to an unarchived channel listed in tools.channels, never a direct or group message, with a footer naming the task run. A title adds a heading and url a link under it, and @-mentions in the text never notify anyone. " +
				"Undone by deleting the message, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				{Name: "text", Description: "The message, in markdown. Short and specific", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "title", Description: "A heading shown above the text", Type: pluginsdk.ParamString, MaxLength: maxTitleLen},
				{Name: "url", Description: "A link shown under the text, such as the Marmot page the message is about", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: `https://[^\s<>()\[\]"]+`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteMessage,
		},
		{
			Name:    toolPostReport,
			Version: 1,
			Title:   "Post a report",
			Description: "Posts a report to an unarchived channel listed in tools.channels, never a direct or group message, with a footer naming the task run: a title, a markdown body and an optional table of fields, such as today's figures. @-mentions never notify anyone. " +
				"Undone by deleting the report, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				channelParam,
				{Name: "title", Description: "Report title, such as Sales, 4 December", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTitleLen},
				{Name: "body", Description: "Markdown. A short summary of what the figures show, with links to the evidence", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "fields", Description: "Optional figures, one per line as Name: value, such as Orders: 1,204. At most 25", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true},
				{Name: "url", Description: "A link the title opens, such as the task's result in Marmot", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: `https://[^\s<>()\[\]"]+`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteMessage,
		},
		{
			// Here as the inverse of the two posts. It deletes only a post one of them made, proven by the receipt they returned, which nothing else can make, and only when the account wrote it.
			Name:        toolDeleteMessage,
			Version:     1,
			Title:       "Delete a posted message",
			Description: "Deletes a message send_message or post_report posted, named by the channel, message and receipt they returned, so it cannot delete anyone else's message. A post made before the access token changed must be deleted in Mattermost. Undone by posting a plain message's text again.",
			Targets:     []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{
				{Name: "channel_id", Description: "Channel ID the message is in", Type: pluginsdk.ParamString, Required: true, MaxLength: 26, Pattern: idPattern},
				{Name: "message_id", Description: "The message's post ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 26, Pattern: idPattern},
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
	// ErrOutOfScope is returned for a channel tools.channels or the pipeline's filters leave out, an archived channel or a direct or group message.
	ErrOutOfScope = errors.New("outside what this pipeline's tools may post to")
	// ErrNotOurs is returned for a message the tools did not post.
	ErrNotOurs = errors.New("not posted by this plugin's tools")
	// ErrNotFound is returned for a channel or message the account cannot see.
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
	req     pluginsdk.ToolRequest
	team    string
	channel *channel
	// post is what a post sends.
	post map[string]any
	// text is a deleted plain message's text.
	text string
	plan *pluginsdk.ToolPlan
}

func (s *state) label() string { return s.team + "/#" + s.channel.Name }

func (e *engine) look(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	if req.Tool == toolDeleteMessage {
		return e.lookDelete(ctx, req)
	}
	t, ch, err := e.resolve(ctx, req.StringParam("channel"), true)
	if err != nil {
		return nil, err
	}
	st := &state{req: req, team: t.Name, channel: ch}
	post, preview, err := e.render(req, ch.ID)
	if err != nil {
		return nil, err
	}
	st.post = post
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
		Precondition: "channel:" + ch.ID + ":" + ch.Name,
	}
	if ch.Type == channelPrivate {
		st.plan.Warnings = append(st.plan.Warnings, st.label()+" is a private channel: everyone in it will see the "+what)
	}
	return st, nil
}

// allowed reports whether tools.channels lets the tools post to a channel.
func (c *Config) allowed(teamName, channelName string) bool {
	short := "#" + strings.ToLower(channelName)
	long := strings.ToLower(teamName) + "/" + short
	return slices.ContainsFunc(c.Tools.Channels, func(p string) bool {
		p = strings.ToLower(strings.TrimSpace(p))
		if !strings.Contains(p, "#") && !strings.Contains(p, "/") {
			p = "#" + p
		}
		a, _ := path.Match(p, short) // patterns were checked when the config loaded
		b, _ := path.Match(p, long)
		return a || b
	})
}

// resolve finds a channel the tools may post to, by its name and, when given, its team's. The trigger resolves the channels it watches without tools.channels, which bounds posts only.
func (e *engine) resolve(ctx context.Context, ref string, forPost bool) (*team, *channel, error) {
	teamName, name, _ := strings.Cut(ref, "#")
	teamName = strings.TrimSuffix(teamName, "/")
	teams, err := e.sv.teams(ctx, e.config)
	if err != nil {
		return nil, nil, err
	}
	type found struct {
		t  *team
		ch channel
	}
	var matches []found
	for i := range teams {
		t := &teams[i]
		if teamName != "" && !strings.EqualFold(t.Name, teamName) {
			continue
		}
		list, err := e.sv.channels(ctx, t.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("listing the channels of team %s: %w", t.Name, err)
		}
		for _, ch := range list {
			if strings.EqualFold(ch.Name, name) {
				matches = append(matches, found{t, ch})
			}
		}
	}
	switch len(matches) {
	case 0:
		return nil, nil, fmt.Errorf("%w: the account belongs to no channel called %s that the pipeline's teams hold", ErrNotFound, ref)
	case 1:
	default:
		return nil, nil, fmt.Errorf("%w: more than one team has a channel called #%s; name it as team/#%s", ErrBadInput, name, name)
	}
	t, ch := matches[0].t, &matches[0].ch
	label := t.Name + "/#" + ch.Name
	switch {
	case ch.Type != channelOpen && ch.Type != channelPrivate:
		return nil, nil, fmt.Errorf("%w: a direct or group message", ErrOutOfScope)
	case ch.archived():
		return nil, nil, fmt.Errorf("%w: %s is archived", ErrOutOfScope, label)
	case !e.config.keep(ch):
		return nil, nil, fmt.Errorf("%w: %s is left out by the pipeline's channel settings", ErrOutOfScope, label)
	case forPost && !e.config.allowed(t.Name, ch.Name):
		return nil, nil, fmt.Errorf("%w: %s is not in the pipeline's tools.channels setting", ErrOutOfScope, label)
	}
	return t, ch, nil
}

// noMentions breaks every @-mention, so nothing a post says can notify a person, a channel or everyone: a word joiner after each @ stops Mattermost reading a name there, and reads the same.
func noMentions(s string) string {
	return strings.ReplaceAll(s, "@", "@\u2060")
}

// askedBy words what asked for the tool, a task run, a chat turn or an MCP call.
func (e *engine) askedBy() string {
	origin, _ := pluginsdk.ParseOrigin(e.origin) // an origin that can't be read is worded as Marmot alone
	return origin.Label()
}

func (e *engine) footer() string {
	return "Sent by " + noMentions(oneLine(e.askedBy()))
}

// render builds the POST /posts body a post sends and a plain preview of it. The run is stamped in the post's props as well as its footer, so a post can be traced to the run that made it.
func (e *engine) render(req pluginsdk.ToolRequest, channelID string) (map[string]any, string, error) {
	title, link := oneLine(req.StringParam("title")), req.StringParam("url")
	props := map[string]any{propOrigin: e.origin, propKind: postMessage, "disable_group_highlight": true}
	post := map[string]any{"channel_id": channelID, "props": props}
	if req.Tool == toolSendMessage {
		text := req.StringParam("text")
		var b strings.Builder
		preview := ""
		if title != "" {
			b.WriteString("#### " + noMentions(capText(title, maxTitleLen)) + "\n\n")
			preview = title + "\n\n"
			props[propKind] = postTitled
		}
		b.WriteString(noMentions(text))
		preview += text
		if link != "" {
			b.WriteString("\n\n[Open link](" + link + ")")
		}
		b.WriteString("\n\n_" + e.footer() + "_")
		if title == "" && link == "" {
			props[propText] = text
		}
		post["message"] = b.String()
		return post, preview, nil
	}
	props[propKind] = postReport
	body := req.StringParam("body")
	preview := title + "\n\n" + body
	fields, err := parseFields(req.StringParam("fields"))
	if err != nil {
		return nil, "", err
	}
	var attFields []any
	for i, f := range fields {
		attFields = append(attFields, map[string]any{"title": noMentions(f[0]), "value": noMentions(f[1]), "short": true})
		if i == 0 {
			preview += "\n"
		}
		preview += "\n" + f[0] + ": " + f[1]
	}
	attachment := map[string]any{
		"fallback": noMentions(capText(title, maxTitleLen)),
		"title":    noMentions(capText(title, maxTitleLen)),
		"text":     noMentions(body),
		"footer":   e.footer(),
	}
	if link != "" {
		attachment["title_link"] = link
	}
	if len(attFields) > 0 {
		attachment["fields"] = attFields
	}
	props["attachments"] = []any{attachment}
	post["message"] = ""
	return post, preview, nil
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

type post struct {
	ID        string         `json:"id"`
	ChannelID string         `json:"channel_id"`
	UserID    string         `json:"user_id"`
	RootID    string         `json:"root_id"`
	Message   string         `json:"message"`
	Type      string         `json:"type"`
	CreateAt  int64          `json:"create_at"`
	UpdateAt  int64          `json:"update_at"`
	EditAt    int64          `json:"edit_at"`
	DeleteAt  int64          `json:"delete_at"`
	Props     map[string]any `json:"props"`
}

func (p *post) prop(key string) string {
	v, _ := p.Props[key].(string)
	return v
}

func (e *engine) post(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	var made post
	if err := e.sv.c.call(ctx, http.MethodPost, "/posts", st.post, &made); err != nil {
		return nil, wireError(fmt.Errorf("posting to %s: %w", st.label(), err))
	}
	if made.ChannelID == "" {
		made.ChannelID = st.channel.ID
	}
	after, _ := json.Marshal(map[string]string{"channel_id": made.ChannelID, "message_id": made.ID}) // strings always encode
	return &pluginsdk.ToolResult{
		Target:     st.label(),
		TargetKind: kindMessage,
		Summary:    "Posted to " + st.label(),
		After:      after,
		Undo: &pluginsdk.ToolRequest{Tool: toolDeleteMessage, Params: map[string]any{
			"channel_id": made.ChannelID, "message_id": made.ID, "receipt": receipt(e.sv.c.token, made.ChannelID, made.ID),
		}},
	}, nil
}

// receipt proves a post was made by these tools with this token: an HMAC keyed by the token, over the channel and post. Nothing without the token can make one, so delete_message cannot be pointed at someone else's post, or at the account's other posts. A changed token makes older receipts unusable, which only means an old post must be deleted by hand.
func receipt(token, channelID, postID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-mattermost post receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(channelID + "\x00" + postID))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

func (e *engine) lookDelete(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	chID, postID := req.StringParam("channel_id"), req.StringParam("message_id")
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(receipt(e.sv.c.token, chID, postID))) {
		return nil, fmt.Errorf("%w: the receipt does not match the message", ErrNotOurs)
	}
	var ch channel
	if err := e.sv.c.get(ctx, "/channels/"+url.PathEscape(chID), nil, &ch); err != nil {
		return nil, fmt.Errorf("reading the channel: %w", err)
	}
	if ch.Type != channelOpen && ch.Type != channelPrivate {
		return nil, fmt.Errorf("%w: a direct or group message", ErrOutOfScope)
	}
	var t team
	if err := e.sv.c.get(ctx, "/teams/"+url.PathEscape(ch.TeamID), nil, &t); err != nil {
		return nil, fmt.Errorf("reading the channel's team: %w", err)
	}
	var p post
	if err := e.sv.c.get(ctx, "/posts/"+url.PathEscape(postID), nil, &p); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("%w: the message is no longer there", ErrNotFound)
		}
		return nil, fmt.Errorf("reading the message: %w", err)
	}
	switch {
	case p.DeleteAt > 0:
		return nil, fmt.Errorf("%w: the message is no longer there", ErrNotFound)
	case p.ChannelID != chID:
		return nil, fmt.Errorf("%w: the message is not in that channel", ErrNotOurs)
	case p.UserID != e.sv.me.ID:
		return nil, fmt.Errorf("%w: the account did not write the message", ErrNotOurs)
	}
	st := &state{req: req, team: t.Name, channel: &ch}
	precondition := fmt.Sprintf("message:%s:%s:%d", chID, postID, p.EditAt)
	var warnings []string
	if p.prop(propKind) == postMessage && p.prop(propText) != "" && p.EditAt == 0 {
		st.text = p.prop(propText)
	} else {
		warnings = append(warnings, "the message has a heading, a link or fields, or was edited, so deleting it cannot be undone by posting it again")
	}
	st.plan = &pluginsdk.ToolPlan{
		Target:       st.label(),
		TargetKind:   kindMessage,
		Summary:      "Delete a message posted to " + st.label(),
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
	postID := st.req.StringParam("message_id")
	if err := e.sv.c.call(ctx, http.MethodDelete, "/posts/"+url.PathEscape(postID), nil, nil); err != nil {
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
