package actions

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// WhatBecame says in Marmot's words how p stands once it no longer waits: title in a few words, and text with who decided. Every place outside the console that tells of a change reads it from here, so two of them never say different things about the same one. Both are empty while p waits. Why it failed is left out, since that is the plugin's to say and in Error.
func WhatBecame(p *Proposal) (title, text string) {
	approved := "Approved."
	if len(p.Approvals) > 0 {
		names := make([]string, 0, len(p.Approvals))
		for _, a := range p.Approvals {
			names = append(names, a.Name)
		}
		approved = "Approved by " + listed(names) + "."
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
		return what + " was made", approved + " Done."
	case StatusUndone:
		return what + " was undone", approved + " It was done, and undone since."
	case StatusRejected:
		if p.Cancelled {
			return what + " was cancelled", "Cancelled" + by + ". Nothing changed."
		}
		return what + " was declined", "Declined" + by + ". Nothing changed."
	case StatusExpired:
		return what + " expired", "Nobody decided in time, so nothing changed."
	case StatusStale:
		return what + " is out of date", approved + " What it would change is no longer the same, so it did not run."
	case StatusRefused:
		return what + " was refused", "It did not run."
	case StatusFailed:
		if p.OutcomeUnknown {
			return what + " may have run", approved + " It may or may not have run. Look at it in Marmot before you ask for it again."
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

// settleNotices has the notifications that ask about a change say what became of it, for one change or, with no id, for each that moved on lately. Someone who was asked has nothing left to do, so theirs is read; an owner who was only told keeps theirs as it is.
func (s *Service) settleNotices(ctx context.Context, id string) error {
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
		// While it waits only those who approved are done with it
		if _, err := s.db.Exec(ctx, `
			UPDATE notifications SET data = jsonb_set(data, '{status}', to_jsonb($2::text)),
				title = CASE WHEN $3 = '' THEN title ELSE $3 END, message = CASE WHEN $3 = '' THEN message ELSE data->>'about' || ' ' || $4 END,
				read = read OR done, read_at = CASE WHEN done THEN COALESCE(read_at, NOW()) ELSE read_at END
			FROM (SELECT id AS notice, data->>'kind' IS NOT DISTINCT FROM 'tool_action' AND ($3 <> '' OR user_id::text = ANY($5)) AS done
				FROM notifications WHERE type = 'system' AND data ? 'about' AND data->>'proposal_id' = $1) asked
			WHERE id = asked.notice`, one, p.Status, title, text, given); err != nil {
			return fmt.Errorf("saying in notifications what became of a change: %w", err)
		}
	}
	return nil
}

// settled is settleNotices for changes that were just decided. A failure is made good by the next sweep.
func (s *Service) settled(ctx context.Context, ids ...string) {
	ctx = context.WithoutCancel(ctx)
	for _, id := range ids {
		if id == "" {
			continue
		}
		if err := s.settleNotices(ctx, id); err != nil {
			log.Warn().Err(err).Str("proposal_id", id).Msg("Saying in notifications what became of a change failed, and is tried again")
		}
	}
}
