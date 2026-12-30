package converse

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

const (
	// maxCardRows, maxCardColumns and maxCell bound a result in chat. The whole of it is in Marmot.
	maxCardRows, maxCardColumns, maxCell = 10, 8, 60
	// maxCards is how many cards one answer has, which leaves a message for its text.
	maxCards = 5
	// maxInline is the longest value written on the line of its name.
	maxInline = 80
	// maxBrief is how much of a value is shown where the whole of it does not fit.
	maxBrief = 200
)

func cut(s string, n int) string {
	s = chat.PlainText(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// titled is a card's title within the platform's limit.
func titled(l chat.Limits, s string) string {
	if l.Title > 0 {
		return cut(s, l.Title)
	}
	return chat.PlainText(s)
}

// page is a page of Marmot, or empty when its address is not known.
func page(linkBase, path string) string {
	if linkBase == "" || !strings.HasPrefix(path, "/") {
		return ""
	}
	return strings.TrimRight(linkBase, "/") + path
}

// queryCard shows a query's result, with as many rows as fit.
func queryCard(l chat.Limits, linkBase, url string, body json.RawMessage) (chat.Outgoing, bool) {
	var q assistant.QueryCard
	if json.Unmarshal(body, &q) != nil || q.Superseded || len(q.Columns) == 0 {
		return chat.Outgoing{}, false
	}
	var notes []string
	if q.Basis != "" {
		notes = append(notes, chat.Escape(q.Basis))
	}
	columns := min(len(q.Columns), maxCardColumns)
	if n := len(q.Columns) - columns; n > 0 {
		notes = append(notes, fmt.Sprintf("%d more columns are in Marmot.", n))
	}
	cells := func(row []string) []string {
		out := make([]string, columns)
		for i := range min(columns, len(row)) {
			out[i] = cut(row[i], maxCell)
		}
		return out
	}
	rows := min(len(q.Rows), maxCardRows)
	for ; rows >= 0; rows-- {
		t := &chat.Table{Columns: cells(q.Columns), More: max(q.RowCount, len(q.Rows)) - rows}
		for _, r := range q.Rows[:rows] {
			t.Rows = append(t.Rows, cells(r))
		}
		out := chat.Outgoing{LinkBase: linkBase, Card: &chat.Card{Kind: "query", Title: titled(l, "Result from "+q.Source), Body: strings.Join(notes, "\n"), Table: t, URL: url}}
		if chat.Fit(l, out) == nil {
			return out, true
		}
	}
	return chat.Outgoing{}, false
}

// itemsCard lists what an answer is about, each with its page.
func itemsCard(l chat.Limits, linkBase, url string, body json.RawMessage) (chat.Outgoing, bool) {
	var in struct {
		Items []assistant.Item `json:"items"`
	}
	if json.Unmarshal(body, &in) != nil || len(in.Items) == 0 {
		return chat.Outgoing{}, false
	}
	var lines []string
	for _, i := range in.Items {
		line := chat.Escape(i.Name)
		if to := page(linkBase, i.Href); to != "" {
			line = "[" + line + "](" + to + ")"
		}
		for _, more := range []string{i.Type, i.Detail, i.State} {
			if more != "" {
				line += " · " + chat.Escape(more)
			}
		}
		lines = append(lines, "- "+line)
	}
	for n := len(lines); n > 0; n-- {
		text := strings.Join(lines[:n], "\n")
		if n < len(lines) {
			text += fmt.Sprintf("\n%d more in Marmot.", len(lines)-n)
		}
		out := chat.Outgoing{LinkBase: linkBase, Card: &chat.Card{Kind: "items", Body: text}}
		if n < len(lines) {
			out.Card.URL = url
		}
		if chat.Fit(l, out) == nil {
			return out, true
		}
	}
	return chat.Outgoing{}, false
}

// pageCard offers a page of Marmot.
func pageCard(l chat.Limits, linkBase string, body json.RawMessage) (chat.Outgoing, bool) {
	var in struct {
		Path  string `json:"path"`
		Label string `json:"label"`
	}
	if json.Unmarshal(body, &in) != nil {
		return chat.Outgoing{}, false
	}
	to := page(linkBase, in.Path)
	if to == "" {
		return chat.Outgoing{}, false
	}
	label := cut(in.Label, max(l.ButtonLabel, 20))
	out := chat.Outgoing{LinkBase: linkBase, Card: &chat.Card{Kind: "page", Body: "Open this in Marmot:", URL: to, LinkLabel: label}}
	return out, chat.Fit(l, out) == nil
}

// What a button does.
const (
	pressApprove = "change_approve"
	pressStop    = "change_stop"
)

// changeView is a change as a message shows it.
type changeView struct {
	title, url string
	// brief says what it is in a few lines, and full is every value it would write.
	brief, full string
	// head is brief without what its plugin warns of, for a message with no room for that.
	head string
	// facts is what Marmot knows of it besides, as the card in the console has it.
	facts string
	// note is how it stands or what is wanted.
	note string
	// approve offers to approve it, which only a message that shows full does.
	approve   *button
	stop      *button
	stopLabel string
}

const tooLong = "It is too long to show here in full, so approve it in Marmot."

// restInMarmot is the same for someone who does not approve it here.
const restInMarmot = "The rest is too long to show here, so read it in Marmot."

// message is the view within the platform's limits, and the buttons it has. The button that approves goes when the change does not fit.
func (v changeView) message(l chat.Limits, linkBase string) (chat.Outgoing, []*button) {
	build := func(body, note string, approve *button) (chat.Outgoing, []*button) {
		var parts []string
		for _, p := range []string{note, body} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		out := chat.Outgoing{LinkBase: linkBase, Card: &chat.Card{Kind: "change", Title: titled(l, v.title), Body: strings.Join(parts, "\n"), URL: v.url}}
		var used []*button
		if approve != nil {
			out.Buttons, used = append(out.Buttons, chat.Button{ID: approve.id, Label: "Approve", Style: chat.StylePrimary}), append(used, approve)
		}
		if v.stop != nil {
			out.Buttons, used = append(out.Buttons, chat.Button{ID: v.stop.id, Label: v.stopLabel}), append(used, v.stop)
		}
		return out, used
	}
	if v.approve != nil {
		// Whoever approves reads all of the summary, also what a title leaves out, and what is known of its target
		if titled(l, v.title) != v.title {
			v.full = join("**Summary**", exactly(v.title), v.full)
		}
		if out, used := build(join(v.full, v.facts), v.note, v.approve); chat.Fit(l, out) == nil {
			return out, used
		}
		v.note = tooLong
	}
	rest := restInMarmot
	if v.note == tooLong {
		rest = ""
	}
	for _, body := range []string{join(v.brief, v.facts), join(v.head, v.facts, rest), join(v.brief, rest)} {
		if out, used := build(body, v.note, nil); chat.Fit(l, out) == nil {
			return out, used
		}
	}
	return build(rest, v.note, nil)
}

// exactly writes a value so that what is read is what it is: anything chat would hide, drop or alter is written as an escape.
func exactly(v string) string {
	plain := v != "" && utf8.ValidString(v) && !strings.ContainsRune(v, '`') && strings.Trim(v, "\n") == v && strings.TrimSpace(v) != "" &&
		!strings.ContainsFunc(v, func(r rune) bool { return r != '\n' && !unicode.IsGraphic(r) })
	if !plain {
		lines := strings.Split(v, "\n")
		for i, line := range lines {
			q := strconv.QuoteToGraphic(line)
			lines[i] = strings.ReplaceAll(q, "`", `\x60`)
		}
		v = strings.Join(lines, "\n")
	}
	if strings.Contains(v, "\n") || utf8.RuneCountInString(v) > maxInline {
		return chat.CodeBlock(v)
	}
	return chat.CodeSpan(v)
}

// values lists every value of a JSON object, or the whole of anything else, exactly as it would be sent.
func values(raw json.RawMessage) string {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if len(bytes.TrimSpace(raw)) == 0 || d.Decode(&v) != nil {
		if len(raw) == 0 {
			return ""
		}
		return exactly(string(raw))
	}
	object, ok := v.(map[string]any)
	if !ok {
		if v == nil {
			return ""
		}
		return written(v)
	}
	var lines []string
	for _, k := range slices.Sorted(maps.Keys(object)) {
		value := written(object[k])
		sep := " "
		if strings.HasPrefix(value, "```") {
			sep = "\n"
		}
		lines = append(lines, exactly(k)+":"+sep+value)
	}
	return strings.Join(lines, "\n")
}

func written(v any) string {
	// Text that reads as another kind of value is quoted
	if s, ok := v.(string); ok && !json.Valid([]byte(s)) {
		return exactly(s)
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if _, nested := v.(map[string]any); nested {
		e.SetIndent("", "  ")
	}
	if _, nested := v.([]any); nested {
		e.SetIndent("", "  ")
	}
	if err := e.Encode(v); err != nil {
		return exactly(fmt.Sprint(v))
	}
	return exactly(strings.TrimSuffix(b.String(), "\n"))
}

var address = regexp.MustCompile(`\S*://\S+`)

func labelled(label, value string) string {
	if value == "" {
		return ""
	}
	return "**" + noLink(label) + ":** " + noLink(value)
}

// noLink writes data with an address in it as code, also when it is one of Marmot's own: a name could then lead from this change to another.
func noLink(v string) string {
	var b strings.Builder
	at := 0
	for _, m := range address.FindAllStringIndex(v, -1) {
		b.WriteString(chat.Escape(v[at:m[0]]) + chat.CodeSpan(v[m[0]:m[1]]))
		at = m[1]
	}
	return b.String() + chat.Escape(v[at:])
}

func join(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "\n")
}

// apiChange is a change through Marmot's own API.
func apiChange(a *assistant.Action) (title, brief, full string) {
	title = a.Summary
	if a.Display != nil && a.Display.Whole {
		return wholeChange(a)
	}
	var lines []string
	if d := a.Display; d != nil {
		title = d.Title
		if a.Status == assistant.ActionDone && d.DoneTitle != "" {
			title = d.DoneTitle
		}
		for _, c := range d.Changes {
			line := chat.Escape(c.After)
			if c.Before != "" {
				line = chat.Escape(c.Before) + " → " + line
			}
			if c.Field != "" {
				line = "**" + chat.Escape(c.Field) + ":** " + line
			}
			lines = append(lines, line)
		}
	}
	brief = strings.Join(lines, "\n")
	full = join(brief, "**What Marmot is sent:** "+exactly(a.Method+" "+a.Path), values(a.Body))
	return title, brief, full
}

// wholeChange is a change whose card already says everything it writes, which is shown exactly in place of the request.
func wholeChange(a *assistant.Action) (title, brief, full string) {
	title = a.Display.Title
	if a.Status == assistant.ActionDone && a.Display.DoneTitle != "" {
		title = a.Display.DoneTitle
	}
	var short, whole []string
	for _, c := range a.Display.Changes {
		short = append(short, labelled(c.Field, cut(c.After, maxBrief)))
		value := visibly(c.After)
		sep := " "
		if strings.HasPrefix(value, "```") {
			sep = "\n"
		}
		whole = append(whole, "**"+chat.Escape(c.Field)+":**"+sep+value)
	}
	return title, join(short...), join(whole...)
}

// unseen reports whether chat would hide a character, drop it or turn the text around it, less the joiners words and emoji need. It is as the website has it in lib/changes/view.ts.
func unseen(r rune) bool {
	switch {
	case r == '\n' || r == '\t' || r == '\u200c' || r == '\u200d':
		return false
	case r == '\u034f' || r == '\u115f' || r == '\u1160' || r == '\u17b4' || r == '\u17b5' || r == '\u2028' || r == '\u2029' || r == '\u2800' || r == '\u3164' || r == '\uffa0' || r >= 0xE0000 && r <= 0xE0FFF:
		return true
	}
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

func joins(r rune) bool { return r == '\u200c' || r == '\u200d' || r >= 0xFE00 && r <= 0xFE0F }

// visibly writes text a person reads before they approve it as it is, with the characters nobody would see written out, such as [U+200B].
func visibly(v string) string {
	var b strings.Builder
	var last rune
	for _, r := range strings.ReplaceAll(v, "\r\n", "\n") {
		// Words and emoji have one joiner or selector at a time, or a joiner after the emoji selector, and a run of them says something else
		if unseen(r) || joins(r) && joins(last) && !(last == '\ufe0f' && r == '\u200d') {
			fmt.Fprintf(&b, "[U+%04X]", r)
		} else {
			b.WriteRune(r)
		}
		last = r
	}
	v = b.String()
	if !strings.ContainsAny(v, "`\n") && utf8.RuneCountInString(v) <= maxInline {
		return chat.CodeSpan(v)
	}
	out := chat.CodeBlock(v)
	if strings.Contains(v, "```") {
		out += "\nThree backticks are shown here as \\'\\'\\'."
	}
	return out
}

// toolChange is a change through a plugin's tool, all of its plan included.
func toolChange(p *actions.Proposal) (title, brief, full string) {
	title = toolName(p) + " on " + p.Target
	if p.Plan != nil && p.Plan.Summary != "" {
		title = p.Plan.Summary
	} else if p.Summary != "" {
		title = p.Summary
	}
	brief = headOf(p)
	full = brief
	section := func(name, text string) {
		if text != "" {
			full = join(full, "**"+name+"**", text)
		}
	}
	params, err := json.Marshal(p.Params)
	if err == nil && len(p.Params) > 0 {
		section("What the tool is given", values(params))
	}
	if p.Plan == nil {
		return title, brief, full
	}
	for _, w := range p.Plan.Warnings {
		brief, full = join(brief, labelled("Warning", w)), join(full, labelled("Warning", w))
	}
	if p.Plan.Diff != "" {
		section("What changes", exactly(p.Plan.Diff))
	}
	section("Before", values(p.Plan.Before))
	section("After", values(p.Plan.After))
	return title, brief, full
}

func toolName(p *actions.Proposal) string {
	if p.ToolTitle != "" {
		return p.ToolTitle
	}
	return p.Action
}

// headOf is which change it is, without a word of its plan.
func headOf(p *actions.Proposal) string {
	return join(labelled("Target", p.Target), labelled("Pipeline", p.Source), labelled("Tool", toolName(p)), labelled("Runs as", p.RunAs.Name), labelled("Asked by", p.AskedBy().Name))
}

// factsOf is what the card of a change says of it.
func factsOf(card *actions.Card, p *actions.Proposal) string {
	var lines []string
	for _, f := range chatops.Facts(card, p) {
		lines = append(lines, labelled(f.Label, f.Text))
	}
	return join(lines...)
}

// stands says how a change in a conversation stands once it no longer waits for the person.
func stands(a *assistant.Action) string {
	if a.OutcomeUnknown {
		return actions.MayHaveRun
	}
	if a.UndoneAt != nil {
		return actions.WasUndone
	}
	if a.UndoUnknown {
		return actions.MayBeUndone
	}
	switch a.Status {
	case assistant.ActionWaiting:
		return "It waits for someone else to approve it."
	case assistant.ActionRunning:
		return "Approved. It is running."
	case assistant.ActionDone:
		return "Done."
	case assistant.ActionRejected:
		return "Declined. Nothing changed."
	case assistant.ActionExpired:
		return overdue
	case assistant.ActionDismissed:
		return "The conversation went on without it. Nothing changed."
	case assistant.ActionStale:
		return "What it would change is no longer the same, so it did not run."
	case assistant.ActionFailed:
		return "It did not work."
	}
	return ""
}

// heldElsewhere is what a card needs of an action's details, which are whatever tool it came from's own.
type heldElsewhere struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	EditURL string `json:"edit_url"`
}

func detailsOf(a *assistant.Action) heldElsewhere {
	var d heldElsewhere
	if b, err := json.Marshal(a.Details); err == nil {
		_ = json.Unmarshal(b, &d) //nolint:errcheck // what cannot be read is a change to look at in Marmot
	}
	return d
}

// proposalOf is the id of the change through a plugin's tool an action stands for, or empty when it is something else.
func proposalOf(a *assistant.Action) string {
	d := detailsOf(a)
	if a.Ref == "" || d.Kind != "" || d.ID == "" || !strings.HasSuffix(a.Ref, ":"+d.ID) {
		return ""
	}
	return d.ID
}

// changeMessage is an action of the turn's conversation as it stands, with buttons for what the person may do about it here. problem is why their last press did nothing. The post it returns is what to record about the message.
func (t *turn) changeMessage(ctx context.Context, c assistant.Caller, a *assistant.Action, problem string) (chat.Outgoing, post) {
	conversation := t.conversationURL(t.thread.conversationID)
	v := changeView{url: conversation, note: stands(a), stopLabel: "Cancel"}
	rec := changeRecord(a)
	version := ""
	mint := func(kind string) *button { return t.button(kind, a, version) }
	switch id := proposalOf(a); {
	case a.Ref == "":
		v.title, v.brief, v.full = apiChange(a)
		if a.Status != assistant.ActionPending {
			break
		}
		version = shownAs(a)
		v.stop = mint(pressStop)
		may, why := t.mayApproveInChat(ctx, a)
		switch {
		case !may:
			v.note = why
		case t.at.direct:
			v.approve, v.note = mint(pressApprove), "Nothing has changed yet. Approve it to go ahead."
		default:
			v.note = t.sendApart(ctx, a)
		}
	case id != "" && t.s.deps.Actions != nil:
		p, err := t.s.deps.Actions.Get(actions.InConversation(ctx, t.thread.conversationID), c.Principal, id)
		if err != nil {
			log.Warn().Err(err).Msg("A change could not be read for its message in chat")
			v.title, v.brief, _ = apiChange(a)
			v.url, v.note = page(t.linkBase, actions.Path(id)), "Open it in Marmot to see how it stands."
			break
		}
		if a.Status == assistant.ActionRunning && proposalOpen(p, t.s.now()) {
			p.Status = actions.StatusExecuting
		}
		version, rec = p.Version, proposalRecord(p, t.user.ID, t.s.now())
		v = t.s.proposalView(ctx, p, viewer{
			by: c.Principal, userID: t.user.ID, provider: t.at.actor.Provider, connectionID: t.at.connectionID, linkBase: t.linkBase, direct: t.at.direct, askedHere: true, account: t.at.actor.UserID, button: mint,
		})
	default:
		// Anything else, such as the draft of an agent, is looked over in Marmot
		v.title, v.brief, _ = apiChange(a)
		if to := page(t.linkBase, detailsOf(a).EditURL); to != "" {
			v.url = to
		}
		if a.Status == assistant.ActionPending {
			v.stop, v.note = mint(pressStop), "Open it in Marmot to look it over and save it."
		}
	}
	v.note = join(problem, v.note)
	return t.s.withButtons(ctx, t.platform.Limits(), t.linkBase, v), rec
}

// withButtons keeps what a view's buttons mean and returns its message. Buttons that could not be kept are left out, and the page it links to does what they would.
func (s *Service) withButtons(ctx context.Context, l chat.Limits, linkBase string, v changeView) chat.Outgoing {
	out, buttons := v.message(l, linkBase)
	if err := s.store.keep(ctx, buttons); err != nil {
		log.Warn().Err(err).Msg("The buttons of a change in chat could not be kept")
		v.approve, v.stop, v.note = nil, nil, "Open it in Marmot to decide it."
		out, _ = v.message(l, linkBase)
	}
	return out
}

// button is a button of a message about a change. Those of every message about it mean the same thing, so that one press spends them all.
func (t *turn) button(kind string, a *assistant.Action, version string) *button {
	return newButton(t.at.connectionID, kind, t.thread.id+" "+t.thread.conversationID+" "+a.ID+" "+t.at.target.ThreadID, version, t.user.ID, a.ExpiresAt)
}

// mayApproveInChat reports whether a change through Marmot's own API may be approved in a direct message. The assistant decides again when it is.
func (t *turn) mayApproveInChat(ctx context.Context, a *assistant.Action) (may bool, why string) {
	if a.Destructive {
		return false, "To approve it, open it in Marmot: it needs a recent sign-in."
	}
	set, err := t.s.deps.Bots.Settings(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Whether changes may be approved from chat could not be read")
	}
	if err != nil || !set.ApproveFromChat {
		return false, "To approve it, open it in Marmot."
	}
	return true, ""
}

// options is what someone may do about a change through a plugin's tool in a direct message, as actions answers it.
type options struct {
	approve, stop bool
	// why is what stands in the way of approving it there, and code names it.
	why, code string
}

func (s *Service) may(ctx context.Context, userID, provider, id string) (options, error) {
	const elsewhere = "To decide it, open it in Marmot."
	who, err := s.deps.Actions.ChatPerson(ctx, userID, provider)
	if err != nil {
		return options{why: elsewhere}, err
	}
	can, err := s.deps.Actions.CanAs(ctx, who.Directly(), id)
	if err != nil {
		return options{why: elsewhere}, err
	}
	o, ok := can[id]
	if !ok {
		return options{why: elsewhere}, nil
	}
	out := options{approve: o.Approve.Allowed && len(o.Approve.Needs) == 0, stop: o.Reject.Allowed, why: elsewhere, code: o.Approve.Code}
	if !out.approve && o.Approve.Reason != "" {
		out.why = sentence(o.Approve.Reason)
	}
	return out, nil
}

// proposalPost is what a message about a change through a plugin's tool is recorded with: whose message it is and the plan it showed. The space in it tells it from the notices in channels, whose reference is the change alone.
type proposalPost struct{ proposal, user, version string }

func (p proposalPost) String() string { return p.proposal + " " + p.user + " " + p.version }
