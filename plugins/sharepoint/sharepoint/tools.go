package sharepoint

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools read files, site pages and channel messages, post to channels, and write Markdown files in the libraries tools.libraries lists. Posts reach only the teams tools.teams lists. Nothing deletes or changes anything else: no tool touches permissions, sharing links, lists or files that are not Markdown.

// Target kinds, for policy to scope tools by what they touch.
const (
	kindFile    pluginsdk.TargetKind = "sharepoint/file"
	kindPage    pluginsdk.TargetKind = "sharepoint/page"
	kindChannel pluginsdk.TargetKind = "teams/channel"
	kindMessage pluginsdk.TargetKind = "teams/message"
)

// Tool names.
const (
	toolReadFile       = "read_file"
	toolReadPage       = "read_page"
	toolListMessages   = "list_channel_messages"
	toolPostMessage    = "post_channel_message"
	toolReplyMessage   = "reply_to_message"
	toolCreateMarkdown = "create_markdown_file"
	toolUpdateMarkdown = "update_markdown_file"
	toolDeleteMarkdown = "delete_markdown_file"
	toolRestoreVersion = "restore_file_version"
)

const (
	uuidChars = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	// maxReadText caps the text a read tool returns, well inside the SDK's cap on a read's output once encoded.
	maxReadText = 64 << 10
	// maxMessageText caps each message a listing returns.
	maxMessageText = 2 << 10
	// maxDownload bounds a file a read downloads: text beyond maxReadText is cut, and a Word document is unzipped in memory.
	maxDownload = 16 << 20
	// maxMarkdown is the largest Markdown file the write tools handle: what a tool parameter can carry, so a delete can always be undone by writing the content back.
	maxMarkdown         = pluginsdk.MaxLongStringParamLength
	maxPostText         = 4000
	defaultMessageCount = 20
	maxMessageCount     = 50
)

var (
	driveParam   = pluginsdk.ToolParam{Name: "drive_id", Description: "ID of the drive (document library or OneDrive) holding the file", Type: pluginsdk.ParamString, Required: true, MaxLength: 128, Pattern: `[A-Za-z0-9!_-]{1,128}`}
	itemParam    = pluginsdk.ToolParam{Name: "item_id", Description: "ID of the file in the drive", Type: pluginsdk.ParamString, Required: true, MaxLength: 128, Pattern: `[A-Za-z0-9!_-]{1,128}`}
	teamParam    = pluginsdk.ToolParam{Name: "team_id", Description: "ID of the team", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars}
	channelParam = pluginsdk.ToolParam{Name: "channel_id", Description: "ID of the channel, such as 19:abc@thread.tacv2", Type: pluginsdk.ParamString, Required: true, MaxLength: 160, Pattern: `19:[A-Za-z0-9_-]{1,128}@thread\.[a-z0-9]{1,16}`}
	// pathParam is a Markdown file's path from the top of the library: up to eight folders and a name ending in .md, without the characters SharePoint refuses in names.
	pathParam    = pluginsdk.ToolParam{Name: "path", Description: "Path of the Markdown file from the top of the library, such as Runbooks/orders.md", Type: pluginsdk.ParamString, Required: true, MaxLength: 400, Pattern: `([^/\\:*?"<>|#%\x00-\x1f]{1,100}/){0,8}[^/\\:*?"<>|#%\x00-\x1f]{1,100}\.md`}
	contentParam = pluginsdk.ToolParam{Name: "content", Description: "The whole file, in Markdown", Type: pluginsdk.ParamString, Required: true, MaxLength: maxMarkdown, Multiline: true}
	textParam    = pluginsdk.ToolParam{Name: "text", Description: "The message as plain text. Line breaks are kept; markup and mentions are shown as typed and ping nobody", Type: pluginsdk.ParamString, Required: true, MaxLength: maxPostText, Multiline: true}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolReadFile, Version: 1, Title: "Read a file's text",
			Description: "Returns the text of a file: a Markdown, text, CSV, JSON, YAML, XML or HTML file as it is, and a Word document's paragraphs. Cut at 64 KiB. Other files, and files outside the sites, teams and drives the pipeline names, are refused.",
			Targets:     []pluginsdk.TargetKind{kindFile}, Params: []pluginsdk.ToolParam{driveParam, itemParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolReadPage, Version: 1, Title: "Read a site page",
			Description: "Returns a SharePoint site page's title, description and the text of its text web parts, cut at 64 KiB. The site must be one the pipeline names.",
			Targets:     []pluginsdk.TargetKind{kindPage},
			Params: []pluginsdk.ToolParam{
				{Name: "site_id", Description: "ID of the site: host name, site collection ID and web ID joined by commas", Type: pluginsdk.ParamString, Required: true, MaxLength: 330, Pattern: `[A-Za-z0-9.-]{1,253},[0-9a-fA-F-]{36},[0-9a-fA-F-]{36}`},
				{Name: "page_id", Description: "ID of the page", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolListMessages, Version: 1, Title: "List recent channel messages",
			Description: "Returns a channel's most recent top-level messages, newest first: who sent each, when, and its text cut at 2 KiB. The team must be one the pipeline or its tools name.",
			Targets:     []pluginsdk.TargetKind{kindChannel},
			Params: []pluginsdk.ToolParam{teamParam, channelParam,
				{Name: "top", Description: "How many messages to return, from 1 to 50. Defaults to 20", Type: pluginsdk.ParamInt, Min: 1, Max: maxMessageCount},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolPostMessage, Version: 1, Title: "Post a channel message",
			Description: "Posts a plain text message to a Teams channel in an allowed team, as the signed-in person, so it needs a pipeline connected to Microsoft 365 or a delegated access token. A line names the task run that sent it, and mentions never ping anyone. Cannot be undone through Microsoft Graph, and people may read it at once.",
			Targets:     []pluginsdk.TargetKind{kindChannel},
			Params: []pluginsdk.ToolParam{teamParam, channelParam, textParam,
				{Name: "subject", Description: "An optional subject shown above the message", Type: pluginsdk.ParamString, MaxLength: 150},
			},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolReplyMessage, Version: 1, Title: "Reply to a channel message",
			Description: "Replies in the thread of a channel message in an allowed team, as the signed-in person, so it needs a pipeline connected to Microsoft 365 or a delegated access token. A line names the task run that sent it. Refused when the message changed after the plan. Cannot be undone through Microsoft Graph.",
			Targets:     []pluginsdk.TargetKind{kindMessage},
			Params: []pluginsdk.ToolParam{teamParam, channelParam,
				{Name: "message_id", Description: "ID of the message to reply to", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: `[0-9]{1,20}`},
				textParam,
			},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolCreateMarkdown, Version: 1, Title: "Create a Markdown file",
			Description: "Creates a Markdown file at a path in a library that tools may write to, and any folders on the way. Refused when a file is already there. Undone by deleting it.",
			Targets:     []pluginsdk.TargetKind{kindFile}, Params: []pluginsdk.ToolParam{driveParam, pathParam, contentParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDeleteMarkdown,
		},
		{
			Name: toolUpdateMarkdown, Version: 1, Title: "Update a Markdown file",
			Description: "Replaces the content of a Markdown file in a library that tools may write to, only if it has not changed since the plan. SharePoint keeps the old content as a version. Undone by restoring that version.",
			Targets:     []pluginsdk.TargetKind{kindFile}, Params: []pluginsdk.ToolParam{driveParam, pathParam, contentParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolRestoreVersion,
		},
		{
			Name: toolDeleteMarkdown, Version: 1, Title: "Delete a Markdown file",
			Description: "Moves a Markdown file of at most 64 KiB, in a library that tools may write to, to the site's recycle bin, only if it has not changed since the plan. Undone by creating it again with the same content.",
			Targets:     []pluginsdk.TargetKind{kindFile}, Params: []pluginsdk.ToolParam{driveParam, pathParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolCreateMarkdown,
		},
		{
			Name: toolRestoreVersion, Version: 1, Title: "Restore a file version",
			Description: "Makes an earlier version of a Markdown file, in a library that tools may write to, its current content again, only if the file has not changed since the plan. Undone by restoring the version that was current before.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Params: []pluginsdk.ToolParam{driveParam, itemParam,
				{Name: "version_id", Description: "ID of the version to restore, such as 3.0", Type: pluginsdk.ParamString, Required: true, MaxLength: 16, Pattern: `[0-9]{1,7}\.[0-9]{1,7}`},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolRestoreVersion,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a team or library the tools config does not list.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotReady is returned when the target is not in a state the tool can act on.
	ErrNotReady = errors.New("not in a state this tool can act on")
	// ErrUnsupported is returned for a file a read cannot turn into text.
	ErrUnsupported = errors.New("not a file this tool reads")
	// ErrNotFound is returned for a page or channel that Graph does not return and, in the same words, for one that discovery leaves out.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Microsoft 365, the connection may lack a permission: it needs Sites.Read.All for files and pages, or Sites.Selected with access to the site, and Channel.ReadBasic.All for channels. It may also be that the pipeline doesn't name its site, team or drive. Marmot also leaves out what only some people may see")
)

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	st, err := e.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return st.plan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

type engine struct {
	config *Config
	client *client
	limits *limits
	origin string
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The run that asked is stamped on every call, so Microsoft 365's audit log, which records each call's user agent, traces a change back to it.
	c, err := newClient(ctx, config, s, "marmot-plugin-sharepoint ("+req.Origin+")")
	if err != nil {
		return nil, err
	}
	return &engine{config: config, client: c, limits: newLimits(c, false), origin: req.Origin}, nil
}

// fingerprint is a precondition over the state a plan looked at.
func fingerprint(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// state is what a write looked at, and the plan made from it.
type state struct {
	plan *pluginsdk.ToolPlan
	item *driveItem
	// version is the file's current version when the plan was made.
	version string
	// content is the file's current content, for a delete's undo.
	content string
	channel *channel
	message *chatMessage
}

type chatMessage struct {
	ID              string      `json:"id"`
	ETag            string      `json:"etag"`
	MessageType     string      `json:"messageType"`
	CreatedDateTime string      `json:"createdDateTime"`
	DeletedDateTime *string     `json:"deletedDateTime"`
	Subject         string      `json:"subject"`
	From            identitySet `json:"from"`
	WebURL          string      `json:"webUrl"`
	Body            struct {
		ContentType string `json:"contentType"`
		Content     string `json:"content"`
	} `json:"body"`
}

// text is a message's body as plain text.
func (m *chatMessage) text() string {
	if strings.EqualFold(m.Body.ContentType, "html") {
		return htmlToText(m.Body.Content)
	}
	return tidy(m.Body.Content)
}

func (e *engine) teamInScope(team string) error {
	if !containsFold(e.config.Tools.Teams, team) {
		return fmt.Errorf("%w: team %s is not in tools.teams", ErrOutOfScope, team)
	}
	return nil
}

func (e *engine) libraryInScope(drive string) error {
	// Drive ids are case sensitive.
	for _, d := range e.config.Tools.Libraries {
		if d == drive {
			return nil
		}
	}
	return fmt.Errorf("%w: drive %s is not in tools.libraries", ErrOutOfScope, drive)
}

// siteNamed reports whether match holds for a site discovery reads: one the config names, or that of a team it names. It asks for sites one at a time and stops at the first match. A site that cannot be read does not stop it; unless one that can matches, a failure that may pass is returned.
func (e *engine) siteNamed(ctx context.Context, match func(siteID string) (bool, error)) (bool, error) {
	var paths []string
	for _, s := range e.config.Sites {
		ref, err := siteRef(s)
		if err != nil {
			return false, err
		}
		paths = append(paths, ref)
	}
	// The sites named by ID need no request, so they come first.
	slices.SortStableFunc(paths, func(a, b string) int { return strings.Count(b, ",") - strings.Count(a, ",") })
	if e.config.IncludeTeamSites {
		for _, t := range e.config.Teams {
			paths = append(paths, teamSitePath(t))
		}
	}
	var failed error
	for _, p := range paths {
		id := strings.TrimPrefix(p, "/sites/")
		if !siteIDPattern.MatchString(id) {
			s, err := e.client.getSite(ctx, p)
			if err != nil {
				failed = unreadSite(failed, fmt.Errorf("looking up the sites the pipeline names: %w", err))
				continue
			}
			id = s.ID
		}
		ok, err := match(id)
		if ok {
			return true, nil
		}
		if err != nil {
			failed = unreadSite(failed, err)
		}
	}
	return false, failed
}

// unreadSite logs why a site the pipeline names could not be read, and keeps the first failure that is not Graph having no such site for the account.
func unreadSite(failed, err error) error {
	log.Warn().Err(err).Msg("Could not read a site the pipeline names; the others are still looked at")
	if failed == nil && !absent(err) {
		return err
	}
	return failed
}

// driveNamed reports whether a drive is one discovery reads or tools may write to.
func (e *engine) driveNamed(ctx context.Context, id string) (bool, error) {
	// Drive ids are case sensitive.
	if slices.Contains(e.config.Drives, id) || slices.Contains(e.config.Tools.Libraries, id) {
		return true, nil
	}
	return e.siteNamed(ctx, func(siteID string) (bool, error) {
		drives, err := list[drive](ctx, e.client, "/sites/"+siteID+"/drives")
		if err != nil {
			return false, fmt.Errorf("listing the libraries of the sites the pipeline names: %w", err)
		}
		return slices.ContainsFunc(drives, func(d drive) bool { return d.ID == id }), nil
	})
}

// absent reports whether Graph has nothing at a path that the account may see.
func absent(err error) bool {
	s := statusOf(err)
	return s == http.StatusNotFound || s == http.StatusForbidden
}

func channelPath(req pluginsdk.ToolRequest) string {
	return "/teams/" + strings.ToLower(req.StringParam("team_id")) + "/channels/" + req.StringParam("channel_id")
}

// openChannel reads the channel a request names, refusing one that is not for the whole team in the words for one that is not there.
func (e *engine) openChannel(ctx context.Context, req pluginsdk.ToolRequest) (*channel, error) {
	var ch channel
	_, err := e.client.do(ctx, http.MethodGet, channelPath(req), nil, &ch)
	if err != nil && !absent(err) {
		return nil, fmt.Errorf("reading the channel: %w", err)
	}
	if statusOf(err) == http.StatusForbidden {
		log.Warn().Msg("Microsoft Graph refused to read a channel; the account may not see it, or lacks Channel.ReadBasic.All")
	}
	if err != nil || !ch.forWholeTeam() {
		return nil, fmt.Errorf("channel %s: %w", req.StringParam("channel_id"), ErrNotFound)
	}
	return &ch, nil
}

// markdownPath checks a path a tool was given and returns it escaped for a request, segment by segment.
func markdownPath(p string) (string, error) {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		if strings.TrimSpace(part) == "" || part == "." || part == ".." || strings.HasSuffix(part, ".") || strings.HasPrefix(part, " ") || strings.HasSuffix(part, " ") {
			return "", fmt.Errorf("%w: %q is not a file path SharePoint takes", ErrNotReady, p)
		}
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/"), nil
}

// itemByPath reads a drive item by its path, or returns nil when there is none.
func (e *engine) itemByPath(ctx context.Context, drive, p string) (*driveItem, error) {
	escaped, err := markdownPath(p)
	if err != nil {
		return nil, err
	}
	var item driveItem
	if _, err := e.client.do(ctx, http.MethodGet, "/drives/"+drive+"/root:/"+escaped, nil, &item); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("reading %s: %w", p, err)
	}
	return &item, nil
}

func (e *engine) itemByID(ctx context.Context, drive, id string) (*driveItem, error) {
	var item driveItem
	if _, err := e.client.do(ctx, http.MethodGet, "/drives/"+drive+"/items/"+id, nil, &item); err != nil {
		return nil, fmt.Errorf("reading file %s: %w", id, err)
	}
	return &item, nil
}

// hidden reports whether only some may see an item, which the tools then answer for as if it were not there. What Graph does not tell stays open to them.
func (e *engine) hidden(ctx context.Context, drive string, item *driveItem) (bool, error) {
	if e.config.IncludeLimited || item == nil {
		return false, nil
	}
	seen, err := e.limits.file(ctx, drive, item.ID)
	return seen == limited, err
}

// notFoundOr is err, or that there is no such thing.
func notFoundOr(err error, what string) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("%s: %w", what, ErrNotFound)
}

// download reads a file's content, following Graph's redirect to the download URL, which carries its own short-lived authorisation.
func (e *engine) download(ctx context.Context, drive, id string, limit int64) ([]byte, error) {
	_, raw, err := e.client.send(ctx, request{method: http.MethodGet, path: "/drives/" + drive + "/items/" + id + "/content", limit: limit})
	if err != nil {
		return nil, fmt.Errorf("downloading file %s: %w", id, err)
	}
	return raw, nil
}

// currentVersion is the id of a file's current version, the first one Graph lists.
func (e *engine) versions(ctx context.Context, drive, id string) ([]string, error) {
	type version struct {
		ID string `json:"id"`
	}
	vs, err := list[version](ctx, e.client, "/drives/"+drive+"/items/"+id+"/versions")
	if err != nil {
		return nil, fmt.Errorf("listing the versions of file %s: %w", id, err)
	}
	ids := make([]string, 0, len(vs))
	for _, v := range vs {
		ids = append(ids, v.ID)
	}
	return ids, nil
}

func isMarkdown(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), ".md")
}

func fileTarget(drive, p string) string { return "file/" + drive + "/" + p }

// plan reads the state a write depends on and returns the plan with what execute needs.
func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	switch req.Tool {
	case toolPostMessage, toolReplyMessage:
		team := strings.ToLower(req.StringParam("team_id"))
		if err := e.teamInScope(team); err != nil {
			return nil, err
		}
		ch, err := e.openChannel(ctx, req)
		if err != nil {
			return nil, err
		}
		if ch.IsArchived {
			return nil, fmt.Errorf("channel %s is archived: %w", oneLine(ch.DisplayName), ErrNotReady)
		}
		name := oneLine(ch.DisplayName)
		body := messageBody(req.StringParam("text"), e.origin)
		st := &state{channel: ch}
		st.plan = &pluginsdk.ToolPlan{
			Target: "channel/" + team + "/" + ch.ID, TargetKind: kindChannel,
			Summary:      "Post a message to channel " + name,
			After:        mustJSON(map[string]any{"channel": name, "text": req.StringParam("text"), "subject": req.StringParam("subject")}),
			Diff:         req.StringParam("text"),
			Precondition: fingerprint(req.Tool, ch.ID, ch.DisplayName, ch.MembershipType, body),
			Warnings:     []string{"A message cannot be deleted through Microsoft Graph once posted; people may read it at once."},
		}
		if req.Tool == toolReplyMessage {
			var m chatMessage
			if _, err := e.client.do(ctx, http.MethodGet, channelPath(req)+"/messages/"+req.StringParam("message_id"), nil, &m); err != nil {
				return nil, fmt.Errorf("reading the message: %w", err)
			}
			if m.DeletedDateTime != nil && *m.DeletedDateTime != "" {
				return nil, fmt.Errorf("message %s was deleted: %w", m.ID, ErrNotReady)
			}
			st.message = &m
			st.plan.Target = "message/" + team + "/" + ch.ID + "/" + m.ID
			st.plan.TargetKind = kindMessage
			st.plan.Summary = "Reply to a message from " + m.From.name() + " in channel " + name
			st.plan.Before = mustJSON(map[string]any{"message": capText(m.text(), 512)})
			st.plan.Precondition = fingerprint(req.Tool, ch.ID, ch.DisplayName, ch.MembershipType, m.ID, m.ETag, body)
		}
		return st, nil

	case toolCreateMarkdown, toolUpdateMarkdown, toolDeleteMarkdown:
		drive, p := req.StringParam("drive_id"), req.StringParam("path")
		if err := e.libraryInScope(drive); err != nil {
			return nil, err
		}
		item, err := e.itemByPath(ctx, drive, p)
		if err != nil {
			return nil, err
		}
		if hidden, err := e.hidden(ctx, drive, item); err != nil {
			return nil, err
		} else if hidden {
			item = nil
		}
		target := fileTarget(drive, p)
		if req.Tool == toolCreateMarkdown {
			if item != nil {
				return nil, fmt.Errorf("%s already exists; update it instead: %w", p, ErrNotReady)
			}
			content := req.StringParam("content")
			return &state{plan: &pluginsdk.ToolPlan{
				Target: target, TargetKind: kindFile,
				Summary:      "Create " + p,
				After:        mustJSON(map[string]any{"path": p, "bytes": len(content)}),
				Diff:         diffLines("", content),
				Precondition: fingerprint(req.Tool, drive, p, "absent", content),
			}}, nil
		}
		if item == nil {
			return nil, status.Error(codes.NotFound, p+" does not exist")
		}
		if item.File == nil || !isMarkdown(item.Name) {
			return nil, fmt.Errorf("%s is not a Markdown file: %w", p, ErrNotReady)
		}
		if item.Size > maxMarkdown {
			return nil, fmt.Errorf("%s is larger than 64 KiB, more than a tool can write back: %w", p, ErrNotReady)
		}
		raw, err := e.download(ctx, drive, item.ID, maxMarkdown+1)
		if err != nil {
			return nil, err
		}
		if len(raw) > maxMarkdown {
			return nil, fmt.Errorf("%s is larger than 64 KiB, more than a tool can write back: %w", p, ErrNotReady)
		}
		current := string(raw)
		st := &state{item: item, content: current}
		if req.Tool == toolDeleteMarkdown {
			st.plan = &pluginsdk.ToolPlan{
				Target: target, TargetKind: kindFile,
				Summary:      "Move " + p + " to the recycle bin",
				Before:       mustJSON(map[string]any{"path": p, "bytes": len(current)}),
				Diff:         diffLines(current, ""),
				Precondition: fingerprint(req.Tool, drive, item.ID, item.ETag, current),
			}
			return st, nil
		}
		vs, err := e.versions(ctx, drive, item.ID)
		if err != nil {
			return nil, err
		}
		if len(vs) == 0 {
			return nil, fmt.Errorf("the library keeps no versions of %s, so the change could not be undone: %w", p, ErrNotReady)
		}
		st.version = vs[0]
		content := req.StringParam("content")
		if content == current {
			return nil, fmt.Errorf("%s already has this content: %w", p, ErrNotReady)
		}
		st.plan = &pluginsdk.ToolPlan{
			Target: target, TargetKind: kindFile,
			Summary:      "Replace the content of " + p,
			Before:       mustJSON(map[string]any{"version": st.version, "bytes": len(current)}),
			After:        mustJSON(map[string]any{"bytes": len(content)}),
			Diff:         diffLines(current, content),
			Precondition: fingerprint(req.Tool, drive, item.ID, item.ETag, st.version, content),
		}
		return st, nil

	case toolRestoreVersion:
		drive, id, want := req.StringParam("drive_id"), req.StringParam("item_id"), req.StringParam("version_id")
		if err := e.libraryInScope(drive); err != nil {
			return nil, err
		}
		item, err := e.itemByID(ctx, drive, id)
		if absent(err) {
			return nil, notFoundOr(nil, "file "+id)
		}
		if err != nil {
			return nil, err
		}
		if hidden, err := e.hidden(ctx, drive, item); err != nil || hidden {
			return nil, notFoundOr(err, "file "+id)
		}
		if item.File == nil || !isMarkdown(item.Name) {
			return nil, fmt.Errorf("file %s is not a Markdown file: %w", id, ErrNotReady)
		}
		vs, err := e.versions(ctx, drive, id)
		if err != nil {
			return nil, err
		}
		if len(vs) == 0 {
			return nil, status.Error(codes.NotFound, "file "+id+" has no versions")
		}
		found := false
		for _, v := range vs {
			found = found || v == want
		}
		if !found {
			return nil, status.Error(codes.NotFound, "file "+id+" has no version "+want)
		}
		if vs[0] == want {
			return nil, fmt.Errorf("version %s is already the current one: %w", want, ErrNotReady)
		}
		return &state{item: item, version: vs[0], plan: &pluginsdk.ToolPlan{
			Target: "file/" + drive + "/" + id, TargetKind: kindFile,
			Summary:      "Restore version " + want + " of " + oneLine(item.Name),
			Before:       mustJSON(map[string]any{"version": vs[0]}),
			After:        mustJSON(map[string]any{"restored": want}),
			Precondition: fingerprint(req.Tool, drive, id, item.ETag, vs[0], want),
		}}, nil
	}
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolReadFile:
		return e.readFile(ctx, req)
	case toolReadPage:
		return e.readPage(ctx, req)
	case toolListMessages:
		return e.listMessages(ctx, req)
	}

	st, err := e.plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if st.plan.Precondition != req.Precondition {
		return nil, ErrStale
	}
	result := &pluginsdk.ToolResult{Target: st.plan.Target, TargetKind: st.plan.TargetKind, Before: st.plan.Before, After: st.plan.After}
	switch req.Tool {
	case toolPostMessage, toolReplyMessage:
		body := map[string]any{"body": map[string]any{"contentType": "html", "content": messageBody(req.StringParam("text"), e.origin)}}
		p := channelPath(req) + "/messages"
		if req.Tool == toolReplyMessage {
			p += "/" + st.message.ID + "/replies"
		} else if subject := oneLine(req.StringParam("subject")); subject != "" {
			body["subject"] = subject
		}
		var posted chatMessage
		if _, err := e.client.do(ctx, http.MethodPost, p, body, &posted); err != nil {
			return nil, fmt.Errorf("posting the message: %w", err)
		}
		result.Summary = "Posted a message to channel " + oneLine(st.channel.DisplayName)
		if req.Tool == toolReplyMessage {
			result.Summary = "Replied in a thread of channel " + oneLine(st.channel.DisplayName)
		}
		result.After = mustJSON(map[string]any{"message_id": posted.ID, "url": posted.WebURL})
	case toolCreateMarkdown:
		escaped, _ := markdownPath(req.StringParam("path"))
		var created driveItem
		// conflictBehavior=fail refuses a file that appeared after the plan.
		_, raw, err := e.client.send(ctx, request{
			method: http.MethodPut, path: "/drives/" + req.StringParam("drive_id") + "/root:/" + escaped + ":/content?@microsoft.graph.conflictBehavior=fail",
			raw: []byte(req.StringParam("content")), rawType: "text/markdown",
		})
		if err != nil {
			if statusOf(err) == http.StatusConflict {
				return nil, ErrStale
			}
			return nil, fmt.Errorf("creating the file: %w", err)
		}
		_ = json.Unmarshal(raw, &created)
		result.Summary = "Created " + req.StringParam("path")
		result.After = mustJSON(map[string]any{"item_id": created.ID, "url": created.WebURL})
		result.Undo = &pluginsdk.ToolRequest{Tool: toolDeleteMarkdown, Params: map[string]any{"drive_id": req.StringParam("drive_id"), "path": req.StringParam("path")}}
	case toolUpdateMarkdown:
		if _, _, err := e.client.send(ctx, request{
			method: http.MethodPut, path: "/drives/" + req.StringParam("drive_id") + "/items/" + st.item.ID + "/content",
			raw: []byte(req.StringParam("content")), rawType: "text/markdown", headers: map[string]string{"If-Match": st.item.ETag},
		}); err != nil {
			if statusOf(err) == http.StatusPreconditionFailed {
				return nil, ErrStale
			}
			return nil, fmt.Errorf("updating the file: %w", err)
		}
		result.Summary = "Replaced the content of " + req.StringParam("path") + "; version " + st.version + " keeps the old content"
		result.Undo = &pluginsdk.ToolRequest{Tool: toolRestoreVersion, Params: map[string]any{"drive_id": req.StringParam("drive_id"), "item_id": st.item.ID, "version_id": st.version}}
	case toolDeleteMarkdown:
		if _, _, err := e.client.send(ctx, request{
			method: http.MethodDelete, path: "/drives/" + req.StringParam("drive_id") + "/items/" + st.item.ID,
			headers: map[string]string{"If-Match": st.item.ETag},
		}); err != nil {
			if statusOf(err) == http.StatusPreconditionFailed {
				return nil, ErrStale
			}
			return nil, fmt.Errorf("deleting the file: %w", err)
		}
		result.Summary = "Moved " + req.StringParam("path") + " to the recycle bin"
		result.Undo = &pluginsdk.ToolRequest{Tool: toolCreateMarkdown, Params: map[string]any{"drive_id": req.StringParam("drive_id"), "path": req.StringParam("path"), "content": st.content}}
	case toolRestoreVersion:
		drive, id := req.StringParam("drive_id"), req.StringParam("item_id")
		if _, err := e.client.do(ctx, http.MethodPost, "/drives/"+drive+"/items/"+id+"/versions/"+req.StringParam("version_id")+"/restoreVersion", nil, nil); err != nil {
			return nil, fmt.Errorf("restoring the version: %w", err)
		}
		result.Summary = "Restored version " + req.StringParam("version_id") + " of " + oneLine(st.item.Name)
		result.Undo = &pluginsdk.ToolRequest{Tool: toolRestoreVersion, Params: map[string]any{"drive_id": drive, "item_id": id, "version_id": st.version}}
	}
	return result, nil
}

// askedBy words the origin: a task run in full, any other caller by its kind and id.
func askedBy(origin string) string {
	if strings.HasPrefix(origin, pluginsdk.TaskRunOrigin) {
		return "Marmot task run " + origin
	}
	return "Marmot " + origin
}

// messageBody is the HTML a post sends: the text escaped, so no markup, link or mention is read from it, with its line breaks, and a line naming what asked for it.
func messageBody(text, origin string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = html.EscapeString(l)
	}
	return "<p>" + strings.Join(lines, "<br>") + "</p><p><em>Sent by " + html.EscapeString(askedBy(origin)) + "</em></p>"
}

// diffLines is a whole-file diff: the old lines removed and the new ones added, cut to keep a plan small.
func diffLines(before, after string) string {
	var b strings.Builder
	for _, l := range splitLines(before) {
		b.WriteString("- " + l + "\n")
	}
	for _, l := range splitLines(after) {
		b.WriteString("+ " + l + "\n")
	}
	return capText(b.String(), 16<<10)
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// textExtensions are files whose bytes are their text.
var textExtensions = map[string]bool{".md": true, ".markdown": true, ".txt": true, ".csv": true, ".tsv": true, ".json": true, ".yaml": true, ".yml": true, ".xml": true, ".html": true, ".htm": true, ".log": true, ".sql": true}

func (e *engine) readFile(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	drive, id := req.StringParam("drive_id"), req.StringParam("item_id")
	named, err := e.driveNamed(ctx, drive)
	if err != nil {
		return nil, err
	}
	if !named {
		return nil, fmt.Errorf("file %s: %w", id, ErrNotFound)
	}
	item, err := e.itemByID(ctx, drive, id)
	if absent(err) {
		return nil, fmt.Errorf("file %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	if hidden, err := e.hidden(ctx, drive, item); err != nil || hidden {
		return nil, notFoundOr(err, "file "+id)
	}
	if item.File == nil {
		return nil, fmt.Errorf("item %s is not a file: %w", id, ErrUnsupported)
	}
	ext := strings.ToLower(path.Ext(item.Name))
	var text string
	switch {
	// A page's file holds what the page says before it is published.
	case ext == ".aspx":
		return nil, fmt.Errorf("%s is a site page; read_page reads it once it is published: %w", oneLine(item.Name), ErrUnsupported)
	case textExtensions[ext] || strings.HasPrefix(item.File.MimeType, "text/"):
		raw, err := e.download(ctx, drive, id, maxReadText+4)
		if err != nil {
			return nil, err
		}
		text = string(raw)
	case ext == ".docx":
		if item.Size > maxDownload {
			return nil, fmt.Errorf("%s is larger than 16 MiB: %w", oneLine(item.Name), ErrUnsupported)
		}
		raw, err := e.download(ctx, drive, id, maxDownload)
		if err != nil {
			return nil, err
		}
		if text, err = docxText(raw); err != nil {
			return nil, fmt.Errorf("%s: %w", oneLine(item.Name), err)
		}
	default:
		return nil, fmt.Errorf("%s is a %s file; only text files and Word documents are read: %w", oneLine(item.Name), ext, ErrUnsupported)
	}
	text = stripControl(text)
	truncated := len(text) > maxReadText
	text = capText(text, maxReadText)
	return &pluginsdk.ToolResult{
		Target: "file/" + drive + "/" + id, TargetKind: kindFile,
		Summary:   "Text of " + oneLine(item.Name),
		Output:    mustJSON(map[string]any{"name": oneLine(item.Name), "url": item.WebURL, "text": text, "truncated": truncated}),
		Untrusted: true,
	}, nil
}

// docxText reads the paragraphs of a Word document's main part, one per line.
func docxText(raw []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", fmt.Errorf("not a Word document: %w", ErrUnsupported)
	}
	for _, f := range zr.File {
		if f.Name != "word/document.xml" {
			continue
		}
		if f.UncompressedSize64 > maxDownload*4 {
			return "", fmt.Errorf("the document is too large to read: %w", ErrUnsupported)
		}
		rc, err := f.Open()
		if err != nil {
			return "", fmt.Errorf("reading the document: %w", err)
		}
		defer rc.Close()
		dec := xml.NewDecoder(io.LimitReader(rc, maxDownload*4))
		var b strings.Builder
		inText := false
		for b.Len() <= maxReadText {
			tok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", fmt.Errorf("reading the document: %w", err)
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "t":
					inText = true
				case "tab":
					b.WriteByte('\t')
				case "br":
					b.WriteByte('\n')
				}
			case xml.EndElement:
				switch t.Name.Local {
				case "t":
					inText = false
				case "p":
					b.WriteByte('\n')
				}
			case xml.CharData:
				if inText {
					b.Write(t)
				}
			}
		}
		return strings.TrimSpace(b.String()), nil
	}
	return "", fmt.Errorf("not a Word document: %w", ErrUnsupported)
}

func (e *engine) readPage(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	siteID, pageID := req.StringParam("site_id"), strings.ToLower(req.StringParam("page_id"))
	named, err := e.siteNamed(ctx, func(id string) (bool, error) { return strings.EqualFold(id, siteID), nil })
	if err != nil {
		return nil, err
	}
	if !named {
		return nil, fmt.Errorf("page %s: %w", pageID, ErrNotFound)
	}
	page, err := readPage(ctx, e.client, siteID, pageID)
	if err != nil && !absent(err) {
		return nil, err
	}
	if err != nil || !page.published() {
		return nil, fmt.Errorf("page %s: %w", pageID, ErrNotFound)
	}
	if !e.config.IncludeLimited {
		if seen, err := e.limits.page(ctx, siteID, page); err != nil || seen == limited {
			return nil, notFoundOr(err, "page "+pageID)
		}
	}
	text := page.text()
	return &pluginsdk.ToolResult{
		Target: "page/" + siteID + "/" + pageID, TargetKind: kindPage,
		Summary:   "Text of page " + oneLine(page.Title),
		Output:    mustJSON(map[string]any{"title": oneLine(page.Title), "description": oneLine(page.Description), "url": page.WebURL, "text": capText(text, maxReadText), "truncated": len(text) > maxReadText}),
		Untrusted: true,
	}, nil
}

func (e *engine) listMessages(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	top, ok := req.IntParam("top")
	if !ok {
		top = defaultMessageCount
	}
	if team := req.StringParam("team_id"); !containsFold(e.config.Teams, team) && !containsFold(e.config.Tools.Teams, team) {
		return nil, fmt.Errorf("channel %s: %w", req.StringParam("channel_id"), ErrNotFound)
	}
	if _, err := e.openChannel(ctx, req); err != nil {
		return nil, err
	}
	var out struct {
		Value []chatMessage `json:"value"`
	}
	if _, err := e.client.do(ctx, http.MethodGet, fmt.Sprintf("%s/messages?$top=%d", channelPath(req), top), nil, &out); err != nil {
		return nil, fmt.Errorf("listing messages: %w", err)
	}
	type message struct {
		ID        string `json:"id"`
		From      string `json:"from,omitempty"`
		CreatedAt string `json:"created_at"`
		Subject   string `json:"subject,omitempty"`
		Text      string `json:"text"`
		URL       string `json:"url,omitempty"`
	}
	messages := []message{}
	for i := range out.Value {
		m := &out.Value[i]
		if m.MessageType != "" && m.MessageType != "message" || m.DeletedDateTime != nil && *m.DeletedDateTime != "" {
			continue
		}
		if int64(len(messages)) >= top {
			break
		}
		messages = append(messages, message{ID: m.ID, From: m.From.name(), CreatedAt: m.CreatedDateTime, Subject: oneLine(m.Subject), Text: capText(m.text(), maxMessageText), URL: m.WebURL})
	}
	return &pluginsdk.ToolResult{
		Target: "channel/" + strings.ToLower(req.StringParam("team_id")) + "/" + req.StringParam("channel_id"), TargetKind: kindChannel,
		Summary:   fmt.Sprintf("%d recent messages", len(messages)),
		Output:    mustJSON(map[string]any{"messages": messages}),
		Untrusted: true,
	}, nil
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady), errors.Is(err, errConnectionNotExchanged):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, ErrUnsupported):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusPreconditionFailed, http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
