package converse

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assistant"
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
	// kindProposal is a change that waits, or did, in a conversation or a direct message of its own.
	kindProposal = "proposal"
)

// States of a message: one still to be edited, and one that reads as it should.
const (
	stateOpen = "streaming"
	stateDone = "done"
)

// proposalPage is how many messages about changes are read at once.
const proposalPage = 500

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
	kind, refersTo, state              string
	threadKey, conversationID          string
	// inThread is set for a message in a conversation, and direct for one only its reader sees.
	inThread, direct bool
	createdAt        time.Time
	// dead is set for a message whose buttons were all pressed without anything coming of it, since the server stopped in between.
	dead bool
}

func (p post) ref() chat.Ref { return chat.Ref{ChannelID: p.channelID, MessageID: p.messageID} }

// post returns one of the bot's messages, or nil for a message that is not one or is long gone.
func (s *store) post(ctx context.Context, connectionID, channelID, messageID string) (*post, error) {
	p := &post{connectionID: connectionID, channelID: channelID, messageID: messageID}
	err := s.db.QueryRow(ctx, `
		SELECT p.kind, p.ref, COALESCE(t.thread_key, ''), COALESCE(t.conversation_id::text, ''), t.id IS NOT NULL, t.audience_team_id IS NULL FROM chat_posts p LEFT JOIN chat_threads t ON t.id = p.thread_id
		WHERE p.connection_id = $1 AND p.channel_id = $2 AND p.message_id = $3`, connectionID, channelID, messageID).Scan(&p.kind, &p.refersTo, &p.threadKey, &p.conversationID, &p.inThread, &p.direct)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading a chat message: %w", err)
	}
	return p, nil
}

// reports returns which of these messages are reports of agents.
func (s *store) reports(ctx context.Context, connectionID, channelID string, messageIDs []string) (map[string]string, error) {
	rows, err := s.db.Query(ctx, `SELECT message_id, ref FROM chat_posts WHERE connection_id = $1 AND channel_id = $2 AND message_id = ANY($3) AND kind = $4`, connectionID, channelID, messageIDs, kindReport)
	if err != nil {
		return nil, fmt.Errorf("reading what chat messages are: %w", err)
	}
	out := map[string]string{}
	var message, run string
	if _, err := pgx.ForEachRow(rows, []any{&message, &run}, func() error {
		out[message] = run
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading what chat messages are: %w", err)
	}
	return out, nil
}

// posted records a message of an answer that is being written, or with rec a change's.
func (s *store) posted(ctx context.Context, connectionID string, ref chat.Ref, threadID string, rec post, now time.Time) error {
	if _, err := s.db.Exec(ctx, `
		INSERT INTO chat_posts (connection_id, channel_id, message_id, thread_id, kind, ref, state, created_at) VALUES ($1, $2, $3, NULLIF($4, '')::uuid, $5, $6, $7, $8)
		ON CONFLICT (connection_id, channel_id, message_id) DO UPDATE SET kind = EXCLUDED.kind, ref = EXCLUDED.ref, state = EXCLUDED.state`,
		connectionID, ref.ChannelID, ref.MessageID, threadID, rec.kind, rec.refersTo, rec.state, now); err != nil {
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
		if _, err := s.db.Exec(ctx, `UPDATE chat_posts SET state = 'done' WHERE connection_id = $1 AND channel_id = $2 AND message_id = $3 AND kind = 'answer'`, connectionID, r.ChannelID, r.MessageID); err != nil {
			return fmt.Errorf("recording a finished chat message: %w", err)
		}
	}
	return nil
}

// orphans are the messages of answers nothing writes any more.
func (s *store) orphans(ctx context.Context, now time.Time) ([]post, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.connection_id, p.channel_id, p.message_id FROM chat_posts p JOIN chat_threads t ON t.id = p.thread_id
		WHERE p.state = 'streaming' AND p.kind = 'answer' AND p.ref = '' AND (t.locked_until IS NULL OR t.locked_until < $1) AND p.created_at < $1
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

// hold is open for a button on a card: it holds the thread only while it still has the card's conversation and nobody but its audience has read into it since.
func (s *store) hold(ctx context.Context, id, conversationID, userID string, who audience, now time.Time) (*thread, error) {
	t := &thread{id: id, conversationID: conversationID, lock: rand.Text()}
	permissions := who.permissions
	if permissions == nil {
		permissions = []string{}
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var (
			team   string
			was    []string
			locked *time.Time
			moved  bool
		)
		err := tx.QueryRow(ctx, `
			SELECT COALESCE(t.audience_team_id::text, ''), t.audience_permissions, t.locked_until, c.updated_at > t.last_message_at OR COALESCE(c.busy_until > $4, FALSE)
			FROM chat_threads t JOIN assistant_conversations c ON c.id = t.conversation_id
			WHERE t.id::text = $1 AND t.conversation_id::text = $2 AND t.user_id::text = $3 FOR UPDATE OF t`, id, conversationID, userID, now).Scan(&team, &was, &locked, &moved)
		if errors.Is(err, pgx.ErrNoRows) {
			return errThreadGone
		}
		if err != nil {
			return err
		}
		if locked != nil && locked.After(now) {
			return errThreadBusy
		}
		if !who.covers(team, was) || who.teamID != "" && moved {
			return errThreadGone
		}
		_, err = tx.Exec(ctx, `UPDATE chat_threads SET audience_permissions = $2, locked_until = $3, lock_token = $4 WHERE id = $1`, id, permissions, now.Add(lockFor), t.lock)
		return err
	})
	if errors.Is(err, errThreadBusy) || errors.Is(err, errThreadGone) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("holding a chat thread: %w", err)
	}
	return t, nil
}

// errThreadGone means that a card's conversation is no longer the one its thread has.
var errThreadGone = errors.New("the thread has another conversation now")

// button is what a button in a message means.
type button struct {
	id, connectionID, kind, ref, version, userID string
	expiresAt                                    time.Time
	used                                         bool
}

func newButton(connectionID, kind, ref, version, userID string, expiresAt time.Time) *button {
	return &button{id: rand.Text(), connectionID: connectionID, kind: kind, ref: ref, version: version, userID: userID, expiresAt: expiresAt}
}

func (s *store) keep(ctx context.Context, buttons []*button) error {
	for _, b := range buttons {
		if _, err := s.db.Exec(ctx, `INSERT INTO chat_buttons (id, connection_id, kind, ref, version, user_id, expires_at) VALUES ($1, $2, $3, $4, $5, $6::uuid, $7)`,
			b.id, b.connectionID, b.kind, b.ref, b.version, b.userID, b.expiresAt); err != nil {
			return fmt.Errorf("keeping a chat button: %w", err)
		}
	}
	return nil
}

// button returns what a button means, or nil for one there is no record of.
func (s *store) button(ctx context.Context, connectionID, id string) (*button, error) {
	b := &button{id: id, connectionID: connectionID}
	err := s.db.QueryRow(ctx, `SELECT kind, ref, version, COALESCE(user_id::text, ''), expires_at, used_at IS NOT NULL FROM chat_buttons WHERE id = $1 AND connection_id = $2`, id, connectionID).
		Scan(&b.kind, &b.ref, &b.version, &b.userID, &b.expiresAt, &b.used)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading a chat button: %w", err)
	}
	return b, nil
}

// use spends a button and every other its person was given for the same thing, and reports whether it was still there to spend.
func (s *store) use(ctx context.Context, b *button, now time.Time) (bool, error) {
	rows, err := s.db.Query(ctx, `
		WITH same AS (SELECT id FROM chat_buttons WHERE connection_id = $2 AND ref = $3 AND user_id::text = $4 AND used_at IS NULL ORDER BY id FOR UPDATE)
		UPDATE chat_buttons SET used_at = $5 WHERE id IN (SELECT id FROM same) AND used_at IS NULL RETURNING id = $1`, b.id, b.connectionID, b.ref, b.userID, now)
	if err != nil {
		return false, fmt.Errorf("spending a chat button: %w", err)
	}
	mine, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		return false, fmt.Errorf("spending a chat button: %w", err)
	}
	return slices.Contains(mine, true), nil
}

// changePosts are the messages that show a change of one of a thread's conversations, newest first. refersTo is the start of what they were recorded with.
func (s *store) changePosts(ctx context.Context, t *thread, refersTo string) ([]post, error) {
	rows, err := s.db.Query(ctx, `
		SELECT connection_id, channel_id, message_id, kind, ref FROM chat_posts
		WHERE thread_id = $1 AND kind IN ('answer', 'proposal') AND ref <> '' AND starts_with(ref, $2) ORDER BY created_at DESC LIMIT 20`, t.id, refersTo)
	if err != nil {
		return nil, fmt.Errorf("reading the messages of a change: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (post, error) {
		var p post
		err := r.Scan(&p.connectionID, &p.channelID, &p.messageID, &p.kind, &p.refersTo)
		return p, err
	})
}

// home is the channel a thread is in, and whether others read it.
func (s *store) home(ctx context.Context, threadID string) (channelID string, shared bool, err error) {
	err = s.db.QueryRow(ctx, `SELECT channel_id, audience_team_id IS NOT NULL FROM chat_threads WHERE id::text = $1`, threadID).Scan(&channelID, &shared)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", false, fmt.Errorf("reading where a chat thread is: %w", err)
	}
	return channelID, shared, nil
}

// behind is a change that was decided or ran out while its messages still have buttons, or whose press never showed on them.
type behind struct {
	connectionID, channelID, userID string
	shared                          bool
	// ref is what the buttons were recorded with.
	ref string
	// waits is set while it can still be decided.
	waits bool
}

// behind are the changes of conversations, plugins' aside, that ended without a press, such as in Marmot, those whose button was spent by a press the server stopped in the middle of, since a press that shows on the message forgets its buttons, and those whose message still says that they run though nothing does. One whose thread is held is left to that turn.
func (s *store) behind(ctx context.Context, now time.Time) ([]behind, error) {
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT t.connection_id, t.channel_id, t.user_id::text, t.audience_team_id IS NOT NULL, b.ref, a.status = 'pending' AND a.expires_at > $1
		FROM chat_buttons b JOIN chat_threads t ON t.id::text = split_part(b.ref, ' ', 1) JOIN assistant_actions a ON a.id::text = split_part(b.ref, ' ', 3)
		WHERE b.kind IN ('change_approve', 'change_stop') AND a.status NOT IN ('waiting', 'running')
			AND (a.status <> 'pending' OR a.expires_at <= $1 OR NOT EXISTS (SELECT 1 FROM chat_buttons o WHERE o.ref = b.ref AND o.used_at IS NULL))
			AND (t.locked_until IS NULL OR t.locked_until < $1) AND EXISTS (SELECT 1 FROM chat_posts p WHERE p.thread_id = t.id AND p.kind = 'answer' AND p.ref = a.id::text)
		UNION
		SELECT t.connection_id, t.channel_id, t.user_id::text, t.audience_team_id IS NOT NULL,
			COALESCE((SELECT b.ref FROM chat_buttons b WHERE starts_with(b.ref, k.ref) LIMIT 1), k.ref || t.thread_key), a.status = 'pending' AND a.expires_at > $1
		FROM chat_posts p JOIN chat_threads t ON t.id = p.thread_id JOIN assistant_actions a ON a.id::text = p.ref
			CROSS JOIN LATERAL (SELECT t.id || ' ' || a.conversation_id || ' ' || a.id || ' ' AS ref) k
		WHERE p.kind = 'answer' AND p.state = 'streaming' AND p.ref <> '' AND a.status NOT IN ('waiting', 'running') AND p.created_at > $1 - INTERVAL '7 days' AND (t.locked_until IS NULL OR t.locked_until < $1)
		LIMIT 100`, now)
	if err != nil {
		return nil, fmt.Errorf("reading the changes that ended elsewhere: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (behind, error) {
		var b behind
		err := r.Scan(&b.connectionID, &b.channelID, &b.userID, &b.shared, &b.ref, &b.waits)
		return b, err
	})
}

// left are the changes of a conversation a message in the thread still has buttons for.
func (s *store) left(ctx context.Context, t *thread, now time.Time) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT split_part(ref, ' ', 3) FROM chat_buttons WHERE starts_with(ref, $1) AND used_at IS NULL AND expires_at > $2 LIMIT 20`, t.id+" "+t.conversationID+" ", now)
	if err != nil {
		return nil, fmt.Errorf("reading the buttons left in a chat thread: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// drop forgets every button for a change of a conversation, once its message no longer has them.
func (s *store) drop(ctx context.Context, t *thread, actionID string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM chat_buttons WHERE starts_with(ref, $1)`, t.id+" "+t.conversationID+" "+actionID+" "); err != nil {
		return fmt.Errorf("forgetting the buttons of a change: %w", err)
	}
	return nil
}

// redrawing takes the buttons of a change back before its messages are edited. Until each says how it was left, it counts as unfinished, so that a stop anywhere in between is made good. Of a change that starts to run the buttons are kept as used, since nothing else tells of a press that was never acted on.
func (s *store) redrawing(ctx context.Context, t *thread, a *assistant.Action, now time.Time) error {
	if _, err := s.db.Exec(ctx, `UPDATE chat_posts SET state = 'streaming' WHERE thread_id = $1 AND kind = 'answer' AND ref = $2`, t.id, a.ID); err != nil {
		return fmt.Errorf("recording that the messages of a change are edited: %w", err)
	}
	if a.Status != assistant.ActionRunning {
		return s.drop(ctx, t, a.ID)
	}
	if _, err := s.db.Exec(ctx, `UPDATE chat_buttons SET used_at = COALESCE(used_at, $2) WHERE starts_with(ref, $1)`, t.id+" "+t.conversationID+" "+a.ID+" ", now); err != nil {
		return fmt.Errorf("spending the buttons of a change: %w", err)
	}
	return nil
}

// asked reports whether someone was sent a change in a direct message through a connection.
func (s *store) asked(ctx context.Context, connectionID, proposalID, userID string) (bool, error) {
	var there bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM chat_posts WHERE kind = 'proposal' AND thread_id IS NULL AND connection_id = $1 AND starts_with(ref, $2))`, connectionID, proposalID+" "+userID+" ").Scan(&there); err != nil {
		return false, fmt.Errorf("reading who was asked about a change: %w", err)
	}
	return there, nil
}

// askedNames are the people besides one who were sent a change in a direct message.
func (s *store) askedNames(ctx context.Context, proposalID, besides string) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT COALESCE(NULLIF(u.name, ''), u.username) FROM users u WHERE u.id::text <> $2 AND u.id::text IN (
			SELECT split_part(ref, ' ', 2) FROM chat_posts WHERE kind = 'proposal' AND thread_id IS NULL AND starts_with(ref, $1)) ORDER BY 1`, proposalID+" ", besides)
	if err != nil {
		return nil, fmt.Errorf("reading who was asked about a change: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// openProposals are the messages about changes that are still to be edited, or only those about one, a page at a time from the oldest. A notice in a channel is not among them: its reference has no space.
func (s *store) openProposals(ctx context.Context, proposalID string, after *post, now time.Time) ([]post, error) {
	if after == nil {
		after = &post{}
	}
	rows, err := s.db.Query(ctx, `
		SELECT p.connection_id, p.channel_id, p.message_id, p.kind, p.ref, COALESCE(t.conversation_id::text, ''), t.id IS NOT NULL, t.audience_team_id IS NULL, p.created_at,
			COALESCE((SELECT BOOL_AND(COALESCE(b.used_at < $7, FALSE)) FROM chat_buttons b
				WHERE b.connection_id = p.connection_id AND b.user_id::text = split_part(p.ref, ' ', 2) AND b.expires_at > $7 AND (b.ref = split_part(p.ref, ' ', 1)
					OR EXISTS (SELECT 1 FROM assistant_actions a WHERE a.conversation_id = t.conversation_id AND a.id::text = split_part(b.ref, ' ', 3) AND a.method = 'TOOL' AND a.path LIKE '%:' || split_part(p.ref, ' ', 1)))), FALSE)
		FROM chat_posts p LEFT JOIN chat_threads t ON t.id = p.thread_id
		WHERE p.kind = 'proposal' AND p.state = 'streaming' AND p.ref LIKE '% %' AND ($1::text = '' OR starts_with(p.ref, $1::text || ' '))
			AND (p.created_at, p.connection_id, p.channel_id, p.message_id) > ($2, $3, $4, $5) ORDER BY p.created_at, p.connection_id, p.channel_id, p.message_id LIMIT $6`,
		proposalID, after.createdAt, after.connectionID, after.channelID, after.messageID, proposalPage, now.Add(-decideWait))
	if err != nil {
		return nil, fmt.Errorf("reading the messages about changes: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (post, error) {
		var p post
		err := r.Scan(&p.connectionID, &p.channelID, &p.messageID, &p.kind, &p.refersTo, &p.conversationID, &p.inThread, &p.direct, &p.createdAt, &p.dead)
		return p, err
	})
}

// spend takes back the buttons someone has for deciding on a change at once.
func (s *store) spend(ctx context.Context, connectionID, proposalID, userID string, now time.Time) error {
	if _, err := s.db.Exec(ctx, `UPDATE chat_buttons SET used_at = $4 WHERE connection_id = $1 AND ref = $2 AND user_id::text = $3 AND used_at IS NULL`, connectionID, proposalID, userID, now); err != nil {
		return fmt.Errorf("spending the buttons of a change: %w", err)
	}
	return nil
}
