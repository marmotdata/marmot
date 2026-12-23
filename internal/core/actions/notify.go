package actions

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/safetext"
)

// announceWaiting tells the people a change waits on, apart from whoever asked when their own approval is all it needs: they are already looking at it.
func (s *Service) announceWaiting(ctx context.Context, id string) {
	if s.deps.Announcer == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	ids, p, err := s.waitingOn(ctx, id)
	if err != nil {
		log.Warn().Err(err).Str("proposal_id", id).Msg("Working out who to tell about a waiting change failed")
		return
	}
	// One planned again is asked about afresh, and what was said of it before is no longer so
	if _, err := s.db.Exec(ctx, `DELETE FROM notifications WHERE type = 'system' AND data ? 'about' AND data->>'proposal_id' = $1`, id); err != nil {
		log.Warn().Err(err).Str("proposal_id", id).Msg("Taking back what was asked about a change before failed")
	}
	if len(ids) > 0 {
		s.deps.Announcer.Waiting(ctx, p, ids)
	}
}

func (s *Service) waitingOn(ctx context.Context, id string) ([]string, *Proposal, error) {
	p, err := s.load(ctx, id)
	if err != nil || !isOpen(p.Status) {
		return nil, p, err
	}
	sa, err := s.lookup(ctx, p.Source, p.Action)
	if err != nil {
		return nil, p, err
	}
	voters, err := s.electorate(ctx, s.db, p)
	if err != nil {
		return nil, p, err
	}
	var ids []string
	for _, m := range active(voters.all) {
		if decider(p, m, p.ApprovalRule, sa.policy) != nil {
			continue
		}
		if by := p.AskedBy(); p.ApprovalsRequired <= 1 && p.OriginKind() != OriginTaskRun && by.Type == ApproverUser && by.ID == m.ID {
			return nil, p, nil
		}
		ids = append(ids, m.ID)
		// Someone may approve and still lack what opening a change takes. They are told no more of it than its tool and target.
		s.markUnopenable(ctx, p, m.ID)
	}
	return ids, p, nil
}

func (s *Service) markUnopenable(ctx context.Context, p *Proposal, userID string) {
	if opens, err := s.deps.People.Holds(ctx, s.db, ApproverUser, userID, "tool", "use"); err != nil || !opens {
		p.unopenable = append(p.unopenable, userID)
	}
}

// Path is a change's page in Marmot, where it is approved.
func Path(id string) string { return "/actions/" + id }

// Notifier is the part of notification.Service the announcer uses.
type Notifier interface {
	Create(ctx context.Context, input notification.CreateNotificationInput) error
}

// NewAnnouncer tells people about changes in Marmot's own notifications.
func NewAnnouncer(n Notifier) Announcer { return inApp{n} }

type inApp struct{ n Notifier }

func (a inApp) Waiting(ctx context.Context, p *Proposal, userIDs []string) {
	told, blind := []string{}, []string{}
	for _, id := range userIDs {
		if slices.Contains(p.unopenable, id) {
			blind = append(blind, id)
		} else {
			told = append(told, id)
		}
	}
	a.ask(ctx, p, told, noticeSentence(p))
	a.ask(ctx, p, blind, ApprovalSentence(p))
}

func (a inApp) ask(ctx context.Context, p *Proposal, userIDs []string, message string) {
	a.send(ctx, p, userIDs, "Approval needed", message, strings.TrimSuffix(message, toDecide(p))+".")
}

func (a inApp) Ended(ctx context.Context, p *Proposal) {
	ids := []string{}
	if by := p.AskedBy(); by.Type == ApproverUser {
		ids = append(ids, by.ID)
	}
	what := phrase(p)
	message := strings.ToUpper(what[:1]) + what[1:] + " on " + p.Source + ": " + p.Error
	if said, ok := said(p); ok && len(ids) > 0 && !slices.Contains(p.unopenable, ids[0]) {
		message = said + ". " + p.Error
	}
	a.send(ctx, p, ids, "A change did not run as planned", message, "")
}

func (a inApp) send(ctx context.Context, p *Proposal, userIDs []string, title, message, about string) {
	if len(userIDs) == 0 {
		return
	}
	data := map[string]any{"kind": "tool_action", "proposal_id": p.ID, "status": p.Status, "link": Path(p.ID)}
	if about != "" {
		data[NoticeAbout] = safetext.Truncate(about, 1000)
	}
	to := make([]notification.Recipient, 0, len(userIDs))
	for _, id := range userIDs {
		to = append(to, notification.Recipient{Type: notification.RecipientTypeUser, ID: id})
	}
	if err := a.n.Create(ctx, notification.CreateNotificationInput{
		Recipients: to, Type: notification.TypeSystem, Title: title, Message: safetext.Truncate(message, 1000),
		Data: data,
	}); err != nil {
		log.Warn().Err(err).Str("proposal_id", p.ID).Msg("Telling people about a change failed")
	}
}

// phrase is the tool and its target as they read inside a sentence. The tool's name is never empty: the plugin SDK requires one.
func phrase(p *Proposal) string {
	what := strings.ReplaceAll(p.Action, "_", " ")
	if p.Target != "" {
		what += " (" + p.Target + ")"
	}
	return what
}

// maxNoticeSummary is the longest summary a notice carries, in characters. A longer one is left to the change's page, since cutting it could drop the part that matters.
const maxNoticeSummary = 160

// noticeSentence says what p would do and who asked, for someone who may open it, starting with the part that is read where a list shows one line. The words are the plugin's, so they stand in quotes and cannot pass for Marmot's own. Without any, or with some that are too long, hold what a reader would not see or could look like the end of the quote, it is ApprovalSentence.
func noticeSentence(p *Proposal) string {
	if out, ok := WaitingSentence(p); ok {
		return out + toDecide(p)
	}
	return ApprovalSentence(p)
}

// said is the plan's sentence in quotes, with where it would act, and false when it is not fit to stand among Marmot's own words.
func said(p *Proposal) (string, bool) {
	said := cleanLine(p.Summary, 1000)
	if said == "" || said != p.Summary || utf8.RuneCountInString(said) > maxNoticeSummary || hidden(said) || breaksOut(said) {
		return "", false
	}
	out := `"` + strings.ReplaceAll(said, `"`, "'") + `"`
	if p.Target != "" && !strings.Contains(said, p.Target) {
		out += " (" + p.Target + ")"
	}
	return out + " on " + p.Source, true
}

// AskedSentence says what p would do in the plan's own words and who asked, with no full stop, for someone who may open it. It is false where those words are not fit to be quoted, and then the tool is named instead.
func AskedSentence(p *Proposal) (string, bool) { return asked(p, "") }

// WaitingSentence is AskedSentence with the risk before who asked, for a change that waits for someone to weigh it.
func WaitingSentence(p *Proposal) (string, bool) { return asked(p, ". "+worstOf(p)) }

// worstOf is what is worst about p in the console's words. A change that goes round what manages its target takes the rules of the highest risk, which what it does need not be.
func worstOf(p *Proposal) string {
	if p.Path == PathBreakGlass && mends(p.Reversibility) {
		return "Goes round what manages it"
	}
	return riskWords(p.Risk)
}

// riskWords are the console's words for a risk.
func riskWords(risk int) string {
	switch pluginsdk.RiskTier(risk) {
	case pluginsdk.RiskRead:
		return "Only looks"
	case pluginsdk.RiskBounded:
		return "Small change"
	case pluginsdk.RiskCostly:
		return "Can cost money or interrupt work"
	}
	return "Can destroy data"
}

func asked(p *Proposal, risk string) (string, bool) {
	out, ok := said(p)
	if !ok {
		return "", false
	}
	who, undo := askers(p)
	if undo != "" {
		out += ", " + undo
	}
	return out + risk + ". Asked for by " + who, true
}

// AskedNote says who asked for p and why it needs approval, for where the plan's sentence stands right above it. Without one it names the tool.
func AskedNote(p *Proposal) string {
	if strings.TrimSpace(p.Summary) == "" {
		return strings.TrimSuffix(ApprovalSentence(p), decideInMarmot)
	}
	who, undo := askers(p)
	if undo != "" {
		who += ", " + undo
	}
	return "Asked for by " + who + strings.TrimSuffix(toDecide(p), decideInMarmot)
}

// askers says who asked for p and, for an undo, what it undoes.
func askers(p *Proposal) (who, undo string) {
	if who = p.AskedBy().Name; who == "" {
		who = "someone"
	}
	switch {
	case p.UndoOf != "" && p.TaskName != "":
		undo = fmt.Sprintf("to undo a change agent %q made", p.TaskName)
	case p.UndoOf != "":
		undo = "to undo an earlier change"
	case p.TaskName != "":
		who = fmt.Sprintf("agent %q", p.TaskName)
		if p.RunAs.Name != "" {
			who += " as " + p.RunAs.Name
		}
	}
	return who, undo
}

// breaksOut reports text that inside double quotes could look as if they had ended and Marmot spoke again: a quotation mark other than a plain one or an apostrophe, two in a row, or more than one sentence.
func breaksOut(s string) bool {
	rs := []rune(s)
	for i, r := range rs {
		next := ' '
		if i+1 < len(rs) {
			next = rs[i+1]
		}
		switch {
		case r == '"' || r == '\'' || r == '’':
			if next == '"' || next == '\'' || next == '’' {
				return true
			}
		case unicode.Is(unicode.Quotation_Mark, r) || strings.ContainsRune("`´ʹʺʼˈ˝′″‴‵‶", r):
			return true
		case strings.ContainsRune(".!?…", r) && i+1 < len(rs) && unicode.IsSpace(next), strings.ContainsRune("。．！？", r) && i+1 < len(rs):
			return true
		}
	}
	return false
}

const decideInMarmot = " Approve or decline it in Marmot."

func toDecide(p *Proposal) string {
	out := "."
	if p.ApprovalReason != "" {
		out += " It needs approval because: " + strings.TrimSuffix(p.ApprovalReason, ".") + "."
	}
	return out + decideInMarmot
}

// ApprovalSentence says in plain words what waits for approval, naming an agent as well as whom it runs as, and for an undo the person who asked for it. It uses the plan and never the model's reason. It is for where the plan's own words cannot be shown.
func ApprovalSentence(p *Proposal) string {
	who := p.AskedBy().Name
	if who == "" {
		who = "Someone"
	}
	out := who + " wants to run " + phrase(p) + " on " + p.Source
	switch {
	case p.UndoOf != "" && p.TaskName != "":
		out = fmt.Sprintf("%s asked to undo a change agent %q made: %s on %s", who, p.TaskName, phrase(p), p.Source)
	case p.UndoOf != "":
		out = who + " asked to undo a change: " + phrase(p) + " on " + p.Source
	case p.TaskName != "":
		out = fmt.Sprintf("Agent %q wants to run %s on %s", p.TaskName, phrase(p), p.Source)
		if p.RunAs.Name != "" {
			out += " as " + p.RunAs.Name
		}
	}
	return out + toDecide(p)
}
