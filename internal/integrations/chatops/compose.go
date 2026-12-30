package chatops

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	// maxBody is how much of a result a channel is shown, in characters, where the platform takes that much. The page has the rest.
	maxBody = 1500
	// cardRoom is left in a card for its title.
	cardRoom = 300
	maxName  = 150
	maxField = 300
	// maxFact is how much of one fact of a change's card is shown.
	maxFact = 500
	// cardWait is how long a message waits for the card of its change before it goes without.
	cardWait = 5 * time.Second

	// ButtonClaim is the kind of a button that says who looks at a change. Its ref is the change's id.
	ButtonClaim = "claim"
)

// Agents reads what agents did. It is tasks.Service: a viewer who may not read a run gets it without its result.
type Agents interface {
	Get(ctx context.Context, id string) (*tasks.Task, error)
	GetRun(ctx context.Context, id string, viewer auth.Principal) (*tasks.Run, error)
	KeptBack(ctx context.Context, runID string) (tasks.Kept, error)
}

// Changes reads the changes agents ask for. It is actions.Service: whoever may not see a change gets an error.
type Changes interface {
	Get(ctx context.Context, by auth.Principal, id string) (*actions.Proposal, error)
	Card(ctx context.Context, by auth.Principal, p *actions.Proposal) (*actions.Card, error)
}

// CardOf is the card of a change for someone who was shown it, or nil when it cannot be read, which its Facts then say.
func CardOf(ctx context.Context, from interface {
	Card(ctx context.Context, by auth.Principal, p *actions.Proposal) (*actions.Card, error)
}, by auth.Principal, p *actions.Proposal) *actions.Card {
	ctx, cancel := context.WithTimeout(ctx, cardWait)
	defer cancel()
	card, err := from.Card(ctx, by, p)
	if err != nil {
		log.Warn().Err(err).Str("proposal_id", p.ID).Msg("The card of a change could not be read for its message in chat")
		return nil
	}
	return card
}

// Facts are the facts of a change's card as plain text. They are whole: a message without room for them says so, and none that offers to approve a change may cut them.
func Facts(card *actions.Card, p *actions.Proposal) []actions.Fact {
	out := card.Facts(p)
	for i := range out {
		out[i].Label, out[i].Text = chat.PlainText(out[i].Label), chat.PlainText(out[i].Text)
	}
	return out
}

// waiting reports whether a change still waits for people, and settled whether nothing more becomes of it.
func waiting(status string) bool {
	return status == actions.StatusPending || status == actions.StatusApproving
}

func settled(status string) bool { return !waiting(status) && status != actions.StatusExecuting }

// readers are what the people of each team that uses a channel may all do. It is nil when that cannot be told for one of them, and the channel is then told only that there is something to open.
func (s *Service) readers(ctx context.Context, connectionID, channelID string) ([]auth.Principal, error) {
	teams, err := s.store.channelTeams(ctx, connectionID, channelID)
	if err != nil || s.audience == nil {
		return nil, err
	}
	var out []auth.Principal
	for _, id := range teams {
		p, err := s.audience.Audience(ctx, id)
		if err != nil || p == nil {
			log.Debug().Err(err).Str("team_id", id).Msg("What a channel's team may see could not be told, so the channel is told less")
			return nil, nil
		}
		out = append(out, p)
	}
	return out, nil
}

// all reports whether may holds for everyone, and there is someone.
func all(ps []auth.Principal, may func(auth.Principal) bool) bool {
	return len(ps) > 0 && !slices.ContainsFunc(ps, func(p auth.Principal) bool { return !may(p) })
}

func seesAgents(p auth.Principal) bool {
	return p != nil && (p.IsAdmin() || p.HasPermission("tasks", "view") || p.HasPermission("tasks", "read"))
}

// person is what an active user may do now, or nil.
func (s *Service) person(ctx context.Context, id string) (auth.Principal, error) {
	if id == "" {
		return nil, nil
	}
	u, err := s.users.Get(ctx, id)
	if errors.Is(err, user.ErrUserNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading user: %w", err)
	}
	if !u.Active || slices.Contains(reservedUsernames, u.Username) {
		return nil, nil
	}
	p, err := s.access.Principal(ctx, u)
	if err != nil {
		return nil, fmt.Errorf("reading what a user may do: %w", err)
	}
	return p, nil
}

// setBy is what whoever last saved a channel's setting may do now, or nil, with the setting. Both are nil when it is gone.
func (s *Service) setBy(ctx context.Context, id string) (auth.Principal, *Destination, error) {
	d, err := s.store.destination(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	p, err := s.person(ctx, d.ownerID)
	return p, d, err
}

// compose writes a notice, or nothing when nobody who asked for it may hear of it any more.
func (s *Service) compose(ctx context.Context, d *notice, l chat.Limits) (*chat.Outgoing, error) {
	if d.kind == postReport {
		return s.composeRun(ctx, d, l)
	}
	for id := range d.by {
		p, _, err := s.setBy(ctx, id)
		if err != nil {
			return nil, err
		}
		if seesAgents(p) {
			return s.composeChange(ctx, d, l)
		}
	}
	return nil, nil
}

// composeRun tells how a run ended. In a channel the agent reports to, its owner shares what it found with everyone there, so it is shown while the owner may read it, unless the run read data marked sensitive or was told text from outside that the agent was not saved to post. In a channel that only asked to hear of agents, everyone in every team that uses it must be allowed to read it, and so must whoever set it up to show results. Anything less leaves the words out and keeps the link.
func (s *Service) composeRun(ctx context.Context, d *notice, l chat.Limits) (*chat.Outgoing, error) {
	t, err := s.agents.Get(ctx, d.taskID)
	if err != nil {
		return nil, fmt.Errorf("reading an agent: %w", err)
	}
	r, err := s.agents.GetRun(ctx, d.ref, nil)
	if err != nil {
		return nil, fmt.Errorf("reading a run: %w", err)
	}
	readers, err := s.readers(ctx, d.connectionID, d.channelID)
	if err != nil {
		return nil, err
	}
	seen := all(readers, seesAgents)
	card := cardAbout{named: seen, why: seen}
	if slices.Contains(slices.Collect(maps.Values(d.by)), true) {
		card.named = true
		r.Result, card.kept, err = s.ownersResult(ctx, t, d.ref)
	} else {
		var heard bool
		if r.Result, heard, err = s.settingsResult(ctx, d, readers); err == nil && !heard {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return s.fit(ctx, d, l, runCard(t, r, card, bodyRoom(l)), tasks.RunPath(t.ID, r.ID), nil), nil
}

// resultFor is what a run found as p may read it now, or nil.
func (s *Service) resultFor(ctx context.Context, runID string, p auth.Principal) (*agent.Result, error) {
	if p == nil {
		return nil, nil
	}
	r, err := s.agents.GetRun(ctx, runID, p)
	if err != nil {
		return nil, fmt.Errorf("reading a run: %w", err)
	}
	return r.Result, nil
}

// ownersResult is what a run found when its agent's owner may share it, or nil, and what else keeps it back.
func (s *Service) ownersResult(ctx context.Context, t *tasks.Task, runID string) (*agent.Result, tasks.Kept, error) {
	if t.Owner == nil || t.Owner.Type != tasks.RunAsUser {
		return nil, "", nil
	}
	owner, err := s.person(ctx, t.Owner.ID)
	if err != nil {
		return nil, "", err
	}
	found, err := s.resultFor(ctx, runID, owner)
	if err != nil || found == nil {
		return nil, "", err
	}
	if kept, err := s.agents.KeptBack(ctx, runID); err != nil || kept != "" {
		return nil, kept, err
	}
	return found, "", nil
}

// settingsResult is what a run found when a channel's own setting asks for results and everyone concerned may read it, or nil. heard is whether anyone who set the channel up may still hear of agents at all.
func (s *Service) settingsResult(ctx context.Context, d *notice, readers []auth.Principal) (found *agent.Result, heard bool, err error) {
	sent := false
	for id := range d.by {
		p, setting, err := s.setBy(ctx, id)
		if err != nil {
			return nil, false, err
		}
		if !seesAgents(p) {
			continue
		}
		heard = true
		if setting.IncludeResults {
			r, err := s.resultFor(ctx, d.ref, p)
			if err != nil {
				return nil, false, err
			}
			sent = sent || r != nil
		}
	}
	if !sent {
		return nil, heard, nil
	}
	for _, p := range readers {
		if found, err = s.resultFor(ctx, d.ref, p); err != nil || found == nil {
			return nil, heard, err
		}
	}
	return found, heard, nil
}

// cardAbout is what a channel may know of a run beside its result: which agent it was, why it failed, and what keeps the result back.
type cardAbout struct {
	named, why bool
	kept       tasks.Kept
}

// bodyRoom is how many characters a card's body may have.
func bodyRoom(l chat.Limits) int {
	room := maxBody
	if l.Body > 0 {
		room = min(room, l.Body)
	}
	if l.Card > 0 {
		room = min(room, l.Card-cardRoom)
	}
	return max(room, 1)
}

// runCard says how a run ended.
func runCard(t *tasks.Task, r *tasks.Run, about cardAbout, room int) *chat.Card {
	name := "An agent"
	if about.named {
		name = chat.Truncate(chat.PlainText(t.Name), maxName)
	}
	c := &chat.Card{Kind: postReport, Tone: chat.ToneWarning}
	switch {
	case r.Status == tasks.StatusCancelled:
		c.Title = name + " was stopped"
	case r.Outcome == agent.OutcomeNotCompleted, r.Outcome == agent.OutcomeDeclined:
		c.Title = name + " could not do what it was asked"
	case r.ErrorCode == tasks.CodeLimitExceeded:
		c.Title = name + " was stopped by a limit on all agents"
	case r.Status == tasks.StatusFailed:
		c.Title, c.Tone = name+" failed", chat.ToneDanger
	case r.Outcome == agent.OutcomePartial:
		c.Title = name + " finished part of its work"
	default:
		c.Title, c.Tone = name+" has a new result", chat.ToneInfo
	}
	switch {
	case r.Result != nil:
		c.Body = agent.ChatText(r.Result, room)
	case about.kept == tasks.KeptSensitive:
		c.Body = "It read data marked sensitive, so the result is only in Marmot."
	case about.kept != "":
		c.Body = "It was sent text from outside Marmot, so the result is only in Marmot."
	case r.Status == tasks.StatusSucceeded:
		c.Body = "Open the run in Marmot to read it."
	case about.why && r.Error != "":
		c.Body = chat.Escape(chat.Truncate(r.ErrorForAll(), room))
	default:
		c.Body = "Open the run in Marmot to see why."
	}
	return c
}

// composeChange tells that a change waits, or what became of it. What it would do is in it only when everyone in every team that uses the channel may see the change.
func (s *Service) composeChange(ctx context.Context, d *notice, l chat.Limits) (*chat.Outgoing, error) {
	readers, err := s.readers(ctx, d.connectionID, d.channelID)
	if err != nil {
		return nil, err
	}
	var (
		p     *actions.Proposal
		least auth.Principal
	)
	for _, reader := range readers {
		// Whatever the reason somebody cannot be shown it, they are not
		seen, err := s.changes.Get(ctx, reader, d.ref)
		if err != nil {
			p = nil
			break
		}
		// It is shown as whoever may see the least of it sees it
		if p == nil || !reader.HasPermission("assets", "view") {
			p, least = seen, reader
		}
	}
	var card *actions.Card
	if p != nil && waiting(d.status) {
		card = CardOf(ctx, s.changes, least, p)
	}
	claimed, err := s.store.claimedBy(ctx, d.ref)
	if err != nil {
		return nil, err
	}
	name := ""
	if d.taskID != "" && all(readers, seesAgents) {
		t, err := s.agents.Get(ctx, d.taskID)
		if err != nil && !errors.Is(err, tasks.ErrNotFound) {
			return nil, fmt.Errorf("reading an agent: %w", err)
		}
		if t != nil {
			name = t.Name
		}
	}
	var buttons []chat.Button
	if waiting(d.status) && claimed == "" {
		// Kept for as long as the message is known: pressing it for a change that no longer waits says so
		id, err := s.store.newButton(ctx, d.connectionID, ButtonClaim, d.ref, s.now().Add(keepPosts))
		if err != nil {
			return nil, err
		}
		buttons = []chat.Button{{ID: id, Label: "Claim"}}
	}
	return s.fit(ctx, d, l, changeCard(p, card, name, d.status, claimed, l), actions.Path(d.ref), buttons), nil
}

// WhatBecame is the sentence of actions.WhatBecame for a message, where the names in it are nobody's markup.
func WhatBecame(p *actions.Proposal) string {
	named := *p
	named.DecidedByName = chat.Escape(p.DecidedByName)
	named.Approvals = slices.Clone(p.Approvals)
	for i := range named.Approvals {
		named.Approvals[i].Name = chat.Escape(named.Approvals[i].Name)
	}
	_, text := actions.WhatBecame(&named)
	return text
}

// changeCard says what a change is and how it stands. p is nil when the channel may not see it, and name is empty when it may not know which agent asked.
func changeCard(p *actions.Proposal, card *actions.Card, name, status, claimed string, l chat.Limits) *chat.Card {
	who := "An agent"
	if name != "" {
		who = chat.Truncate(chat.PlainText(name), maxName)
	}
	asks, makes, made, subject := who+" asks for a change", who+" is making its change", who+" made its change", "A change by "+who
	if p != nil && p.UndoOf != "" {
		// An undo is the doing of whoever pressed it, and the agent's only in what it undoes
		person := chat.Truncate(chat.PlainText(p.AskedBy().Name), maxName)
		if person == "" {
			person = "Someone"
		}
		whose := "a change by " + strings.Replace(who, "An agent", "an agent", 1)
		asks, makes, made, subject = person+" asks to undo "+whose, person+" is undoing "+whose, person+" undid "+whose, "The undo of "+whose
	}
	stands := actions.Proposal{}
	if p != nil {
		stands = *p
	}
	stands.Status = status
	became := WhatBecame(&stands)
	c := &chat.Card{Kind: postProposal, Tone: chat.ToneInfo}
	switch status {
	case actions.StatusPending, actions.StatusApproving:
		c.Title, c.Tone, c.LinkLabel = asks, chat.ToneWarning, "Review in Marmot"
		c.Body = "It waits for approval in Marmot."
		if claimed != "" {
			c.Body += "\n" + chat.Escape(claimed) + " is looking at it."
		}
	case actions.StatusExecuting:
		c.Title, c.Body = makes, became
	case actions.StatusSucceeded:
		c.Title, c.Body = made, became
		if stands.UndoUnknown {
			c.Title, c.Tone = subject+" may have been undone", chat.ToneWarning
		}
	case actions.StatusUndone:
		c.Title, c.Body = subject+" was undone", became
	case actions.StatusRejected:
		c.Title, c.Body = subject+" was declined", became
		if stands.Cancelled {
			c.Title = subject + " was cancelled"
		}
	case actions.StatusExpired:
		c.Title, c.Body = subject+" expired", became
	case "":
		c.Title, c.Body = subject+" is gone", "It is no longer in Marmot."
	default:
		if p != nil && p.OutcomeUnknown {
			c.Title, c.Tone, c.Body = subject+" may have run", chat.ToneWarning, became
			break
		}
		c.Title, c.Tone, c.Body = subject+" did not run as planned", chat.ToneDanger, became
		if p == nil {
			// Whether it ran is not known here
			c.Title, c.Body = subject+" did not go as planned", "Open it in Marmot to see why."
		}
	}
	if p == nil {
		return c
	}
	field := func(label, value string, most int) {
		if value = chat.PlainText(value); value != "" && (l.Fields == 0 || len(c.Fields) < l.Fields) {
			if l.FieldValue > 0 {
				most = min(most, l.FieldValue)
			}
			if l.FieldLabel > 0 {
				label = chat.Truncate(label, l.FieldLabel)
			}
			c.Fields = append(c.Fields, chat.Field{Label: label, Value: chat.Truncate(value, most)})
		}
	}
	title := p.ToolTitle
	if title == "" {
		title = strings.ReplaceAll(p.Action, "_", " ")
	}
	field("Change", title, maxField)
	field("On", p.Target, maxField)
	field("Pipeline", p.Source, maxField)
	if waiting(status) {
		if n := p.ApprovalsRequired; n > 1 {
			field("Approvals", strconv.Itoa(len(p.Approvals))+" of "+strconv.Itoa(n), maxField)
		}
		for _, f := range Facts(card, p) {
			field(f.Label, f.Text, maxFact)
		}
		field("Expires", p.ExpiresAt.UTC().Format("2 January 2006, 15:04")+" UTC", maxField)
	}
	return c
}

// fit gives a card its link and buttons, and takes out what the platform has no room for.
func (s *Service) fit(ctx context.Context, d *notice, l chat.Limits, c *chat.Card, path string, buttons []chat.Button) *chat.Outgoing {
	if l.Title > 0 {
		c.Title = chat.Truncate(c.Title, l.Title)
	}
	c.URL = s.URL(ctx, d.connectionID, path)
	out := &chat.Outgoing{Card: c, Buttons: buttons, LinkBase: s.URL(ctx, d.connectionID, "")}
	err := chat.Fit(l, *out)
	for _, most := range []int{200, 80} {
		if err == nil || len(c.Fields) == 0 {
			break
		}
		// What there is little of, such as which change it is and what it is on, stays whole
		less := *c
		less.Fields = slices.Clone(c.Fields)
		for i := range less.Fields {
			less.Fields[i].Label, less.Fields[i].Value = chat.Truncate(less.Fields[i].Label, most), chat.Truncate(less.Fields[i].Value, most)
		}
		out.Card = &less
		err = chat.Fit(l, *out)
	}
	if err != nil {
		log.Debug().Err(err).Str("about", d.ref).Msg("A message to a channel was too long, so it holds less")
		short := *c
		short.Fields, short.Body = nil, "Open it in Marmot to read it."
		out.Card = &short
	}
	return out
}

// Claim records that a user looks at a change that waits, for the button under a message in a channel. It decides nothing: they still approve or decline as anyone does. on is the message with the button, and update what it reads now, nil when it stays as it is. The reply is for them alone, and is there also with an error.
func (s *Service) Claim(ctx context.Context, connectionID, userID, proposalID string, on chat.Ref) (reply string, update *chat.Outgoing, err error) {
	const (
		gone  = "That change is not there any more, or is not yours to approve."
		later = "Marmot could not do that. Try again in a moment."
	)
	if _, err := uuid.Parse(proposalID); err != nil || s.changes == nil || s.agents == nil {
		return gone, nil, nil //nolint:nilerr // an id that is none names no change
	}
	creds, platform, err := s.Credentials(ctx, connectionID)
	if err != nil {
		return later, nil, err
	}
	is, err := s.store.isPostOf(ctx, connectionID, on, proposalID)
	if err != nil {
		return later, nil, err
	}
	if !is {
		return gone, nil, nil
	}
	if _, err := s.allowed(ctx, platform, creds, on.ChannelID, nil); errors.Is(err, ErrExternal) {
		return "People outside your company can read this channel, so open the change in Marmot instead.", nil, nil
	} else if err != nil {
		return later, nil, err
	}
	u, err := s.users.Get(ctx, userID)
	if err != nil {
		return later, nil, fmt.Errorf("reading user: %w", err)
	}
	by, err := s.usable(ctx, u)
	if errors.Is(err, ErrNotLinked) {
		return gone, nil, nil
	}
	if err != nil {
		return later, nil, err
	}
	p, err := s.changes.Get(ctx, by, proposalID)
	switch {
	case err != nil:
		return gone, nil, nil //nolint:nilerr // whoever may not see a change is not told why
	case !waiting(p.Status):
		return "That change no longer waits for approval.", nil, nil
	case !p.CanApprove:
		return "You cannot approve that change, so it is left for somebody who can.", nil, nil
	}
	holder, err := s.store.claim(ctx, p.ID, u.ID, creds.Provider)
	if err != nil {
		return later, nil, err
	}
	if holder != u.ID {
		who, err := s.store.claimedBy(ctx, p.ID)
		if err != nil || who == "" {
			who = "Somebody else"
		}
		return who + " is already looking at it.", nil, nil
	}
	reply = "It is yours to look at. Approve or decline it in Marmot"
	if link := s.URL(ctx, connectionID, actions.Path(p.ID)); link != "" {
		reply += ": " + link
	} else {
		reply += "."
	}
	update, err = s.composeChange(ctx, &notice{kind: postProposal, ref: p.ID, taskID: p.TaskID, status: p.Status, connectionID: connectionID, channelID: on.ChannelID}, platform.Limits())
	if err != nil {
		// The claim stands, and whoever posts brings the message up to date
		return reply, nil, nil //nolint:nilerr // see above
	}
	return reply, update, nil
}
