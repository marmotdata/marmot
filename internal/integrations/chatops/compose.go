package chatops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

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

	// ButtonClaim is the kind of a button that says who looks at a change. Its ref is the change's id.
	ButtonClaim = "claim"
)

// Agents reads what agents did. It is tasks.Service: a viewer who may not read a run gets it without its result.
type Agents interface {
	Get(ctx context.Context, id string) (*tasks.Task, error)
	GetRun(ctx context.Context, id string, viewer auth.Principal) (*tasks.Run, error)
}

// Changes reads the changes agents ask for. It is actions.Service: whoever may not see a change gets an error.
type Changes interface {
	Get(ctx context.Context, by auth.Principal, id string) (*actions.Proposal, error)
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

// composeRun tells how a run ended. What it found is in it only when everyone in every team that uses the channel may read it, and so may whoever sent it there: the agent's owner, or whoever set the channel up to show results. Anything less leaves the words out and keeps the link.
func (s *Service) composeRun(ctx context.Context, d *notice, l chat.Limits) (*chat.Outgoing, error) {
	t, err := s.agents.Get(ctx, d.taskID)
	if err != nil {
		return nil, fmt.Errorf("reading an agent: %w", err)
	}
	r, err := s.agents.GetRun(ctx, d.ref, nil)
	if err != nil {
		return nil, fmt.Errorf("reading a run: %w", err)
	}
	result := func(p auth.Principal) (*agent.Result, error) {
		seen, err := s.agents.GetRun(ctx, d.ref, p)
		if err != nil {
			return nil, fmt.Errorf("reading a run: %w", err)
		}
		return seen.Result, nil
	}

	heard, sent := false, false
	for id, reports := range d.by {
		var sender auth.Principal
		if reports {
			heard = true
			if t.Owner != nil && t.Owner.Type == tasks.RunAsUser {
				if sender, err = s.person(ctx, t.Owner.ID); err != nil {
					return nil, err
				}
			}
		} else {
			p, setting, err := s.setBy(ctx, id)
			if err != nil {
				return nil, err
			}
			if !seesAgents(p) {
				continue
			}
			heard = true
			if setting.IncludeResults {
				sender = p
			}
		}
		if sender == nil {
			continue
		}
		found, err := result(sender)
		if err != nil {
			return nil, err
		}
		sent = sent || found != nil
	}
	if !heard {
		return nil, nil
	}

	readers, err := s.readers(ctx, d.connectionID, d.channelID)
	if err != nil {
		return nil, err
	}
	r.Result = nil
	if sent {
		for _, p := range readers {
			if r.Result, err = result(p); err != nil {
				return nil, err
			}
			if r.Result == nil {
				break
			}
		}
	}
	return s.fit(ctx, d, l, runCard(t, r, all(readers, seesAgents), bodyRoom(l)), tasks.RunPath(t.ID, r.ID), nil), nil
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

// runCard says how a run ended. named is whether the channel may know which agent it was and why it failed.
func runCard(t *tasks.Task, r *tasks.Run, named bool, room int) *chat.Card {
	name := "An agent"
	if named {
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
	case r.Status == tasks.StatusSucceeded:
		c.Body = "Open the run in Marmot to read it."
	case named && r.Error != "":
		c.Body = chat.Escape(chat.Truncate(r.Error, room))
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
	var p *actions.Proposal
	for _, reader := range readers {
		// Whatever the reason somebody cannot be shown it, they are not
		if p, err = s.changes.Get(ctx, reader, d.ref); err != nil {
			p = nil
			break
		}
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
	return s.fit(ctx, d, l, changeCard(p, name, d.status, claimed, l), actions.Path(d.ref), buttons), nil
}

// changeCard says what a change is and how it stands. p is nil when the channel may not see it, and name is empty when it may not know which agent asked.
func changeCard(p *actions.Proposal, name, status, claimed string, l chat.Limits) *chat.Card {
	who := "An agent"
	if name != "" {
		who = chat.Truncate(chat.PlainText(name), maxName)
	}
	by := func(did string, names ...string) string {
		names = slices.DeleteFunc(names, func(n string) bool { return n == "" })
		if len(names) == 0 {
			return did + "."
		}
		return did + " by " + chat.Escape(strings.Join(names, " and ")) + "."
	}
	approved, declined := "It was approved.", "It was declined."
	if p != nil {
		var names []string
		for _, a := range p.Approvals {
			names = append(names, a.Username)
		}
		approved, declined = by("It was approved", names...), by("It was declined", p.DecidedBy)
	}
	c := &chat.Card{Kind: postProposal, Tone: chat.ToneInfo}
	switch status {
	case actions.StatusPending, actions.StatusApproving:
		c.Title, c.Tone, c.LinkLabel = who+" asks for a change", chat.ToneWarning, "Review in Marmot"
		c.Body = "It waits for approval in Marmot."
		if claimed != "" {
			c.Body += "\n" + chat.Escape(claimed) + " is looking at it."
		}
	case actions.StatusExecuting:
		c.Title, c.Body = who+" is making its change", approved
	case actions.StatusSucceeded:
		c.Title, c.Body = who+" made its change", approved
	case actions.StatusUndone:
		c.Title, c.Body = "A change by "+who+" was undone", approved+" It has since been undone."
	case actions.StatusRejected:
		c.Title, c.Body = "A change by "+who+" was declined", declined
	case actions.StatusExpired:
		c.Title, c.Body = "A change by "+who+" expired", "Nobody decided about it in time, so nothing was changed."
	case "":
		c.Title, c.Body = "A change by "+who+" is gone", "It is no longer in Marmot."
	default:
		c.Title, c.Tone, c.Body = "A change by "+who+" did not run as planned", chat.ToneDanger, "Open it in Marmot to see why."
	}
	if p == nil {
		return c
	}
	field := func(label, value string) {
		if value = chat.PlainText(value); value != "" && (l.Fields == 0 || len(c.Fields) < l.Fields) {
			most := maxField
			if l.FieldValue > 0 {
				most = min(most, l.FieldValue)
			}
			c.Fields = append(c.Fields, chat.Field{Label: label, Value: chat.Truncate(value, most)})
		}
	}
	title := p.ToolTitle
	if title == "" {
		title = strings.ReplaceAll(p.Action, "_", " ")
	}
	field("Change", title)
	field("On", p.Target)
	field("Pipeline", p.Source)
	if waiting(status) {
		if n := p.ApprovalsRequired; n > 1 {
			field("Approvals", strconv.Itoa(len(p.Approvals))+" of "+strconv.Itoa(n))
		}
		field("Needs approval because", p.ApprovalReason)
		field("Expires", p.ExpiresAt.UTC().Format("2 January 2006, 15:04")+" UTC")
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
	if err := chat.Fit(l, *out); err != nil {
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
