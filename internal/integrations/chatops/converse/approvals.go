package converse

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

const (
	// overdue is how a change stands that nobody decided on in time, and noLonger one that somebody may not see any more, such as after they left the team that approves it.
	overdue  = "Nobody decided in time, so nothing changed. If it is still needed, ask for it again."
	noLonger = "You are not one of the people who may decide it any more. If you should be, ask a Marmot administrator."
	// askedWait is how long a card waits to say who was asked.
	askedWait = 10 * time.Second
	// decideWait bounds one decision, the change it runs included.
	decideWait = 5 * time.Minute
	// maxNamed is how many of the people who were asked are named.
	maxNamed = 3
)

// What the buttons of a direct message about a change do. It is decided at once, with no conversation to carry on.
const (
	pressProposal = "proposal_approve"
	pressTurnDown = "proposal_stop"
)

// Users reads who a message about a change was sent to.
type Users interface {
	Get(ctx context.Context, id string) (*user.User, error)
}

// Announcer tells the people a change waits on in a direct message, besides whoever next tells. The changes come from actions.Service, which is made before the Service that sends messages, so that one is given later.
type Announcer struct {
	next actions.Announcer
	svc  atomic.Pointer[Service]
}

// NewAnnouncer returns next with direct messages besides, once Use was called.
func NewAnnouncer(next actions.Announcer) *Announcer { return &Announcer{next: next} }

// Use has s send the messages.
func (a *Announcer) Use(s *Service) { a.svc.Store(s) }

// Waiting implements actions.Announcer.
func (a *Announcer) Waiting(ctx context.Context, p *actions.Proposal, userIDs []string) {
	if a.next != nil {
		a.next.Waiting(ctx, p, userIDs)
	}
	if s := a.svc.Load(); s != nil {
		s.askEach(p, userIDs)
	}
}

// Ended implements actions.Announcer. The messages already sent are edited to say so.
func (a *Announcer) Ended(ctx context.Context, p *actions.Proposal) {
	if a.next != nil {
		a.next.Ended(ctx, p)
	}
}

// askEach sends a change to each of the people it waits on who linked an account. Whoever asked for it in a conversation already has it there.
func (s *Service) askEach(p *actions.Proposal, userIDs []string) {
	if s.deps.Actions == nil {
		return
	}
	id, by, inConversation := p.ID, p.AskedBy().ID, p.OriginKind() == actions.OriginChatTurn
	sent := make(chan struct{})
	s.asking.Store(id, sent)
	done := func() { s.asking.CompareAndDelete(id, sent); close(sent) }
	if !s.start(func(ctx context.Context) {
		defer done()
		for _, u := range userIDs {
			if inConversation && u == by {
				continue
			}
			at, err := s.deps.Bots.Reach(ctx, u)
			if err != nil {
				log.Warn().Err(err).Msg("Where to ask someone about a change could not be read")
				continue
			}
			for _, r := range at {
				if err := s.ask(ctx, r, u, id); err != nil && ctx.Err() == nil {
					log.Warn().Err(err).Str("connection_id", r.ConnectionID).Msg("Asking someone about a change in chat failed")
				}
			}
		}
	}) {
		done()
	}
}

// ask sends one person a change in a direct message, once: when it is planned again the message they have is edited.
func (s *Service) ask(ctx context.Context, to chatops.Reachable, userID, id string) error {
	if there, err := s.store.asked(ctx, to.ConnectionID, id, userID); err != nil || there {
		return err
	}
	p, err := s.visible(ctx, userID, id)
	if err != nil {
		return err
	}
	creds, platform, err := s.deps.Bots.Credentials(ctx, to.ConnectionID)
	if err != nil {
		return err
	}
	l, linkBase := platform.Limits(), s.deps.Bots.URL(ctx, to.ConnectionID, "")
	out := s.withButtons(ctx, l, linkBase, s.proposalView(ctx, p, viewer{userID: userID, provider: to.Provider, connectionID: to.ConnectionID, linkBase: linkBase, direct: true}))
	var ref chat.Ref
	err = chat.Retry(ctx, replyWait, func(ctx context.Context) error {
		channel, err := platform.DirectChannel(ctx, creds, to.ExternalUserID)
		if err == nil {
			ref, err = platform.Send(ctx, creds, chat.Target{ChannelID: channel}, out)
		}
		return err
	})
	if err != nil {
		return chatops.Clean(creds, err)
	}
	return s.store.posted(context.WithoutCancel(ctx), to.ConnectionID, ref, "", proposalRecord(p, userID, s.now()), s.now())
}

func proposalOpen(p *actions.Proposal, now time.Time) bool {
	return (p.Status == actions.StatusPending || p.Status == actions.StatusApproving) && p.ExpiresAt.After(now)
}

// proposalRecord is what to record about a message that shows p to someone. It stays open while the message is still to be edited.
func proposalRecord(p *actions.Proposal, userID string, now time.Time) post {
	rec := post{kind: kindProposal, refersTo: proposalPost{proposal: p.ID, user: userID, version: p.Version}.String(), state: stateDone}
	if proposalOpen(p, now) || p.Status == actions.StatusExecuting {
		rec.state = stateOpen
	}
	return rec
}

// visible reads a change as someone may see it now, or actions.ErrNotFound.
func (s *Service) visible(ctx context.Context, userID, id string) (*actions.Proposal, error) {
	u, err := s.active(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.deps.Actions.Get(ctx, auth.NewUserPrincipal(u), id)
}

// active reads someone who may still use Marmot, or actions.ErrNotFound.
func (s *Service) active(ctx context.Context, userID string) (*user.User, error) {
	u, err := s.deps.Users.Get(ctx, userID)
	if errors.Is(err, user.ErrUserNotFound) || err == nil && !u.Active {
		return nil, actions.ErrNotFound
	}
	return u, err
}

// inChannel reads the change of a channel's message as the team that reads the channel now may see it.
func (s *Service) inChannel(ctx context.Context, m post, userID, id string) (*actions.Proposal, error) {
	u, err := s.active(ctx, userID)
	if err != nil {
		return nil, err
	}
	by, err := s.channelReader(ctx, m.connectionID, m.channelID, u)
	if err != nil {
		return nil, err
	}
	return s.deps.Actions.Get(actions.InConversation(ctx, m.conversationID), by, id)
}

// bareOutcome is how a change stands, without a word of what it is or who had a part in it.
func bareOutcome(p *actions.Proposal, now time.Time) string {
	if proposalOpen(p, now) {
		return "It waits in Marmot."
	}
	bare := *p
	bare.Approvals, bare.DecidedBy = nil, ""
	return outcome(&bare, false)
}

// viewer is who a message about a change is for, and where it is.
type viewer struct {
	userID, provider, connectionID, linkBase string
	direct                                   bool
	// askedHere is set where they asked for it, in a conversation: the message then says who else was asked.
	askedHere bool
	// account is theirs on the platform, for sending them a change that a channel does not decide.
	account string
	// button makes a button in place of one that decides at once.
	button func(kind string) *button
}

// proposalView is a change through a plugin's tool as a message shows it to someone, with what they may do about it there.
func (s *Service) proposalView(ctx context.Context, p *actions.Proposal, to viewer) changeView {
	v := changeView{url: page(to.linkBase, actions.Path(p.ID))}
	v.title, v.brief, v.full = toolChange(p)
	if !proposalOpen(p, s.now()) {
		v.note = outcome(p, to.direct)
		return v
	}
	// Asked as in a direct message: from a channel it would only say that a channel does not decide
	can, err := s.may(ctx, to.userID, to.provider, p.ID)
	if err != nil {
		log.Warn().Err(err).Msg("What someone may do about a change could not be told for its message in chat")
	}
	mint := to.button
	if mint == nil {
		mint = func(kind string) *button {
			return newButton(to.connectionID, map[string]string{pressApprove: pressProposal, pressStop: pressTurnDown}[kind], p.ID, p.Version, to.userID, p.ExpiresAt)
		}
	}
	asker := p.AskedBy().ID == to.userID
	if can.stop {
		v.stop, v.stopLabel = mint(pressStop), "Decline"
		if asker {
			v.stopLabel = "Cancel"
		}
	}
	switch {
	case can.approve && to.direct:
		v.approve, v.note = mint(pressApprove), "Nothing has changed yet. Approve it to go ahead."
	case can.approve:
		v.note = s.sentApart(ctx, p.ID, to)
	case to.askedHere:
		v.note = s.whoWasAsked(ctx, p.ID, to.userID, can)
	default:
		v.note = can.why
	}
	if !asker {
		v.note = join(chat.Escape(actions.AskedNote(p)), v.note)
	}
	return v
}

// sentApart sends someone in a channel the change they may approve in a direct message, and says so.
func (s *Service) sentApart(ctx context.Context, id string, to viewer) string {
	there, err := s.store.asked(ctx, to.connectionID, id, to.userID)
	if err == nil && !there && to.account != "" {
		err = s.ask(ctx, chatops.Reachable{ConnectionID: to.connectionID, Provider: to.provider, ExternalUserID: to.account}, to.userID, id)
		there = err == nil
	}
	if err != nil {
		log.Warn().Err(err).Str("connection_id", to.connectionID).Msg("Sending someone their own change in a direct message failed")
	}
	if there {
		return "I sent it to you in a direct message, where you can approve it."
	}
	return "To approve it, open it in Marmot."
}

// whoWasAsked tells whoever asked for a change where it waits.
func (s *Service) whoWasAsked(ctx context.Context, id, userID string, can options) string {
	if sent, ok := s.asking.Load(id); ok {
		wait := time.NewTimer(askedWait)
		defer wait.Stop()
		select {
		case <-sent.(chan struct{}): //nolint:forcetypeassert // only askEach stores here
		case <-wait.C:
		case <-ctx.Done():
		}
	}
	names, err := s.store.askedNames(ctx, id, userID)
	if err != nil {
		log.Warn().Err(err).Msg("Who was asked about a change could not be read")
		return can.why
	}
	switch {
	case len(names) > 0:
		return "It needs someone else to approve it. I asked " + listed(names) + " in a direct message."
	case can.code == "not_allowed":
		return "It needs someone else to approve it, and I could not reach anyone who may in chat. It waits in Marmot."
	}
	return can.why
}

func listed(names []string) string {
	shown := make([]string, 0, maxNamed+1)
	for _, n := range names[:min(len(names), maxNamed)] {
		shown = append(shown, chat.Escape(n))
	}
	if n := len(names) - maxNamed; n > 0 {
		shown = append(shown, fmt.Sprintf("%d more", n))
	}
	if len(shown) == 1 {
		return shown[0]
	}
	return strings.Join(shown[:len(shown)-1], ", ") + " and " + shown[len(shown)-1]
}

// outcome says what became of a change, and who decided. Why it failed is the plugin's to say and may tell more than a channel should read.
func outcome(p *actions.Proposal, direct bool) string {
	approved := "Approved."
	var names []string
	for _, a := range p.Approvals {
		names = append(names, a.Username)
	}
	if len(names) > 0 {
		approved = "Approved by " + listed(names) + "."
	} else if p.ApprovalRule == actions.RuleNone || p.ApprovalRule == actions.RuleEarlier {
		approved = "It needed no approval."
	}
	why := ""
	if direct && p.Error != "" {
		why = "\n" + chat.Escape(cut(p.Error, 300))
	}
	switch p.Status {
	case actions.StatusExecuting:
		return approved + " It is running."
	case actions.StatusSucceeded:
		return approved + " Done."
	case actions.StatusUndone:
		return approved + " It was done, and undone since."
	case actions.StatusRejected:
		by := strings.TrimPrefix(p.DecidedBy, "user:")
		if by == "" {
			return "Declined. Nothing changed."
		}
		if a := p.AskedBy(); a.Type == actions.ApproverUser && a.Name == by {
			return "Cancelled by " + chat.Escape(by) + ". Nothing changed."
		}
		return "Declined by " + chat.Escape(by) + ". Nothing changed."
	case actions.StatusStale:
		return approved + " What it would change is no longer the same, so it did not run."
	case actions.StatusFailed, actions.StatusRefused:
		if p.OutcomeUnknown {
			return approved + " " + unknownOutcome
		}
		return approved + " It did not work. See it in Marmot." + why
	}
	return overdue
}

// pressOwn decides on a change from a message of its own.
func (s *Service) pressOwn(ctx context.Context, at place, u *user.User, b *button, on chat.Ref) chat.PressResult {
	approve := b.kind == pressProposal
	if approve && !at.direct {
		return chat.PressResult{Reply: "Changes are only approved in a direct message."}
	}
	if s.deps.Actions == nil {
		return chat.PressResult{Reply: pressedLate}
	}
	spent, err := s.store.use(ctx, b, s.now())
	if err != nil {
		log.Error().Err(err).Str("connection_id", at.connectionID).Msg("Acting on a chat button failed")
		return chat.PressResult{Reply: tryLater}
	}
	if !spent {
		return chat.PressResult{Reply: pressedLate}
	}
	if !s.start(func(ctx context.Context) {
		// Once pressed it is seen through, also when the server is stopping
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), decideWait)
		defer cancel()
		problem := ""
		if err := s.decideProposal(ctx, at, u.ID, b, approve); err != nil {
			_, message, known := actions.CodeOf(err)
			if !known {
				log.Error().Err(err).Str("connection_id", at.connectionID).Msg("Deciding on a change from chat failed")
				message = tryLater
			}
			problem = sentence(message)
			if errors.Is(err, actions.ErrNotFound) {
				problem = noLonger
			}
		}
		p, err := s.store.post(ctx, at.connectionID, on.ChannelID, on.MessageID)
		if err != nil {
			log.Warn().Err(err).Msg("The message of a change in chat could not be found")
		}
		if p != nil && p.kind == kindProposal {
			s.showProposal(ctx, *p, problem)
		}
		s.refresh(ctx, b.ref)
	}) {
		return chat.PressResult{Reply: tryLater}
	}
	return chat.PressResult{}
}

func (s *Service) decideProposal(ctx context.Context, at place, userID string, b *button, approve bool) error {
	who, err := s.deps.Actions.ChatPerson(ctx, userID, at.actor.Provider)
	if err != nil {
		return err
	}
	if at.direct {
		who = who.Directly()
	}
	if approve {
		_, err = s.deps.Actions.Approve(ctx, who, b.ref, b.version, "")
	} else {
		_, err = s.deps.Actions.Reject(ctx, who, b.ref, "")
	}
	return err
}

// refresh edits the messages about changes that are not as they show, or only those about one.
func (s *Service) refresh(ctx context.Context, id string) {
	for after := (*post)(nil); ; {
		posts, err := s.store.openProposals(ctx, id, after, s.now())
		if err != nil {
			if ctx.Err() == nil {
				log.Warn().Err(err).Msg("Reading the messages about changes in chat failed")
			}
			return
		}
		for _, p := range posts {
			if ctx.Err() != nil {
				return
			}
			s.showProposal(ctx, p, "")
		}
		if len(posts) < proposalPage {
			return
		}
		after = &posts[len(posts)-1]
	}
}

// showProposal edits a message about a change to how it stands, unless it reads so already. problem is why a press did nothing.
func (s *Service) showProposal(ctx context.Context, m post, problem string) {
	parts := strings.SplitN(m.refersTo, " ", 3)
	if len(parts) != 3 {
		return
	}
	id, userID, version := parts[0], parts[1], parts[2]
	open := true
	msg, done := s.messages.hold(m.connectionID + " " + m.channelID + " " + m.messageID)
	defer func() { done(open) }()
	p, err := s.visible(ctx, userID, id)
	gone := errors.Is(err, actions.ErrNotFound)
	if err != nil && !gone {
		if ctx.Err() == nil {
			log.Warn().Err(err).Msg("A change could not be read for its message in chat")
		}
		return
	}
	shows := "gone"
	if !gone {
		shows = p.Status + " " + p.Version
		if m.dead {
			// Its buttons are made again, once: what may not be approved here has none to make
			shows += " again"
		} else if problem == "" && proposalOpen(p, s.now()) && version == p.Version {
			return
		}
	}
	if problem == "" && msg.shows == shows {
		return
	}
	creds, platform, err := s.deps.Bots.Credentials(ctx, m.connectionID)
	if err != nil {
		log.Warn().Err(err).Str("connection_id", m.connectionID).Msg("A message about a change cannot be edited now")
		return
	}
	linkBase := s.deps.Bots.URL(ctx, m.connectionID, "")
	v := changeView{title: "This change", url: page(linkBase, actions.Path(id)), note: "It no longer waits for you. " + noLonger}
	rec := post{kind: kindProposal, refersTo: m.refersTo, state: stateDone}
	bare := false
	if !gone && !m.direct {
		q, err := s.inChannel(ctx, m, userID, id)
		if bare = err != nil; !bare {
			p = q
		} else if !errors.Is(err, actions.ErrNotFound) && !errors.Is(err, errNoAnswers) {
			log.Warn().Err(err).Str("connection_id", m.connectionID).Msg("What a channel may read of a change could not be told, so its message only says how it stands")
		}
	}
	switch {
	case gone:
	case bare:
		v.note, rec = bareOutcome(p, s.now()), proposalRecord(p, userID, s.now())
	default:
		v = s.proposalView(ctx, p, viewer{userID: userID, provider: platform.Provider(), connectionID: m.connectionID, linkBase: linkBase, direct: m.direct, askedHere: m.inThread})
		rec = proposalRecord(p, userID, s.now())
	}
	if !strings.Contains(v.note, problem) {
		v.note = join(problem, v.note)
	}
	if err := s.store.spend(ctx, m.connectionID, id, userID, s.now()); err != nil {
		log.Warn().Err(err).Msg("The buttons of a change in chat could not be taken back")
	}
	out := s.withButtons(ctx, platform.Limits(), linkBase, v)
	err = chatops.Clean(creds, chat.Retry(ctx, replyWait, func(ctx context.Context) error { return platform.Edit(ctx, creds, m.ref(), out) }))
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		log.Warn().Err(err).Str("connection_id", m.connectionID).Msg("A message about a change could not be edited")
		if _, limited := chat.RateLimited(err); limited {
			return
		}
	}
	msg.shows, open = shows, rec.state != stateDone
	if err := s.store.posted(context.WithoutCancel(ctx), m.connectionID, m.ref(), "", rec, s.now()); err != nil {
		log.Warn().Err(err).Msg("Recording the message of a change in chat failed")
	}
}
