package chatops

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// store keeps destinations, links, link codes and what was taken in, in Postgres.
type store struct {
	db      *pgxpool.Pool
	codeKey []byte
}

const destinationColumns = `id::text, team_id::text, provider, connection_id, channel_id, channel_name,
	events, task_ids::text[], include_results, answers, enabled, external, external_confirmed, last_sent_at, last_error, COALESCE(owner_id::text, ''),
	created_by, created_at, updated_at`

func scanDestination(row pgx.Row) (*Destination, error) {
	var d Destination
	if err := row.Scan(&d.ID, &d.TeamID, &d.Provider, &d.ConnectionID, &d.ChannelID, &d.ChannelName,
		&d.Events, &d.TaskIDs, &d.IncludeResults, &d.Answers, &d.Enabled, &d.External, &d.ExternalConfirmed, &d.LastSentAt, &d.LastError,
		&d.ownerID, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt); err != nil {
		return nil, err
	}
	if d.Events == nil {
		d.Events = []string{}
	}
	if d.TaskIDs == nil {
		d.TaskIDs = []string{}
	}
	return &d, nil
}

// notFound maps a missing row, or an id that is not a UUID, to ErrNotFound.
func notFound(err error) error {
	var pgErr *pgconn.PgError
	if errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &pgErr) && pgErr.Code == "22P02") {
		return ErrNotFound
	}
	return err
}

// uniqueViolation returns the constraint err broke, or an empty string for any other error.
func uniqueViolation(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return pgErr.ConstraintName
	}
	return ""
}

func savedDestination(d *Destination, err error) (*Destination, error) {
	switch uniqueViolation(err) {
	case "":
	case "chat_destinations_answers_key":
		return nil, ErrAnswersElsewhere
	default:
		return nil, ErrExists
	}
	if err != nil {
		return nil, fmt.Errorf("saving a chat channel: %w", notFound(err))
	}
	return d, nil
}

func (s *store) createDestination(ctx context.Context, d *Destination) (*Destination, error) {
	return savedDestination(scanDestination(s.db.QueryRow(ctx, `
		INSERT INTO chat_destinations (team_id, provider, connection_id, channel_id, channel_name, events, task_ids,
			include_results, answers, enabled, owner_id, created_by, external, external_confirmed)
		VALUES ($1, $2, $3, $4, $5, $6, $7::uuid[], $8, $9, $10, NULLIF($11, '')::uuid, $12, $13, $14)
		RETURNING `+destinationColumns,
		d.TeamID, d.Provider, d.ConnectionID, d.ChannelID, d.ChannelName, d.Events, d.TaskIDs,
		d.IncludeResults, d.Answers, d.Enabled, d.ownerID, d.CreatedBy, d.External, d.ExternalConfirmed)))
}

func (s *store) updateDestination(ctx context.Context, d *Destination) (*Destination, error) {
	return savedDestination(scanDestination(s.db.QueryRow(ctx, `
		UPDATE chat_destinations SET channel_id = $3, channel_name = $4, events = $5, task_ids = $6::uuid[],
			include_results = $7, answers = $8, enabled = $9, owner_id = NULLIF($10, '')::uuid, external = $11, external_confirmed = $12, last_error = NULL, updated_at = NOW()
		WHERE id = $1 AND team_id = $2
		RETURNING `+destinationColumns,
		d.ID, d.TeamID, d.ChannelID, d.ChannelName, d.Events, d.TaskIDs, d.IncludeResults, d.Answers, d.Enabled, d.ownerID, d.External, d.ExternalConfirmed)))
}

func (s *store) getDestination(ctx context.Context, teamID, id string) (*Destination, error) {
	d, err := scanDestination(s.db.QueryRow(ctx, `SELECT `+destinationColumns+` FROM chat_destinations WHERE id = $1 AND team_id = $2`, id, teamID))
	if err != nil {
		return nil, fmt.Errorf("reading a chat channel: %w", notFound(err))
	}
	return d, nil
}

func (s *store) answersIn(ctx context.Context, connectionID, channelID string) (*Destination, error) {
	d, err := scanDestination(s.db.QueryRow(ctx, `SELECT `+destinationColumns+` FROM chat_destinations WHERE connection_id = $1 AND channel_id = $2 AND answers AND enabled`, connectionID, channelID))
	if err != nil {
		return nil, fmt.Errorf("reading a chat channel: %w", notFound(err))
	}
	return d, nil
}

// noteExternal records whether a channel is shared with another company, for every team that uses it. One that no longer is has to be confirmed again when it is shared again.
func (s *store) noteExternal(ctx context.Context, connectionID, channelID string, external bool) error {
	if _, err := s.db.Exec(ctx, `UPDATE chat_destinations SET external = $3, external_confirmed = external_confirmed AND $3 WHERE connection_id = $1 AND channel_id = $2 AND external <> $3`, connectionID, channelID, external); err != nil {
		return fmt.Errorf("recording who reads a channel: %w", err)
	}
	return nil
}

// confirmed are those of a channel's settings that allow it to be used although another company reads it. ids limits them to some, and nil to those in use.
func (s *store) confirmed(ctx context.Context, connectionID, channelID string, ids []string) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT id::text FROM chat_destinations WHERE connection_id = $1 AND channel_id = $2 AND external_confirmed AND enabled AND ($3::text[] IS NULL OR id::text = ANY($3))`, connectionID, channelID, ids)
	if err != nil {
		return nil, fmt.Errorf("reading who allowed a shared channel: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *store) listDestinations(ctx context.Context, teamID string) ([]*Destination, error) {
	return s.destinations(ctx, `WHERE team_id = $1 ORDER BY provider, lower(channel_name), id LIMIT $2`, teamID, maxPerTeam)
}

func (s *store) allDestinations(ctx context.Context) ([]*Destination, error) {
	return s.destinations(ctx, `ORDER BY provider, connection_id, lower(channel_name), id LIMIT $1`, maxListed)
}

func (s *store) destinations(ctx context.Context, where string, args ...any) ([]*Destination, error) {
	rows, err := s.db.Query(ctx, `SELECT `+destinationColumns+` FROM chat_destinations `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("listing chat channels: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Destination, error) { return scanDestination(r) })
	if err != nil {
		return nil, fmt.Errorf("listing chat channels: %w", notFound(err))
	}
	return out, nil
}

func (s *store) countDestinations(ctx context.Context, teamID string) (int, error) {
	var n int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM chat_destinations WHERE team_id = $1`, teamID).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting chat channels: %w", notFound(err))
	}
	return n, nil
}

func (s *store) deleteDestination(ctx context.Context, teamID, id string) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM chat_destinations WHERE id = $1 AND team_id = $2`, id, teamID)
	if err != nil {
		return fmt.Errorf("removing a chat channel: %w", notFound(err))
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *store) recordDelivery(ctx context.Context, id string, at time.Time, deliveryErr error) error {
	var msg *string
	if deliveryErr != nil {
		text := shortError(deliveryErr)
		msg = &text
	}
	if _, err := s.db.Exec(ctx, `UPDATE chat_destinations SET last_sent_at = $2, last_error = $3 WHERE id = $1`, id, at, msg); err != nil {
		return fmt.Errorf("recording a chat message: %w", err)
	}
	return nil
}

// --- channels a platform cannot list ---

func (s *store) knownChannels(ctx context.Context, connectionID string) ([]chat.Channel, error) {
	rows, err := s.db.Query(ctx, `SELECT channel_id, name FROM chat_channels WHERE connection_id = $1 ORDER BY lower(name), channel_id LIMIT $2`, connectionID, maxListed)
	if err != nil {
		return nil, fmt.Errorf("listing channels: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (chat.Channel, error) {
		var c chat.Channel
		return c, r.Scan(&c.ID, &c.Name)
	})
	if err != nil {
		return nil, fmt.Errorf("listing channels: %w", err)
	}
	return out, nil
}

// channelChanged keeps up with the channels a bot is in. When a channel gets a new id, what teams set for it moves along, unless they already set the new one.
func (s *store) channelChanged(ctx context.Context, connectionID string, c chat.ChannelChange, now time.Time) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if c.Gone {
			if _, err := tx.Exec(ctx, `DELETE FROM chat_channels WHERE connection_id = $1 AND channel_id = $2`, connectionID, c.Channel.ID); err != nil {
				return fmt.Errorf("forgetting a channel: %w", err)
			}
			return nil
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO chat_channels (connection_id, channel_id, name, seen_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT (connection_id, channel_id) DO UPDATE SET name = COALESCE(NULLIF(EXCLUDED.name, ''), chat_channels.name), seen_at = EXCLUDED.seen_at`,
			connectionID, c.Channel.ID, chat.Truncate(c.Channel.Name, 255), now); err != nil {
			return fmt.Errorf("keeping a channel: %w", err)
		}
		if c.Was == "" || c.Was == c.Channel.ID {
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM chat_channels WHERE connection_id = $1 AND channel_id = $2`, connectionID, c.Was); err != nil {
			return fmt.Errorf("forgetting a channel: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE chat_destinations d SET channel_id = $3, updated_at = NOW() WHERE connection_id = $1 AND channel_id = $2
			   AND NOT EXISTS (SELECT 1 FROM chat_destinations o WHERE o.connection_id = $1 AND o.channel_id = $3 AND (o.team_id = d.team_id OR (o.answers AND d.answers)))`,
			connectionID, c.Was, c.Channel.ID); err != nil {
			return fmt.Errorf("moving a team's channel to its new id: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE tasks SET posts_received_to = $1::text || ' ' || $3::text WHERE posts_received_to = $1::text || ' ' || $2::text`, connectionID, c.Was, c.Channel.ID); err != nil {
			return fmt.Errorf("moving what agents may post to a channel to its new id: %w", err)
		}
		// What the channel was told under its old id is not told again under the new one
		if _, err := tx.Exec(ctx, `
			INSERT INTO chat_seen (connection_id, event_id, seen_at)
			SELECT connection_id, left(event_id, -length($2::text)) || $3::text, seen_at FROM chat_seen
			WHERE connection_id = $1 AND event_id ~ '^(report|proposal):' AND right(event_id, length($2::text) + 1) = ':' || $2::text
			ON CONFLICT DO NOTHING`, connectionID, c.Was, c.Channel.ID); err != nil {
			return fmt.Errorf("moving what a channel was told to its new id: %w", err)
		}
		return nil
	})
}

// --- what was taken in ---

// firstTime records an event of a connection and reports whether it had not been before, so that one delivered twice is handled once.
func (s *store) firstTime(ctx context.Context, connectionID, eventID string, now time.Time) (bool, error) {
	if eventID == "" {
		return true, nil
	}
	tag, err := s.db.Exec(ctx, `INSERT INTO chat_seen (connection_id, event_id, seen_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, connectionID, eventID, now)
	if err != nil {
		return false, fmt.Errorf("recording a chat event: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// seen reports whether an event was taken in before, and records nothing.
func (s *store) seen(ctx context.Context, connectionID, eventID string) (seen bool, err error) {
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM chat_seen WHERE connection_id = $1 AND event_id = $2)`, connectionID, eventID).Scan(&seen); err != nil {
		return false, fmt.Errorf("looking for a chat event: %w", err)
	}
	return seen, nil
}

// notSeen takes back firstTime.
func (s *store) notSeen(ctx context.Context, connectionID, eventID string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM chat_seen WHERE connection_id = $1 AND event_id = $2`, connectionID, eventID); err != nil {
		return fmt.Errorf("taking back a chat event: %w", err)
	}
	return nil
}

// maxDirect is how many people's direct messages are read again after a restart.
const maxDirect = 100

// directChannels returns where people with a linked account wrote to the bot directly, those written in last first.
func (s *store) directChannels(ctx context.Context, provider string, connections []string) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT t.channel_id FROM chat_threads t
		WHERE t.connection_id = ANY($2) AND t.audience_team_id IS NULL
			AND EXISTS (SELECT 1 FROM chat_account_links l WHERE l.user_id = t.user_id AND l.provider = $1)
		GROUP BY t.channel_id ORDER BY max(t.last_message_at) DESC LIMIT $3`, provider, connections, maxDirect)
	if err != nil {
		return nil, fmt.Errorf("listing direct messages: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("listing direct messages: %w", err)
	}
	return out, nil
}

const (
	keepSeen  = 7 * 24 * time.Hour
	keepPosts = 30 * 24 * time.Hour
)

// sweep removes what has had its time. connections are those that exist, or nil when that could not be told: what belongs to any other is removed too, since a bot may have taken something in while it was being disconnected.
func (s *store) sweep(ctx context.Context, connections []string, now time.Time) error {
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`DELETE FROM chat_seen WHERE seen_at < $1`, []any{now.Add(-keepSeen)}},
		{`DELETE FROM chat_posts WHERE created_at < $1`, []any{now.Add(-keepPosts)}},
		{`DELETE FROM chat_buttons WHERE expires_at < $1`, []any{now.Add(-keepSeen)}},
		{`DELETE FROM chat_link_codes WHERE expires_at < $1`, []any{now}},
		{`DELETE FROM chat_link_attempts WHERE expires_at < $1`, []any{now}},
	} {
		if _, err := s.db.Exec(ctx, q.sql, q.args...); err != nil {
			return fmt.Errorf("clearing old chat records: %w", err)
		}
	}
	if connections == nil {
		return nil
	}
	for _, table := range []string{"chat_buttons", "chat_posts", "chat_threads", "chat_seen", "chat_channels"} {
		if _, err := s.db.Exec(ctx, `DELETE FROM `+table+` WHERE NOT connection_id = ANY($1)`, connections); err != nil { //nolint:gosec // G202: the name is from the list above
			return fmt.Errorf("clearing what chat connections left: %w", err)
		}
	}
	return nil
}

// --- links ---

const linkColumns = `id::text, user_id::text, provider, workspace_id, workspace_name, external_user_id, external_name, created_at`

func (l *Link) fields() []any {
	return []any{&l.ID, &l.UserID, &l.Provider, &l.WorkspaceID, &l.WorkspaceName, &l.ExternalUserID, &l.ExternalName, &l.CreatedAt}
}

func scanLink(row pgx.Row) (*Link, error) {
	var l Link
	if err := row.Scan(l.fields()...); err != nil {
		return nil, err
	}
	return &l, nil
}

// hashCode is what a link code is kept as. A code is short, so without the key a copy of the database would give it away.
func (s *store) hashCode(code string) []byte {
	mac := hmac.New(sha256.New, s.codeKey)
	mac.Write([]byte(code))
	return mac.Sum(nil)
}

func (s *store) saveCode(ctx context.Context, userID, provider, code string, expires, now time.Time) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// One live code for each user and platform: a new one replaces the last
		if _, err := tx.Exec(ctx, `DELETE FROM chat_link_codes WHERE expires_at < $1 OR (user_id = $2 AND provider = $3)`, now, userID, provider); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO chat_link_codes (code_sha256, user_id, provider, expires_at) VALUES ($1, $2, $3, $4)`, s.hashCode(code), userID, provider, expires)
		return err
	})
	if err != nil {
		return fmt.Errorf("saving a link code: %w", err)
	}
	return nil
}

// attemptsIn is the workspace an account's tries are counted in, which is none where the account is the same everywhere, so that a bot in many workspaces gives no more tries.
func attemptsIn(actor chat.Actor) string {
	if sameEverywhere(actor.Provider) {
		return ""
	}
	return actor.WorkspaceID
}

// countAttempt counts a try at a link code and reports whether it may be made. A code that turns out right clears the count. Trying on while locked out does not make the lockout longer.
func (s *store) countAttempt(ctx context.Context, actor chat.Actor, now time.Time) (bool, error) {
	var tries int
	err := s.db.QueryRow(ctx, `
		INSERT INTO chat_link_attempts AS a (provider, workspace_id, external_user_id, failures, expires_at) VALUES ($1, $2, $3, 1, $5)
		ON CONFLICT (provider, workspace_id, external_user_id) DO UPDATE SET
			failures = CASE WHEN a.expires_at <= $4 THEN 1 ELSE LEAST(a.failures, $6) + 1 END,
			expires_at = CASE WHEN a.expires_at <= $4 OR a.failures < $6 THEN $5 ELSE a.expires_at END
		RETURNING failures`,
		actor.Provider, attemptsIn(actor), actor.UserID, now, now.Add(lockoutFor), maxWrongCodes).Scan(&tries)
	if err != nil {
		return false, fmt.Errorf("counting link codes: %w", err)
	}
	return tries <= maxWrongCodes, nil
}

// codeUser is whose code this is, or ErrNotFound for one redeem would not take.
func (s *store) codeUser(ctx context.Context, provider string, hash []byte, now time.Time) (userID string, expires time.Time, err error) {
	err = s.db.QueryRow(ctx, `SELECT c.user_id::text, c.expires_at FROM chat_link_codes c JOIN users u ON u.id = c.user_id
		WHERE c.code_sha256 = $1 AND c.provider = $2 AND c.expires_at > $3 AND u.active`, hash, provider, now).Scan(&userID, &expires)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("reading a link code: %w", notFound(err))
	}
	return userID, expires, nil
}

// linkedUserIDs are the users an account is linked to in the workspaces it is known in.
func (s *store) linkedUserIDs(ctx context.Context, accounts []account) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT user_id::text FROM chat_account_links WHERE provider = $1 AND workspace_id = ANY($2) AND external_user_id = $3`,
		accounts[0].actor.Provider, workspacesOf(accounts), accounts[0].actor.UserID)
	if err != nil {
		return nil, fmt.Errorf("reading who a chat account is linked to: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func workspacesOf(accounts []account) []string {
	var out []string
	for _, a := range accounts {
		out = append(out, a.actor.WorkspaceID)
	}
	return out
}

// linkButton is what a button that links an account was kept with, or ErrNotFound for any other button.
func (s *store) linkButton(ctx context.Context, connections []string, id string) (ref string, err error) {
	err = s.db.QueryRow(ctx, `SELECT ref FROM chat_buttons WHERE id = $1 AND connection_id = ANY($2) AND kind = $3`, id, connections, buttonLink).Scan(&ref)
	if err != nil {
		return "", fmt.Errorf("reading a chat button: %w", notFound(err))
	}
	return ref, nil
}

// redeem uses a code once and links the accounts, which are one person's, to the code's user, in one transaction so that a code can never link twice. It returns ErrNotFound for a code that is unknown, expired, for another platform or of someone no longer active, and errLinkedElsewhere, with the code left as it was, when an account is someone else's.
//
// replaced are the accounts the user had linked before in the same workspaces, which no longer are.
func (s *store) redeem(ctx context.Context, accounts []account, hash []byte, now time.Time) (l *Link, replaced []account, err error) {
	actor := accounts[0].actor
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// The user comes first, as when someone is signed out everywhere, so that neither waits for the other
		if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = (SELECT user_id FROM chat_link_codes WHERE code_sha256 = $1 AND provider = $2) FOR NO KEY UPDATE`, hash, actor.Provider); err != nil {
			return err
		}
		var userID string
		var live bool
		err := tx.QueryRow(ctx, `DELETE FROM chat_link_codes c USING users u WHERE c.code_sha256 = $1 AND c.provider = $2 AND u.id = c.user_id
			RETURNING c.user_id::text, c.expires_at > $3 AND u.active`, hash, actor.Provider, now).Scan(&userID, &live)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !live) {
			// A code that has expired is gone either way
			return nil
		}
		if err != nil {
			return err
		}
		for _, a := range accounts {
			var before []string
			if l, before, err = saveLink(ctx, tx, userID, a.actor, methodCode); err != nil {
				return err
			}
			for _, id := range before {
				old := a
				old.actor.UserID, old.actor.Name = id, ""
				replaced = append(replaced, old)
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM chat_link_attempts WHERE provider = $1 AND workspace_id = $2 AND external_user_id = $3`, actor.Provider, attemptsIn(actor), actor.UserID)
		return err
	})
	if errors.Is(err, errLinkedElsewhere) {
		return nil, nil, err
	}
	if err != nil {
		return nil, nil, fmt.Errorf("linking a chat account: %w", err)
	}
	if l == nil {
		return nil, nil, ErrNotFound
	}
	return l, replaced, nil
}

// How a link was made or removed, as chat_link_events records it.
const (
	// methodCode is a code made in Marmot and sent from the chat account.
	methodCode = "code"
	// methodChat is the unlink command, sent from the chat account.
	methodChat = "chat"
	// methodMarmot is a person removing their own link in Marmot.
	methodMarmot = "marmot"
	// methodAdmin is an administrator removing someone's link.
	methodAdmin = "admin"
	// signed_out is recorded by the database, when someone is signed out everywhere.
)

// saveLink links actor's account to userID. A person keeps one account in a workspace, so any other they had linked there is replaced, which is recorded. An account linked to someone else is errLinkedElsewhere.
func saveLink(ctx context.Context, tx pgx.Tx, userID string, actor chat.Actor, method string) (l *Link, replaced []string, err error) {
	// One link at a time for a person, so that two codes at once cannot leave them with two accounts
	if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID); err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `DELETE FROM chat_account_links
		WHERE user_id = $1 AND provider = $2 AND workspace_id = $3 AND external_user_id <> $4
		RETURNING external_user_id`, userID, actor.Provider, actor.WorkspaceID, actor.UserID)
	if err != nil {
		return nil, nil, err
	}
	replaced, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	name := chat.Truncate(strings.ToValidUTF8(actor.Name, ""), 255)
	l, err = scanLink(tx.QueryRow(ctx, `
		INSERT INTO chat_account_links (user_id, provider, workspace_id, workspace_name, external_user_id, external_name)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (provider, workspace_id, external_user_id) DO UPDATE SET
			workspace_name = EXCLUDED.workspace_name, external_name = EXCLUDED.external_name, created_at = NOW()
		WHERE chat_account_links.user_id = EXCLUDED.user_id
		RETURNING `+linkColumns,
		userID, actor.Provider, actor.WorkspaceID, chat.Truncate(actor.WorkspaceName, 255), actor.UserID, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, errLinkedElsewhere
	}
	if err != nil {
		return nil, nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO chat_link_events (user_id, action, method, provider, workspace_id, external_user_id, external_name, replaced_external_user_id)
		VALUES ($1, 'linked', $2, $3, $4, $5, $6, NULLIF($7, ''))`,
		userID, method, actor.Provider, actor.WorkspaceID, actor.UserID, name, strings.Join(replaced[:min(1, len(replaced))], ""))
	return l, replaced, err
}

// deleteLinks removes the links where matches and records each. by is the administrator who did it, or empty.
func (s *store) deleteLinks(ctx context.Context, method, by, where string, args ...any) (int, error) {
	args = append(args, method, by)
	tag, err := s.db.Exec(ctx, fmt.Sprintf(`
		WITH gone AS (DELETE FROM chat_account_links WHERE %s RETURNING user_id, provider, workspace_id, external_user_id, external_name)
		INSERT INTO chat_link_events (user_id, action, method, provider, workspace_id, external_user_id, external_name, actor_user_id)
		SELECT user_id, 'unlinked', $%d, provider, workspace_id, external_user_id, external_name, NULLIF($%d, '')::uuid FROM gone`, where, len(args)-1, len(args)), args...)
	if err != nil {
		return 0, fmt.Errorf("removing a chat link: %w", notFound(err))
	}
	return int(tag.RowsAffected()), nil
}

func (s *store) deleteLink(ctx context.Context, userID, id string) error {
	n, err := s.deleteLinks(ctx, methodMarmot, "", `id = $1 AND user_id = $2`, id, userID)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func (s *store) deleteAnyLink(ctx context.Context, by, id string) error {
	n, err := s.deleteLinks(ctx, methodAdmin, by, `id = $1`, id)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// deleteLinksOf removes the links of one person's accounts and reports whether there were any.
func (s *store) deleteLinksOf(ctx context.Context, accounts []account) (bool, error) {
	n, err := s.deleteLinks(ctx, methodChat, "", `provider = $1 AND workspace_id = ANY($2) AND external_user_id = $3`, accounts[0].actor.Provider, workspacesOf(accounts), accounts[0].actor.UserID)
	return n > 0, err
}

func (s *store) linkFor(ctx context.Context, provider, workspaceID, externalUserID string) (*Link, error) {
	l, err := scanLink(s.db.QueryRow(ctx, `SELECT `+linkColumns+` FROM chat_account_links WHERE provider = $1 AND workspace_id = $2 AND external_user_id = $3`, provider, workspaceID, externalUserID))
	if err != nil {
		return nil, notFound(err)
	}
	return l, nil
}

func (s *store) links(ctx context.Context, userID string) ([]*Link, error) {
	rows, err := s.db.Query(ctx, `SELECT `+linkColumns+` FROM chat_account_links WHERE user_id = $1 ORDER BY provider, lower(workspace_name), created_at LIMIT $2`, userID, maxListed)
	if err != nil {
		return nil, fmt.Errorf("listing chat links: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Link, error) { return scanLink(r) })
	if err != nil {
		return nil, fmt.Errorf("listing chat links: %w", notFound(err))
	}
	return out, nil
}

func (s *store) linkedUsers(ctx context.Context, provider, workspaceID string) ([]LinkedUser, error) {
	rows, err := s.db.Query(ctx, `
		SELECT l.id::text, l.user_id::text, l.provider, l.workspace_id, l.workspace_name, l.external_user_id, l.external_name, l.created_at, u.username, COALESCE(u.name, '')
		  FROM chat_account_links l JOIN users u ON u.id = l.user_id WHERE l.provider = $1 AND l.workspace_id = $2 ORDER BY lower(u.username), l.id LIMIT $3`, provider, workspaceID, maxListed)
	if err != nil {
		return nil, fmt.Errorf("listing chat links: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (LinkedUser, error) {
		var l LinkedUser
		return l, r.Scan(append(l.fields(), &l.Username, &l.UserName)...)
	})
	if err != nil {
		return nil, fmt.Errorf("listing chat links: %w", err)
	}
	return out, nil
}
