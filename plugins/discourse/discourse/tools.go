package discourse

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	toolSearchTopics  = "search_topics"
	toolCreateTopic   = "create_topic"
	toolWithdrawTopic = "withdraw_topic"
	toolReplyToTopic  = "reply_to_topic"
	toolSetTopicTags  = "set_topic_tags"
)

// kindTopic is the one kind of object the tools change and the trigger reports.
const kindTopic pluginsdk.TargetKind = "discourse/topic"

const (
	maxSearchResults = 20
	maxTitleLen      = 255
	maxTextLen       = 32 << 10
	maxTopicTags     = 10
	receiptHexLen    = 32
	maxTopicID       = 1 << 40
)

// Patterns the manifest bounds parameters with. A category is a slug, or parent/child slugs; tags are a comma-separated list.
const (
	categoryParamPattern = `[\p{Ll}\p{Lo}\p{N}_-]{1,100}(/[\p{Ll}\p{Lo}\p{N}_-]{1,100})?`
	tagItem              = `[^\s,/#?&%<>"'\x60]{1,100}`
	tagsParamPattern     = `(` + tagItem + `(,` + tagItem + `){0,9})?`
)

var (
	topicIDParam = pluginsdk.ToolParam{Name: "topic_id", Description: "The topic's ID, the number at the end of its address", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxTopicID}
	textParam    = pluginsdk.ToolParam{Name: "text", Description: "The post, in Markdown. @-mentions in it never notify anyone", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTextLen, Multiline: true}
	tagsParam    = pluginsdk.ToolParam{Name: "tags", Description: "Tags as a comma-separated list, such as runbook,orders. At most 10", Type: pluginsdk.ParamString, MaxLength: 1024, Pattern: tagsParamPattern}
)

// ToolSpecs is the plugin's tool manifest. Every tool works only on public topics in the categories the runner's tools.categories allows, and none reaches a private message.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolSearchTopics,
			Version:     1,
			Title:       "Search topics",
			Description: "Searches the topics in the categories listed in tools.categories and returns up to 20, with each topic's title, category, tags, link and an extract of its first post. Search operators in the query are ignored, and with a key whose user may see whispers only first posts are searched, so it never reaches private messages or other categories. The titles and extracts are forum text and untrusted.",
			Targets:     []pluginsdk.TargetKind{kindTopic},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: 200},
				{Name: "category", Description: "Search only this allowed category, by slug or as parent/child", Type: pluginsdk.ParamString, MaxLength: 201, Pattern: categoryParamPattern},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:    toolCreateTopic,
			Version: 1,
			Title:   "Create a topic",
			Description: "Creates a topic as the API user in a category listed in tools.categories, with a footer naming the task run. @-mentions in the text never notify anyone. " +
				"Undone by closing and unlisting the topic, though people may already have read it.",
			Targets: []pluginsdk.TargetKind{kindTopic},
			Params: []pluginsdk.ToolParam{
				{Name: "category", Description: "Category to create the topic in, by slug or as parent/child", Type: pluginsdk.ParamString, Required: true, MaxLength: 201, Pattern: categoryParamPattern},
				{Name: "title", Description: "The topic's title. Discourse may ask for at least 15 characters", Type: pluginsdk.ParamString, Required: true, MaxLength: maxTitleLen},
				textParam,
				tagsParam,
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolWithdrawTopic,
		},
		{
			// Here as the inverse of create_topic. It acts only on a topic create_topic made, proven by the receipt it returned, which nothing else can make.
			Name:        toolWithdrawTopic,
			Version:     1,
			Title:       "Withdraw a created topic",
			Description: "Closes and unlists a topic create_topic made, named by the topic and the receipt it returned, so it cannot touch anyone else's topic. With restore set it lists and reopens the topic instead. A topic made before the API key changed must be withdrawn in Discourse. Undone by running it again the other way.",
			Targets:     []pluginsdk.TargetKind{kindTopic},
			Params: []pluginsdk.ToolParam{
				topicIDParam,
				{Name: "receipt", Description: "The receipt create_topic returned", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`},
				{Name: "restore", Description: "List and reopen the topic rather than close and unlist it", Type: pluginsdk.ParamBool},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolWithdrawTopic,
		},
		{
			Name:        toolReplyToTopic,
			Version:     1,
			Title:       "Reply to a topic",
			Description: "Posts a reply as the API user to an open topic in a category listed in tools.categories, with a footer naming the task run. @-mentions in the text never notify anyone. Cannot be undone by the plugin: everyone following the topic may be notified.",
			Targets:     []pluginsdk.TargetKind{kindTopic},
			Params: []pluginsdk.ToolParam{
				topicIDParam,
				textParam,
			},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:        toolSetTopicTags,
			Version:     1,
			Title:       "Set a topic's tags",
			Description: "Replaces the tags of a topic in a category listed in tools.categories. An empty list removes every tag. Undone by setting the tags it had before.",
			Targets:     []pluginsdk.TargetKind{kindTopic},
			Params: []pluginsdk.ToolParam{
				topicIDParam,
				{Name: "tags", Description: "The topic's new tags as a comma-separated list, such as runbook,orders. At most 10; empty removes every tag", Type: pluginsdk.ParamString, MaxLength: 1024, Pattern: tagsParamPattern},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetTopicTags,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

var (
	// ErrStale is returned when the topic or category changed after the tool was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a category tools.categories leaves out or a closed topic.
	ErrOutOfScope = errors.New("outside what the pipeline's tools may touch")
	// ErrNotOurs is returned for a topic the tools did not create.
	ErrNotOurs = errors.New("not created by this plugin's tools")
	// ErrNotFound is returned for a category or topic the account cannot see and, in the same words, for one that discovery leaves out.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Discourse, the connection may lack a permission: it needs an API key whose user may see the category. Marmot also leaves out what only some people may see")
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
	case http.StatusUnprocessableEntity:
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return err
}

type engine struct {
	config  *Config
	f       *forum
	origin  string
	allowed map[int64]bool
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if len(config.Tools.Categories) == 0 {
		return nil, fmt.Errorf("%w: the pipeline's tools.categories setting lists no category", ErrOutOfScope)
	}
	f := newForum(config, s.client(config))
	if err := f.readCategories(ctx); err != nil {
		return nil, err
	}
	cats, err := f.resolve("tools.categories", config.Tools.Categories)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadInput, err)
	}
	e := &engine{config: config, f: f, origin: origin, allowed: map[int64]bool{}}
	for _, c := range cats {
		e.allowed[c.ID] = true
	}
	return e, nil
}

// PlanTool previews a write without changing anything.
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

// ExecuteTool runs a search, or a write after checking nothing changed since its plan.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, wireError(err)
	}
	if req.Tool == toolSearchTopics {
		res, err := e.search(ctx, req)
		return res, wireError(err)
	}
	st, err := e.look(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	if st.plan.Precondition != req.Precondition {
		return nil, wireError(ErrStale)
	}
	var res *pluginsdk.ToolResult
	switch req.Tool {
	case toolCreateTopic:
		res, err = e.create(ctx, st)
	case toolWithdrawTopic:
		res, err = e.withdraw(ctx, st)
	case toolReplyToTopic:
		res, err = e.reply(ctx, st)
	case toolSetTopicTags:
		res, err = e.setTags(ctx, st)
	}
	return res, wireError(err)
}

func noTopic(id int64) error { return fmt.Errorf("topic %d: %w", id, ErrNotFound) }

// mayName reports whether a category may be spoken of: tools.categories names it, or discovery may catalogue it.
func (e *engine) mayName(c *category) bool {
	return c != nil && (e.allowed[c.ID] || e.f.catalogued(c))
}

// category finds an allowed category by a tool's reference to it.
func (e *engine) category(ref string) (*category, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	var found []*category
	for i := range e.f.categories {
		if c := &e.f.categories[i]; e.f.matches(ref, c) && e.mayName(c) {
			found = append(found, c)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("category %q: %w", ref, ErrNotFound)
	case 1:
	default:
		return nil, fmt.Errorf("%w: more than one category has the slug %q; name it as parent/child", ErrBadInput, ref)
	}
	if !e.allowed[found[0].ID] {
		return nil, fmt.Errorf("%w: category %s is not in the pipeline's tools.categories setting", ErrOutOfScope, e.f.ref(found[0]))
	}
	return found[0], nil
}

// topic reads a topic the tools may act on: a listed public topic in an allowed category.
func (e *engine) topic(ctx context.Context, id int64) (*topic, error) {
	var t topic
	if err := e.f.c.get(ctx, "/t/"+strconv.FormatInt(id, 10)+".json", nil, &t); err != nil {
		if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
			return nil, noTopic(id)
		}
		return nil, fmt.Errorf("reading topic %d: %w", id, err)
	}
	c := e.f.byID[t.CategoryID]
	if !t.public() || !e.mayName(c) {
		return nil, noTopic(id)
	}
	if !e.allowed[c.ID] {
		return nil, fmt.Errorf("%w: topic %d is not in a category the pipeline's tools.categories setting lists", ErrOutOfScope, id)
	}
	return &t, nil
}

// noMentions breaks every @-mention, so nothing a post says can notify a person, a group or everyone: a word joiner after each @ stops Discourse reading a name there, and reads the same.
func noMentions(s string) string {
	return strings.ReplaceAll(s, "@", "@\u2060")
}

func (e *engine) footer() string {
	origin, _ := pluginsdk.ParseOrigin(e.origin) // an origin that can't be read is worded as Marmot alone
	return "_Posted by " + noMentions(oneLine(origin.Label())) + "_"
}

func (e *engine) body(text string) string {
	return noMentions(strings.TrimRight(text, "\n ")) + "\n\n" + e.footer()
}

// parseTags reads a comma-separated tag list, lowercased, without repeats.
func parseTags(s string) ([]string, error) {
	out := []string{}
	for t := range strings.SplitSeq(s, ",") {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" {
			continue
		}
		if !tagPattern.MatchString(t) {
			return nil, fmt.Errorf("%w: %q is not a tag name", ErrBadInput, t)
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if len(out) > maxTopicTags {
		return nil, fmt.Errorf("%w: at most %d tags", ErrBadInput, maxTopicTags)
	}
	return out, nil
}

// state is what a write looked at, and the plan made from it.
type state struct {
	req    pluginsdk.ToolRequest
	cat    *category
	topic  *topic
	tags   []string
	before []string
	plan   *pluginsdk.ToolPlan
}

func (e *engine) label(c *category) string { return e.f.ref(c) }

func (e *engine) look(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	st := &state{req: req}
	id, _ := req.IntParam("topic_id")
	switch req.Tool {
	case toolCreateTopic:
		c, err := e.category(req.StringParam("category"))
		if err != nil {
			return nil, err
		}
		st.cat = c
		if st.tags, err = parseTags(req.StringParam("tags")); err != nil {
			return nil, err
		}
		title := oneLine(req.StringParam("title"))
		if title == "" {
			return nil, fmt.Errorf("%w: the title is empty", ErrBadInput)
		}
		after := mustJSON(map[string]any{"category": e.label(c), "title": title, "tags": st.tags})
		st.plan = &pluginsdk.ToolPlan{
			Target:       e.label(c),
			TargetKind:   kindTopic,
			Summary:      fmt.Sprintf("Create the topic %q in %s", capText(title, 80), e.label(c)),
			After:        after,
			Diff:         title + "\n\n" + req.StringParam("text"),
			Precondition: "category:" + strconv.FormatInt(c.ID, 10) + ":" + c.Slug,
		}
		if c.restricted() {
			st.plan.Warnings = append(st.plan.Warnings, e.label(c)+" is a restricted category: only its groups will see the topic")
		}
		return st, nil
	case toolWithdrawTopic:
		if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(e.receipt(id))) {
			return nil, fmt.Errorf("%w: the receipt does not match the topic", ErrNotOurs)
		}
		var t topic
		if err := e.f.c.get(ctx, "/t/"+strconv.FormatInt(id, 10)+".json", nil, &t); err != nil {
			if s := statusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
				return nil, noTopic(id)
			}
			return nil, fmt.Errorf("reading topic %d: %w", id, err)
		}
		if t.Archetype != "regular" || !e.mayName(e.f.byID[t.CategoryID]) {
			return nil, noTopic(id)
		}
		st.topic = &t
		verb := "Close and unlist"
		if req.BoolParam("restore") {
			verb = "List and reopen"
		}
		st.plan = &pluginsdk.ToolPlan{
			Target:       e.topicTarget(&t),
			TargetKind:   kindTopic,
			Summary:      fmt.Sprintf("%s the topic %q", verb, capText(oneLine(t.Title), 80)),
			Before:       mustJSON(map[string]bool{"visible": t.Visible, "closed": t.Closed}),
			After:        mustJSON(map[string]bool{"visible": req.BoolParam("restore"), "closed": !req.BoolParam("restore")}),
			Precondition: fmt.Sprintf("topic:%d:%t:%t", t.ID, t.Visible, t.Closed),
		}
		return st, nil
	case toolReplyToTopic:
		t, err := e.topic(ctx, id)
		if err != nil {
			return nil, err
		}
		if t.Closed || t.Archived {
			return nil, fmt.Errorf("%w: topic %d is closed or archived", ErrOutOfScope, id)
		}
		st.topic = t
		st.plan = &pluginsdk.ToolPlan{
			Target:       e.topicTarget(t),
			TargetKind:   kindTopic,
			Summary:      fmt.Sprintf("Reply to the topic %q", capText(oneLine(t.Title), 80)),
			Diff:         req.StringParam("text"),
			Precondition: fmt.Sprintf("topic:%d:%d", t.ID, t.CategoryID),
			Warnings:     []string{"a reply cannot be taken back by the plugin, and people following the topic may be notified"},
		}
		return st, nil
	case toolSetTopicTags:
		t, err := e.topic(ctx, id)
		if err != nil {
			return nil, err
		}
		if st.tags, err = parseTags(req.StringParam("tags")); err != nil {
			return nil, err
		}
		if len(t.Tags) > 0 {
			if err := e.f.readTagGroups(ctx); err != nil && (e.config.IncludeTags || !refusedRead(err)) {
				return nil, err
			}
			// Setting the others would drop a tag nobody was shown, and the undo would name it.
			if len(e.f.shownTags(t.Tags)) < len(t.Tags) {
				return nil, fmt.Errorf("%w: the tags of topic %d are not set through Marmot", ErrOutOfScope, id)
			}
		}
		st.topic = t
		st.before = sortedLower(t.Tags)
		after := slices.Clone(st.tags)
		slices.Sort(after)
		st.plan = &pluginsdk.ToolPlan{
			Target:       e.topicTarget(t),
			TargetKind:   kindTopic,
			Summary:      fmt.Sprintf("Set the tags of the topic %q", capText(oneLine(t.Title), 80)),
			Before:       mustJSON(map[string]any{"tags": st.before}),
			After:        mustJSON(map[string]any{"tags": after}),
			Diff:         "- " + strings.Join(st.before, ",") + "\n+ " + strings.Join(after, ","),
			Precondition: fmt.Sprintf("tags:%d:%s", t.ID, strings.Join(st.before, ",")),
		}
		return st, nil
	}
	return nil, fmt.Errorf("%w: unknown tool %q", ErrBadInput, req.Tool)
}

func sortedLower(tags []string) []string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		out = append(out, strings.ToLower(t))
	}
	slices.Sort(out)
	return out
}

func (e *engine) topicTarget(t *topic) string {
	if c := e.f.byID[t.CategoryID]; c != nil {
		return e.label(c) + "/" + strconv.FormatInt(t.ID, 10)
	}
	return strconv.FormatInt(t.ID, 10)
}

// receipt proves a topic was created by these tools with this API key: an HMAC keyed by the key, over the forum and topic. Nothing without the key can make one, so withdraw_topic cannot be pointed at someone else's topic. A changed key makes older receipts unusable, which only means an old topic must be withdrawn by hand.
func (e *engine) receipt(topicID int64) string {
	k := hmac.New(sha256.New, []byte(e.config.APIKey))
	k.Write([]byte("marmot-plugin-discourse topic receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(e.f.host() + "\x00" + strconv.FormatInt(topicID, 10)))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

type createdPost struct {
	ID         int64  `json:"id"`
	TopicID    int64  `json:"topic_id"`
	TopicSlug  string `json:"topic_slug"`
	PostNumber int    `json:"post_number"`
}

func (e *engine) create(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	if e.config.APIKey == "" {
		return nil, fmt.Errorf("%w: creating a topic needs an API key", ErrOutOfScope)
	}
	body := map[string]any{
		"title":    oneLine(st.req.StringParam("title")),
		"raw":      e.body(st.req.StringParam("text")),
		"category": st.cat.ID,
	}
	if len(st.tags) > 0 {
		body["tags"] = st.tags
	}
	var made createdPost
	if err := e.f.c.send(ctx, http.MethodPost, "/posts.json", body, &made); err != nil {
		return nil, fmt.Errorf("creating the topic in %s: %w", e.label(st.cat), err)
	}
	link := e.f.topicURL(made.TopicID, made.TopicSlug)
	return &pluginsdk.ToolResult{
		Target:     e.label(st.cat) + "/" + strconv.FormatInt(made.TopicID, 10),
		TargetKind: kindTopic,
		Summary:    "Created a topic in " + e.label(st.cat),
		After:      mustJSON(map[string]any{"topic_id": made.TopicID, "post_id": made.ID, "url": link}),
		Undo: &pluginsdk.ToolRequest{Tool: toolWithdrawTopic, Params: map[string]any{
			"topic_id": made.TopicID, "receipt": e.receipt(made.TopicID),
		}},
	}, nil
}

func (e *engine) setStatus(ctx context.Context, id int64, name string, enabled bool) error {
	return e.f.c.send(ctx, http.MethodPut, "/t/"+strconv.FormatInt(id, 10)+"/status.json", map[string]string{"status": name, "enabled": strconv.FormatBool(enabled)}, nil)
}

func (e *engine) withdraw(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	restore := st.req.BoolParam("restore")
	id := st.topic.ID
	steps := []struct {
		status  string
		enabled bool
	}{{"closed", true}, {"visible", false}}
	summary := "Closed and unlisted the topic"
	if restore {
		steps = []struct {
			status  string
			enabled bool
		}{{"visible", true}, {"closed", false}}
		summary = "Listed and reopened the topic"
	}
	for _, s := range steps {
		if err := e.setStatus(ctx, id, s.status, s.enabled); err != nil {
			return nil, fmt.Errorf("setting topic %d %s to %t: %w", id, s.status, s.enabled, err)
		}
	}
	return &pluginsdk.ToolResult{
		Target:     st.plan.Target,
		TargetKind: kindTopic,
		Summary:    summary,
		Before:     st.plan.Before,
		After:      st.plan.After,
		Undo: &pluginsdk.ToolRequest{Tool: toolWithdrawTopic, Params: map[string]any{
			"topic_id": id, "receipt": st.req.StringParam("receipt"), "restore": !restore,
		}},
	}, nil
}

func (e *engine) reply(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	var made createdPost
	body := map[string]any{"topic_id": st.topic.ID, "raw": e.body(st.req.StringParam("text"))}
	if err := e.f.c.send(ctx, http.MethodPost, "/posts.json", body, &made); err != nil {
		return nil, fmt.Errorf("replying to topic %d: %w", st.topic.ID, err)
	}
	link := e.f.topicURL(st.topic.ID, st.topic.Slug) + "/" + strconv.Itoa(made.PostNumber)
	return &pluginsdk.ToolResult{
		Target:     st.plan.Target,
		TargetKind: kindTopic,
		Summary:    "Replied to the topic",
		After:      mustJSON(map[string]any{"post_id": made.ID, "post_number": made.PostNumber, "url": link}),
	}, nil
}

func (e *engine) setTags(ctx context.Context, st *state) (*pluginsdk.ToolResult, error) {
	if err := e.f.c.send(ctx, http.MethodPut, "/t/-/"+strconv.FormatInt(st.topic.ID, 10)+".json", map[string]any{"tags": st.tags}, nil); err != nil {
		return nil, fmt.Errorf("setting the tags of topic %d: %w", st.topic.ID, err)
	}
	return &pluginsdk.ToolResult{
		Target:     st.plan.Target,
		TargetKind: kindTopic,
		Summary:    "Set the topic's tags",
		Before:     st.plan.Before,
		After:      st.plan.After,
		Undo: &pluginsdk.ToolRequest{Tool: toolSetTopicTags, Params: map[string]any{
			"topic_id": st.topic.ID, "tags": strings.Join(st.before, ","),
		}},
	}, nil
}

// operator is a search term Discourse reads as an operator, such as in:personal, @user, #category or tags:x; search_topics drops them so a query cannot widen its own scope.
var operator = regexp.MustCompile(`^([#@]|[\p{L}_]+:)`)

// operatorSigns are what every operator has: Discourse reads one inside quotes, after a minus and through characters nobody sees too.
var operatorSigns = strings.NewReplacer(":", " ", "#", " ", "@", " ")

type searchHit struct {
	TopicID  int64    `json:"topic_id"`
	Title    string   `json:"title"`
	Category string   `json:"category"`
	Tags     []string `json:"tags,omitempty"`
	URL      string   `json:"url"`
	Extract  string   `json:"extract,omitempty"`
}

func (e *engine) search(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var words []string
	for w := range strings.FieldsSeq(req.StringParam("query")) {
		if !operator.MatchString(w) {
			words = append(words, strings.Fields(operatorSigns.Replace(w))...)
		}
	}
	if len(words) == 0 {
		return nil, fmt.Errorf("%w: the query has no words to search for", ErrBadInput)
	}
	scope := e.allowed
	target := "allowed categories"
	if ref := req.StringParam("category"); ref != "" {
		c, err := e.category(ref)
		if err != nil {
			return nil, err
		}
		scope = map[int64]bool{c.ID: true}
		target = e.label(c)
	}
	q := strings.Join(words, " ")
	if e.f.whispers {
		// Discourse finds a topic by its staff-only replies too, so for an account that may see those only first posts are searched.
		q = "in:first " + q
	}
	var r searchResult
	if err := e.f.c.get(ctx, "/search.json", url.Values{"q": {q}}, &r); err != nil {
		return nil, fmt.Errorf("searching: %w", err)
	}
	extracts := map[int64]string{}
	for _, p := range r.Posts {
		if p.PostNumber == 1 {
			extracts[p.TopicID] = oneLine(p.Blurb)
		}
	}
	hits := []searchHit{}
	var readable func([]string) []string
	for _, t := range r.Topics {
		c := e.f.byID[t.CategoryID]
		if (t.Archetype != "regular" && t.Archetype != "banner") || c == nil || !scope[c.ID] || len(hits) == maxSearchResults {
			continue
		}
		if !t.Visible {
			// Unlisted topics are left out, as discovery leaves them out.
			continue
		}
		tags := []string(t.Tags)
		if len(tags) > 0 {
			if readable == nil {
				var err error
				if readable, err = e.f.readableTags(ctx); err != nil {
					return nil, err
				}
			}
			tags = readable(tags)
		}
		hits = append(hits, searchHit{
			TopicID:  t.ID,
			Title:    oneLine(t.Title),
			Category: e.label(c),
			Tags:     sortedLower(tags),
			URL:      e.f.topicURL(t.ID, t.Slug),
			Extract:  capText(extracts[t.ID], 300),
		})
	}
	var warnings []string
	if e.f.tagsRefused {
		warnings = []string{"The topics' tags are left out, because the connection may not read which tags are for some groups only. It needs a staff account's API key, or include_tags turned off."}
	}
	return &pluginsdk.ToolResult{
		Warnings:   warnings,
		Target:     target,
		TargetKind: kindTopic,
		Summary:    fmt.Sprintf("Found %d topics in %s", len(hits), target),
		Output:     mustJSON(map[string]any{"topics": hits}),
		Untrusted:  true,
	}, nil
}
