package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// A change through Marmot's API can be approved from a chat platform, by the person who asked for it, in a direct message. Whatever is missing or cannot be told sends them to Marmot instead.

// SetChatApprovals gives the assistant the instance's own setting for approving from chat. Until it is given, and whenever it fails, nothing is approved there.
func (s *Service) SetChatApprovals(on func(ctx context.Context) (bool, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chatApprovals = on
}

// inChat reports whether the caller asks from a chat platform, by where they say they are or by what they authenticated with.
func (c Caller) inChat() bool {
	return c.Credential.Type == auth.CredentialChat || (c.Via.Surface != "" && c.Via.Surface != SurfaceWeb)
}

// decideInMarmot refuses a decision from chat and says why. What ExtraTools hold is theirs to allow.
func decideInMarmot(why string) error {
	return &Refusal{Status: http.StatusForbidden, Code: "decide_in_marmot", Message: "Open this change in Marmot to decide it: " + why}
}

// mayDecideFromChat is asked of every decision c makes in chat. An approval takes a direct message that showed the whole change. Any decision carries the turn on, so one by someone who is not held to an audience is refused for a conversation held in a channel: what the turn reads stays in the conversation, which the channel's next answer is written from.
func (s *Service) mayDecideFromChat(ctx context.Context, c Caller, a *Action, d Decision) error {
	if d.Approve {
		by := c
		if d.By != nil {
			by = *d.By
			if by.UserID != c.UserID || !auth.IsNarrowed(c.Principal) || a.Ref != "" {
				return decideInMarmot("Marmot could not tell who is asking")
			}
		}
		if err := mayApproveFromChat(by, d); err != nil {
			return err
		}
	}
	if auth.IsNarrowed(c.Principal) {
		return nil
	}
	shared, err := s.store.inChannel(ctx, a.ConversationID)
	if err != nil {
		return err
	}
	if shared {
		return decideInMarmot("it was asked for in a channel")
	}
	return nil
}

func mayApproveFromChat(c Caller, d Decision) error {
	switch {
	case !c.Via.Direct || c.Via.AudienceTeamID != "" || c.Principal == nil || auth.IsNarrowed(c.Principal):
		return decideInMarmot("changes are only approved in a direct message")
	case c.Credential.Type != auth.CredentialChat || c.Via.Surface == "" || c.Via.Surface == SurfaceWeb || c.Principal.Type() != auth.PrincipalTypeUser || c.Principal.ID() != c.UserID:
		return decideInMarmot("Marmot could not tell who is asking")
	case !d.ShownInFull:
		return decideInMarmot("it was not shown in full")
	}
	return nil
}

// mayMakeFromChat is what approving a change through Marmot's own API takes besides. Their permissions are the route's to check when the change is made, with their own chat token.
func (s *Service) mayMakeFromChat(ctx context.Context, a *Action) error {
	byName, _, err := Operations()
	if err != nil {
		return err
	}
	// A removal asks for a recent sign-in, which nobody in chat has.
	if op := byName[a.Operation]; op == nil || op.Effect != EffectChange || a.Destructive {
		return decideInMarmot("it needs a recent sign-in")
	}
	s.mu.RLock()
	allowed := s.chatApprovals
	s.mu.RUnlock()
	if allowed == nil {
		return decideInMarmot("approving from chat is switched off")
	}
	on, err := allowed(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Could not tell whether changes may be approved from chat, so this one was not")
		return decideInMarmot("Marmot could not check whether approving from chat is allowed")
	}
	if !on {
		return decideInMarmot("approving from chat is switched off")
	}
	return nil
}

// madeApart is what the model of a channel's conversation hears of a change made with more than the channel may read: how it ended, and nothing of what came back.
func madeApart(a *Action) string {
	if a.Status == ActionDone {
		return "The person approved this change in a direct message, and it was made. To link to it or go on with it, look it up."
	}
	return "The person approved this change in a direct message, but it could not be made. They can see why in Marmot."
}

// inChannel reports whether a conversation is held in a channel others read.
func (s *store) inChannel(ctx context.Context, conversationID string) (bool, error) {
	var in bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM chat_threads WHERE conversation_id::text = $1 AND audience_team_id IS NOT NULL)`, conversationID).Scan(&in); err != nil {
		return false, fmt.Errorf("reading where a conversation is held: %w", err)
	}
	return in, nil
}

func (s *store) threadReadUntil(ctx context.Context, userID, conversationID string) (string, error) {
	var until string
	err := s.db.QueryRow(ctx, `
		SELECT m.body->'thread'->>'until' FROM assistant_messages m JOIN assistant_conversations c ON c.id = m.conversation_id
		WHERE c.id::text = $1 AND c.user_id::text = $2 AND m.role = 'user' AND m.body->'thread'->>'until' <> '' ORDER BY m.id DESC LIMIT 1`, conversationID, userID).Scan(&until)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading how far a chat thread was read: %w", err)
	}
	return until, nil
}

// RunsHeld is what each of these runs of agents held, by its id. One that Marmot has no record of held something unknown.
func (s *Service) RunsHeld(ctx context.Context, ids []string) (map[string]sensitivity.Held, error) {
	out := map[string]sensitivity.Held{}
	for _, id := range ids {
		held, err := s.store.heldByRuns(ctx, []string{id})
		if err != nil {
			return nil, err
		}
		out[id] = held
	}
	return out, nil
}

// forgetThread marks the thread that came with a message as not read.
func (s *store) forgetThread(ctx context.Context, messageID int64) error {
	if _, err := s.db.Exec(ctx, `UPDATE assistant_messages SET body = body #- '{thread,until}' WHERE id = $1`, messageID); err != nil {
		return fmt.Errorf("marking a chat thread as not read: %w", err)
	}
	return nil
}
