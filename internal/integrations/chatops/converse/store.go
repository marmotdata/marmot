package converse

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	// lockFor is how long a turn holds its thread without saying it is still there, and lockExtend how often it does.
	lockFor    = 90 * time.Second
	lockExtend = 30 * time.Second
)

// Kinds of the bot's own messages.
const (
	kindAnswer = "answer"
	kindReport = "report"
)

type store struct{ db *pgxpool.Pool }

type threadKey struct{ connectionID, channelID, key, userID string }

// thread is a conversation in chat that a turn holds.
type thread struct {
	id             string
	conversationID string
	// lock is this turn's hold on it.
	lock string
}

// errThreadBusy means that another turn holds the thread.
var errThreadBusy = errors.New("the thread has a turn under way")

// open finds or makes a thread and holds it for a turn. Its conversation is left behind, and the turn begins another, when what was read in it was for an audience this one does not cover, when it was carried on outside the channel, where more may be read, or, where stale is set, when nobody wrote for a long time.
func (s *store) open(ctx context.Context, k threadKey, who audience, now time.Time, stale bool) (*thread, error) {
	t := &thread{lock: rand.Text()}
	permissions := who.permissions
	if permissions == nil {
		permissions = []string{}
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO chat_threads (connection_id, channel_id, thread_key, user_id, audience_team_id, audience_permissions, last_message_at)
			VALUES ($1, $2, $3, $4, NULLIF($5, '')::uuid, $6, $7) ON CONFLICT DO NOTHING`, k.connectionID, k.channelID, k.key, k.userID, who.teamID, permissions, now); err != nil {
			return err
		}
		var (
			team   string
			was    []string
			last   time.Time
			locked *time.Time
			moved  bool
		)
		if err := tx.QueryRow(ctx, `
			SELECT t.id::text, COALESCE(t.conversation_id::text, ''), COALESCE(t.audience_team_id::text, ''), t.audience_permissions, t.last_message_at, t.locked_until,
				COALESCE((SELECT c.updated_at > t.last_message_at OR c.busy_until > $5 FROM assistant_conversations c WHERE c.id = t.conversation_id), FALSE)
			FROM chat_threads t WHERE t.connection_id = $1 AND t.channel_id = $2 AND t.thread_key = $3 AND t.user_id = $4 FOR UPDATE OF t`,
			k.connectionID, k.channelID, k.key, k.userID, now).Scan(&t.id, &t.conversationID, &team, &was, &last, &locked, &moved); err != nil {
			return err
		}
		if locked != nil && locked.After(now) {
			return errThreadBusy
		}
		if !who.covers(team, was) || who.teamID != "" && moved || stale && now.Sub(last) > openFor {
			t.conversationID = ""
		}
		_, err := tx.Exec(ctx, `
			UPDATE chat_threads SET conversation_id = NULLIF($2, '')::uuid, audience_team_id = NULLIF($3, '')::uuid, audience_permissions = $4, locked_until = $5, lock_token = $6, last_message_at = $7
			WHERE id = $1`, t.id, t.conversationID, who.teamID, permissions, now.Add(lockFor), t.lock, now)
		return err
	})
	if errors.Is(err, errThreadBusy) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("opening a chat thread: %w", err)
	}
	return t, nil
}

// errLockLost means that the turn no longer holds its thread.
var errLockLost = errors.New("the thread is held by another turn")

func (s *store) held(ctx context.Context, t *thread, set string, args ...any) error {
	tag, err := s.db.Exec(ctx, `UPDATE chat_threads SET `+set+` WHERE id = $1 AND lock_token = $2`, append([]any{t.id, t.lock}, args...)...)
	if err != nil {
		return fmt.Errorf("updating a chat thread: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errLockLost
	}
	return nil
}

func (s *store) extend(ctx context.Context, t *thread, now time.Time) error {
	return s.held(ctx, t, `locked_until = $3`, now.Add(lockFor))
}

// began records the conversation a turn started.
func (s *store) began(ctx context.Context, t *thread, conversationID string) error {
	return s.held(ctx, t, `conversation_id = $3::uuid`, conversationID)
}

// release lets go of a thread. ended is when its turn was over, so that whatever is saved in the conversation later was not from here.
func (s *store) release(ctx context.Context, t *thread, ended time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.held(ctx, t, `locked_until = NULL, lock_token = NULL, last_message_at = $3`, ended)
	if err != nil && !errors.Is(err, errLockLost) {
		log.Warn().Err(err).Msg("Letting go of a chat thread failed, so it stays busy for a moment")
	}
}

// forget has a thread's next message start another conversation.
func (s *store) forget(ctx context.Context, k threadKey) error {
	if _, err := s.db.Exec(ctx, `UPDATE chat_threads SET conversation_id = NULL WHERE connection_id = $1 AND channel_id = $2 AND thread_key = $3 AND user_id = $4`, k.connectionID, k.channelID, k.key, k.userID); err != nil {
		return fmt.Errorf("leaving a conversation in chat: %w", err)
	}
	return nil
}

// post is one of the bot's own messages.
type post struct {
	connectionID, channelID, messageID string
	kind, refersTo                     string
	threadKey                          string
}

func (p post) ref() chat.Ref { return chat.Ref{ChannelID: p.channelID, MessageID: p.messageID} }

// post returns one of the bot's messages, or nil for a message that is not one or is long gone.
func (s *store) post(ctx context.Context, connectionID, channelID, messageID string) (*post, error) {
	p := &post{connectionID: connectionID, channelID: channelID, messageID: messageID}
	err := s.db.QueryRow(ctx, `
		SELECT p.kind, p.ref, COALESCE(t.thread_key, '') FROM chat_posts p LEFT JOIN chat_threads t ON t.id = p.thread_id
		WHERE p.connection_id = $1 AND p.channel_id = $2 AND p.message_id = $3`, connectionID, channelID, messageID).Scan(&p.kind, &p.refersTo, &p.threadKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading a chat message: %w", err)
	}
	return p, nil
}

// posted records a message of an answer that is being written.
func (s *store) posted(ctx context.Context, connectionID string, ref chat.Ref, t *thread, now time.Time) error {
	if _, err := s.db.Exec(ctx, `
		INSERT INTO chat_posts (connection_id, channel_id, message_id, thread_id, kind, state, created_at) VALUES ($1, $2, $3, $4, 'answer', 'streaming', $5) ON CONFLICT DO NOTHING`,
		connectionID, ref.ChannelID, ref.MessageID, t.id, now); err != nil {
		return fmt.Errorf("recording a chat message: %w", err)
	}
	return nil
}

func (s *store) removed(ctx context.Context, connectionID string, ref chat.Ref) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM chat_posts WHERE connection_id = $1 AND channel_id = $2 AND message_id = $3`, connectionID, ref.ChannelID, ref.MessageID); err != nil {
		return fmt.Errorf("forgetting a chat message: %w", err)
	}
	return nil
}

func (s *store) finished(ctx context.Context, connectionID string, refs []chat.Ref) error {
	for _, r := range refs {
		if _, err := s.db.Exec(ctx, `UPDATE chat_posts SET state = 'done' WHERE connection_id = $1 AND channel_id = $2 AND message_id = $3`, connectionID, r.ChannelID, r.MessageID); err != nil {
			return fmt.Errorf("recording a finished chat message: %w", err)
		}
	}
	return nil
}

// orphans are the messages of answers nothing writes any more.
func (s *store) orphans(ctx context.Context, now time.Time) ([]post, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.connection_id, p.channel_id, p.message_id FROM chat_posts p JOIN chat_threads t ON t.id = p.thread_id
		WHERE p.state = 'streaming' AND p.kind = 'answer' AND (t.locked_until IS NULL OR t.locked_until < $1) AND p.created_at < $1
		ORDER BY p.created_at LIMIT 100`, now)
	if err != nil {
		return nil, fmt.Errorf("reading unfinished chat messages: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (post, error) {
		var p post
		err := r.Scan(&p.connectionID, &p.channelID, &p.messageID)
		return p, err
	})
}
