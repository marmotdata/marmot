package assistant

import (
	"context"
	"fmt"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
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

// mayMakeFromChat checks everything that lets c, who asked for a and is in chat, approve it there. Their permissions are the route's to check when the change is made, with their own chat token.
func (s *Service) mayMakeFromChat(ctx context.Context, c Caller, a *Action, d Decision) error {
	switch {
	case !c.Via.Direct || c.Via.AudienceTeamID != "" || c.Principal == nil || auth.IsNarrowed(c.Principal):
		return decideInMarmot("changes are only approved in a direct message")
	case c.Credential.Type != auth.CredentialChat || c.Via.Surface == "" || c.Via.Surface == SurfaceWeb || c.Principal.Type() != auth.PrincipalTypeUser || c.Principal.ID() != c.UserID:
		return decideInMarmot("Marmot could not tell who is asking")
	case !d.ShownInFull:
		return decideInMarmot("it was not shown in full")
	}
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
	// The turn carries on with all the person may read, and what it reads stays in the conversation, which a channel's next answer is written from.
	shared, err := s.store.inChannel(ctx, a.ConversationID)
	if err != nil {
		return err
	}
	if shared {
		return decideInMarmot("it was asked for in a channel")
	}
	return nil
}

// inChannel reports whether a conversation is held in a channel others read.
func (s *store) inChannel(ctx context.Context, conversationID string) (bool, error) {
	var in bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM chat_threads WHERE conversation_id::text = $1 AND audience_team_id IS NOT NULL)`, conversationID).Scan(&in); err != nil {
		return false, fmt.Errorf("reading where a conversation is held: %w", err)
	}
	return in, nil
}
