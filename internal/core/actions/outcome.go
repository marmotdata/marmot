package actions

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// What is said of a change the same way everywhere, for the changes Marmot makes itself too.
const (
	WasUndone     = "It ran and was undone later."
	MayBeUndone   = "It ran and may have been undone later. Look at it in Marmot before you ask for it again."
	MayHaveRun    = "It may or may not have run. Look at it in Marmot before you ask for it again."
	NobodyDecided = "Nobody decided in time, so nothing changed."
)

// UndoUnknown reports whether an undo of p was sent and nobody can say whether it ran.
func (p *Proposal) UndoUnknown() bool { return p.undoUnknown }

// WhatBecame says in Marmot's words how p stands once it no longer waits: title in a few words, and text with who decided. Every place outside the console that tells of a change reads it from here, so two of them never say different things about the same one. Both are empty while p waits. Why it failed is left out, since that is the plugin's to say and in Error.
func WhatBecame(p *Proposal) (title, text string) {
	approved := "Approved."
	if len(p.Approvals) > 0 {
		names := make([]string, 0, len(p.Approvals))
		for _, a := range p.Approvals {
			names = append(names, a.Name)
		}
		approved = "Approved by " + listed(names) + "."
		if p.ApprovalRule == RuleStanding {
			approved = "Approved in advance by " + listed(names) + "."
		}
	} else if p.ApprovalRule == RuleNone || p.ApprovalRule == RuleEarlier {
		approved = "It needed no approval."
	}
	what := "A change"
	if p.UndoOf != "" {
		what = "An undo"
	}
	by := ""
	if p.DecidedByName != "" {
		by = " by " + p.DecidedByName
	}
	switch p.Status {
	case StatusExecuting:
		return what + " is running", approved + " It is running."
	case StatusSucceeded:
		if p.undoUnknown {
			return what + " may have been undone", approved + " " + MayBeUndone
		}
		return what + " was made", approved + " Done."
	case StatusUndone:
		return what + " was undone", approved + " " + WasUndone
	case StatusRejected:
		if p.Cancelled {
			return what + " was cancelled", "Cancelled" + by + ". Nothing changed."
		}
		return what + " was declined", "Declined" + by + ". Nothing changed."
	case StatusExpired:
		return what + " expired", NobodyDecided
	case StatusStale:
		return what + " is out of date", approved + " What it would change is no longer the same, so it did not run."
	case StatusRefused:
		return what + " was refused", "Marmot did not run it. Its page says why."
	case StatusFailed:
		if p.OutcomeUnknown {
			return what + " may have run", approved + " " + MayHaveRun
		}
		return what + " failed", approved + " It did not work."
	}
	return "", ""
}

func listed(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// NoticeAbout is the key under which a notification that asks about a change keeps the part of its message that stays true once the change is decided.
const NoticeAbout = "about"

// noticesFor is how long after it moved on the notifications about a change are still looked at. It covers a server that was down and a notification saved after the decision.
const noticesFor = 24 * time.Hour

// settleNotices has the notifications that ask about a change say what became of it, for one change or, with no id, for each that moved on lately. Someone who was asked has nothing left to do, so theirs is read; an owner who was only told keeps theirs as it is. sent is set right after the change was sent.
func (s *Service) settleNotices(ctx context.Context, id string, sent bool) error {
	rows, err := s.db.Query(ctx, `
		WITH moved AS MATERIALIZED (SELECT id::text AS id, status FROM task_action_proposals WHERE CASE WHEN $1 = '' THEN updated_at > $2 ELSE id::text = $1 END)
		SELECT DISTINCT m.id FROM notifications n JOIN moved m ON m.id = n.data->>'proposal_id'
		WHERE n.type = 'system' AND n.data ? 'about' AND ($1 <> '' OR n.data->>'status' <> m.status)`, id, s.now().UTC().Add(-noticesFor))
	if err != nil {
		return fmt.Errorf("reading which notifications ask about a change: %w", err)
	}
	var ids []string
	for rows.Next() {
		var one string
		if err := rows.Scan(&one); err != nil {
			rows.Close()
			return fmt.Errorf("reading which notifications ask about a change: %w", err)
		}
		ids = append(ids, one)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading which notifications ask about a change: %w", err)
	}
	for _, one := range ids {
		p, err := s.load(ctx, one)
		if err != nil {
			return err
		}
		title, text := WhatBecame(p)
		given := make([]string, 0, len(p.Approvals))
		for _, a := range p.Approvals {
			given = append(given, a.UserID)
		}
		if err := s.retell(ctx, p, title, text, given, sent); err != nil {
			return fmt.Errorf("saying in notifications what became of a change: %w", err)
		}
	}
	return nil
}

// youApproved is what a notification says to someone who approved a change that needs more than one of them.
const youApproved = " You approved it. It still needs someone else."

// retell rewrites the notifications that ask about p, once it is decided and, before that, for those who approved it, whose approval may lapse again. Of a change that was sent and did not work execute tells in a notification of its own, so nobody keeps an unread one of these besides.
func (s *Service) retell(ctx context.Context, p *Proposal, title, text string, given []string, sent bool) error {
	if title != "" {
		_, err := s.db.Exec(ctx, `
			UPDATE notifications SET data = jsonb_set(data, '{status}', to_jsonb($2::text)), title = $3, message = data->>'about' || ' ' || $4,
				read = read OR $5 OR data->>'kind' IS NOT DISTINCT FROM 'tool_action',
				read_at = CASE WHEN $5 OR data->>'kind' = 'tool_action' THEN COALESCE(read_at, NOW()) ELSE read_at END
			WHERE type = 'system' AND data ? 'about' AND data->>'proposal_id' = $1`,
			p.ID, p.Status, title, text, sent && p.Status != StatusSucceeded)
		return err
	}
	_, err := s.db.Exec(ctx, `
		UPDATE notifications SET data = jsonb_set(jsonb_set(data, '{status}', to_jsonb($2::text)), '{approved}', to_jsonb(user_id::text = ANY($3))),
			message = CASE WHEN user_id::text = ANY($3) THEN data->>'about' || $4 WHEN data->>'approved' = 'true' THEN data->>'about' || $5 ELSE message END,
			read = CASE WHEN user_id::text = ANY($3) THEN TRUE WHEN data->>'approved' = 'true' THEN FALSE ELSE read END,
			read_at = CASE WHEN user_id::text = ANY($3) THEN COALESCE(read_at, NOW()) WHEN data->>'approved' = 'true' THEN NULL ELSE read_at END
		WHERE type = 'system' AND data->>'kind' = 'tool_action' AND data ? 'about' AND data->>'proposal_id' = $1`,
		p.ID, p.Status, given, youApproved, decideInMarmot)
	return err
}

// settled is settleNotices for a change that was just decided. A failure is made good by the next sweep.
func (s *Service) settled(ctx context.Context, id string, sent bool) {
	if err := s.settleNotices(context.WithoutCancel(ctx), id, sent); err != nil {
		log.Warn().Err(err).Str("proposal_id", id).Msg("Saying in notifications what became of a change failed, and is tried again")
	}
}
