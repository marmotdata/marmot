package chatops

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// Kinds of chat_posts made here. The ref of each is the id of what it is about and nothing more: a direct message about a change has more in it.
const (
	postReport   = "report"
	postProposal = "proposal"
	// Of a post about a change, stateOpen is one still to be edited when the change is decided.
	stateOpen = "streaming"
	stateDone = "done"
)

const (
	// noticesEvery is how often the replica that listens looks for something to tell.
	noticesEvery = 5 * time.Second
	// runsFor and changesFor are how long after it happened something is still told, for when chat or Marmot was down.
	runsFor    = 6 * time.Hour
	changesFor = 24 * time.Hour
	// sendFor and recordFor bound one message and the record of it. Both are let finish when the lease goes, and together they end before another replica may take it.
	sendFor   = 8 * time.Second
	recordFor = 4 * time.Second
	// A message that could not be posted is tried again after retryMin, then after twice as long each time up to retryMax.
	retryMin = 30 * time.Second
	retryMax = 30 * time.Minute
)

// noticer posts what agents did to the channels that want it, and edits what it posted about a change once the change is decided. It runs beside the listeners on the one replica that holds the lease, and reads what there is to tell from the database. So nothing has to reach it: a run may end on any replica, and one that stops leaves the rest to the next. What was posted is recorded right after the platform took it. A replica that dies between those two, or a platform that takes a message and never says so, is the only way to a second one: the other order would lose it instead.
type noticer struct {
	svc *Service
	// retry is what did not work lately, by key.
	retry map[string]wait
	// unkept is what was posted and could not be recorded.
	unkept map[string]posted
	// shown is how each change stood when an open post about it was last written.
	shown map[place]string
	said  string
}

type wait struct {
	until time.Time
	next  time.Duration
}

// place is a message on a connection.
type place struct {
	connectionID string
	at           chat.Ref
}

// notice is one thing to tell one channel.
type notice struct {
	kind, ref, taskID string
	status            string
	connectionID      string
	channelID         string
	// by are the settings that ask for it, each with whether the agent reports to it.
	by map[string]bool
}

// event is what chat_seen knows it by.
func (n *notice) event() string { return n.kind + ":" + n.ref + ":" + n.channelID }

func (n *notice) key() string { return n.connectionID + ":" + n.event() }

// posted is a message the platform took.
type posted struct {
	notice
	at    chat.Ref
	state string
}

func newNoticer(s *Service) *noticer {
	return &noticer{svc: s, retry: map[string]wait{}, unkept: map[string]posted{}, shown: map[place]string{}}
}

// run posts until ctx ends.
func (n *noticer) run(ctx context.Context, interval time.Duration) {
	for ctx.Err() == nil {
		err := fault.Try(nil, "Telling chat what agents did failed", func() error { return n.pass(ctx) })
		switch {
		case err == nil:
			n.said = ""
		case ctx.Err() == nil && err.Error() != n.said:
			n.said = err.Error()
			log.Warn().Err(err).Msg("Reading what agents have to tell in chat failed, and is tried again")
		}
		_ = chat.Sleep(ctx, interval)
	}
}

func (n *noticer) pass(ctx context.Context) error {
	for _, p := range n.unkept {
		n.keep(ctx, p)
	}
	// What is no longer to be told leaves its wait behind
	maps.DeleteFunc(n.retry, func(_ string, w wait) bool { return n.svc.now().Sub(w.until) > retryMax })
	due, err := n.svc.store.dueNotices(ctx)
	if err != nil {
		return err
	}
	for _, d := range due {
		if ctx.Err() != nil {
			return nil
		}
		if _, sent := n.unkept[d.key()]; !sent && n.ready(d.key()) {
			n.tell(ctx, d)
		}
	}
	if err := ReopenUndone(ctx, n.svc.store.db, n.svc.now()); err != nil {
		return err
	}
	return n.follow(ctx)
}

func (n *noticer) ready(key string) bool { return !n.svc.now().Before(n.retry[key].until) }

// later puts something off, longer each time, or for as long as the platform asked.
func (n *noticer) later(key string, err error) {
	d := max(n.retry[key].next, retryMin)
	after, _ := chat.RateLimited(err)
	n.retry[key] = wait{until: n.svc.now().Add(max(d, after)), next: min(2*d, retryMax)}
}

// tell posts one notice.
func (n *noticer) tell(ctx context.Context, d *notice) {
	s := n.svc
	var at chat.Ref
	err := fault.Try(fault.About{"kind": d.kind, "about": d.ref}, "Telling a channel what an agent did failed", func() (err error) {
		at, err = n.send(ctx, d)
		return err
	})
	if errors.Is(err, errNobodyAsks) {
		// Whoever set it up may no longer hear of it, which may change back
		n.later(d.key(), nil)
		return
	}
	if err != nil && ctx.Err() != nil {
		return
	}
	logged := log.With().Str("kind", d.kind).Str("about", d.ref).Str("connection_id", d.connectionID).Logger()
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordFor)
	defer cancel()
	if err == nil {
		delete(n.retry, d.key())
		done := posted{notice: *d, at: at, state: stateDone}
		if d.kind == postProposal {
			done.state = stateOpen
		}
		n.keep(rctx, done)
	} else {
		n.later(d.key(), err)
		logged.Warn().Err(err).Msg("Telling a channel what an agent did failed, and is tried again")
	}
	for id := range d.by {
		if recErr := s.store.recordDelivery(rctx, id, s.now(), err); recErr != nil {
			logged.Warn().Err(recErr).Msg("Recording a chat message failed")
		}
	}
}

// errNobodyAsks is returned for a notice whose settings were all saved by people who may no longer hear of it.
var errNobodyAsks = errors.New("nobody who may hear of it asks for it")

func (n *noticer) send(ctx context.Context, d *notice) (at chat.Ref, err error) {
	creds, p, err := n.svc.Credentials(ctx, d.connectionID)
	if err != nil {
		return at, err
	}
	by, err := n.svc.allowed(ctx, p, creds, d.channelID, slices.Collect(maps.Keys(d.by)))
	if err != nil {
		return at, err
	}
	// Told only for the teams that allow it to be used
	maps.DeleteFunc(d.by, func(id string, _ bool) bool { return !slices.Contains(by, id) })
	out, err := n.svc.compose(ctx, d, p.Limits())
	if err != nil {
		return at, err
	}
	if out == nil {
		return at, errNobodyAsks
	}
	if ctx.Err() != nil {
		return at, ctx.Err()
	}
	// Let finish when the lease goes, since a message broken off may have been posted
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendFor)
	defer cancel()
	err = chat.Retry(sctx, sendFor/2, func(ctx context.Context) error {
		var err error
		at, err = p.Send(ctx, creds, chat.Target{ChannelID: d.channelID}, *out)
		return err
	})
	return at, Clean(creds, err)
}

// keep records what was posted. Until that works it is remembered here, so that it is not posted again.
func (n *noticer) keep(ctx context.Context, p posted) {
	if err := n.svc.store.keepPost(ctx, p, n.svc.now()); err != nil {
		n.unkept[p.key()] = p
		log.Warn().Err(err).Str("about", p.ref).Msg("Recording what was posted to a channel failed, and is tried again")
		return
	}
	delete(n.unkept, p.key())
}

// follow edits the posts about changes that somebody claimed, that people approved in part or that no longer wait.
func (n *noticer) follow(ctx context.Context) error {
	open, err := n.svc.store.openPosts(ctx)
	if err != nil {
		return err
	}
	still := make(map[place]bool, len(open))
	for _, o := range open {
		if ctx.Err() != nil {
			return nil
		}
		where := place{o.connectionID, o.at}
		still[where] = true
		last, known := n.shown[where]
		if !known && o.untouched {
			n.shown[where] = o.now
			continue
		}
		key := "edit:" + o.connectionID + ":" + o.at.ChannelID + ":" + o.at.MessageID
		if (known && last == o.now) || !n.ready(key) {
			continue
		}
		if err := n.edit(ctx, o); err != nil {
			if ctx.Err() == nil {
				n.later(key, err)
				log.Warn().Err(err).Str("proposal_id", o.ref).Msg("Editing a message about a change failed, and is tried again")
			}
			continue
		}
		n.shown[where] = o.now
		delete(n.retry, key)
	}
	for where := range n.shown {
		if !still[where] {
			delete(n.shown, where)
		}
	}
	return nil
}

func (n *noticer) edit(ctx context.Context, o *openPost) error {
	s := n.svc
	creds, p, err := s.Credentials(ctx, o.connectionID)
	if err != nil {
		return err
	}
	if _, err := s.allowed(ctx, p, creds, o.channelID, nil); err != nil {
		return err
	}
	out, err := s.composeChange(ctx, &o.notice, p.Limits())
	if err != nil {
		return err
	}
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendFor)
	defer cancel()
	err = chat.Retry(ectx, sendFor/2, func(ctx context.Context) error { return p.Edit(ctx, creds, o.at, *out) })
	switch {
	case err != nil && !errors.Is(err, chat.ErrGone):
		return Clean(creds, err)
	case err == nil && !settled(o.status):
		return nil
	}
	return s.store.closePost(context.WithoutCancel(ctx), o.connectionID, o.at)
}

// --- store ---

// dueNotices returns what is still to be told, oldest first. A channel hears of what happened since it was set up as it is now. The channel an agent reports to hears of every run that ended but a quiet one, and any other of the events it chose. Of the runs in a row that a limit on all agents, or a missing price, stopped in one month, only the first is told, and none that the agent's own limit stopped: its owner is told that it rests.
func (s *store) dueNotices(ctx context.Context) ([]*notice, error) {
	rows, err := s.db.Query(ctx, `
		SELECT kind, ref, task_id, status, connection_id, channel_id, destination_id, reports FROM (
			SELECT 'report' AS kind, r.id::text AS ref, r.task_id::text AS task_id, r.status, d.connection_id, d.channel_id, d.id::text AS destination_id,
				(d.id = t.reports_to_chat_destination_id) IS TRUE AS reports, r.finished_at AS happened
			FROM task_runs r JOIN tasks t ON t.id = r.task_id JOIN chat_destinations d ON d.enabled
			WHERE r.finished_at > NOW() - $1::interval AND r.outcome <> $3 AND r.error_code <> 'budget_reached'
			  AND (r.status IN ('succeeded', 'failed') OR (r.status = 'cancelled' AND r.started_at IS NOT NULL))
			  AND ((d.id = t.reports_to_chat_destination_id AND r.finished_at > t.updated_at AND r.finished_at > d.created_at)
			    OR (r.finished_at > d.updated_at AND (d.task_ids = '{}' OR r.task_id = ANY(d.task_ids))
			      AND CASE r.status WHEN 'failed' THEN 'task_run_failed' WHEN 'succeeded' THEN 'task_result' END = ANY(d.events)))
			  AND NOT (r.error_code IN ('limit_exceeded', 'no_price') AND (
				SELECT q.error_code IN ('limit_exceeded', 'no_price') AND q.finished_at >= date_trunc('month', r.finished_at, 'UTC')
				FROM task_runs q WHERE q.task_id = r.task_id AND q.id <> r.id AND q.finished_at <= r.finished_at
				ORDER BY q.finished_at DESC, q.created_at DESC LIMIT 1) IS TRUE)
			UNION ALL
			SELECT 'proposal', p.id::text, p.task_id::text, p.status, d.connection_id, d.channel_id, d.id::text, FALSE, p.proposed_at
			FROM task_action_proposals p JOIN chat_destinations d ON d.enabled
			WHERE p.status IN ('pending', 'approving') AND p.expires_at > NOW() AND p.proposed_at > NOW() - $2::interval
			  AND p.proposed_at > d.updated_at AND p.task_id IS NOT NULL AND p.origin LIKE 'task\_run:%'
			  AND 'task_proposal' = ANY(d.events) AND (d.task_ids = '{}' OR p.task_id = ANY(d.task_ids))
		) due
		WHERE NOT EXISTS (SELECT 1 FROM chat_seen s WHERE s.connection_id = due.connection_id AND s.event_id = due.kind || ':' || due.ref || ':' || due.channel_id)
		ORDER BY happened, ref, connection_id, channel_id LIMIT 1000`, runsFor, changesFor, agent.OutcomeNothingFound)
	if err != nil {
		return nil, fmt.Errorf("reading what to tell in chat: %w", err)
	}
	defer rows.Close()
	var out []*notice
	for rows.Next() {
		var d notice
		var setting string
		var reports bool
		if err := rows.Scan(&d.kind, &d.ref, &d.taskID, &d.status, &d.connectionID, &d.channelID, &setting, &reports); err != nil {
			return nil, fmt.Errorf("reading what to tell in chat: %w", err)
		}
		// Two teams may use one channel, which is told once
		if n := len(out); n > 0 && out[n-1].key() == d.key() {
			out[n-1].by[setting] = reports
			continue
		}
		d.by = map[string]bool{setting: reports}
		out = append(out, &d)
	}
	return out, rows.Err()
}

// keepPost records that a channel was told, and the message, which a reply to it and a later edit are found by.
func (s *store) keepPost(ctx context.Context, p posted, now time.Time) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO chat_seen (connection_id, event_id, seen_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, p.connectionID, p.event(), now); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO chat_posts (connection_id, channel_id, message_id, kind, ref, state, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (connection_id, channel_id, message_id) DO NOTHING`, p.connectionID, p.at.ChannelID, p.at.MessageID, p.kind, p.ref, p.state, now)
		return err
	})
	if err != nil {
		return fmt.Errorf("recording what was posted: %w", err)
	}
	return nil
}

// openPost is a message about a change that is to be edited when the change is decided.
type openPost struct {
	notice
	at chat.Ref
	// now is how the change stands, and untouched that nothing has become of it since it was posted.
	now       string
	untouched bool
}

func (s *store) openPosts(ctx context.Context) ([]*openPost, error) {
	rows, err := s.db.Query(ctx, `
		SELECT c.connection_id, c.channel_id, c.message_id, c.ref, COALESCE(p.task_id::text, ''), COALESCE(p.status, ''),
			CONCAT_WS(' ', p.status, p.version, cl.user_id, (SELECT COUNT(*) FROM task_action_approvals a WHERE a.proposal_id = p.id)),
			COALESCE(p.status = 'pending' AND cl.user_id IS NULL, FALSE)
		FROM chat_posts c LEFT JOIN task_action_proposals p ON p.id::text = c.ref LEFT JOIN chat_proposal_claims cl ON cl.proposal_id = p.id
		WHERE c.kind = 'proposal' AND c.state = 'streaming' AND position(' ' IN c.ref) = 0
		ORDER BY c.created_at LIMIT 1000`)
	if err != nil {
		return nil, fmt.Errorf("reading messages about changes: %w", err)
	}
	defer rows.Close()
	var out []*openPost
	for rows.Next() {
		o := &openPost{notice: notice{kind: postProposal}}
		if err := rows.Scan(&o.connectionID, &o.at.ChannelID, &o.at.MessageID, &o.ref, &o.taskID, &o.status, &o.now, &o.untouched); err != nil {
			return nil, fmt.Errorf("reading messages about changes: %w", err)
		}
		o.channelID = o.at.ChannelID
		out = append(out, o)
	}
	return out, rows.Err()
}

// ReopenUndone has every message that says a change was made edited once more when the change is undone or may have been, wherever that was done: in a channel, a conversation or a direct message.
func ReopenUndone(ctx context.Context, db *pgxpool.Pool, now time.Time) error {
	if _, err := db.Exec(ctx, `
		WITH undone AS (
			SELECT c.connection_id, c.channel_id, c.message_id, 'undone:' || p.id || ':' || c.message_id AS event
			FROM task_action_proposals p JOIN chat_posts c ON c.kind = 'proposal' AND split_part(c.ref, ' ', 1) = p.id::text
			WHERE p.status = 'undone' AND p.updated_at > $1 AND c.state = 'done'
			UNION ALL
			SELECT * FROM (
				SELECT c.connection_id, c.channel_id, c.message_id, CASE WHEN u.status = 'failed' AND u.error_code IN ('outcome_unknown', 'receipt_unverified', 'interrupted') THEN 'unsure:' ELSE 'stands:' END || p.id || ':' || c.message_id AS event
				FROM task_action_proposals u JOIN task_action_proposals p ON p.id = u.undo_of JOIN chat_posts c ON c.kind = 'proposal' AND split_part(c.ref, ' ', 1) = p.id::text
				WHERE p.status = 'succeeded' AND u.status = 'failed' AND u.updated_at > $1 AND c.state = 'done') asked
			-- An undo can still be answered after it was given up on. That it did not work is news only to a message that said it may have
			WHERE event LIKE 'unsure:%' OR EXISTS (SELECT 1 FROM chat_seen s WHERE s.connection_id = asked.connection_id AND s.event_id = replace(event, 'stands:', 'unsure:'))
			UNION ALL
			SELECT c.connection_id, c.channel_id, c.message_id, 'undone:' || a.id || ':' || c.message_id
			FROM assistant_actions a JOIN chat_posts c ON c.kind = 'answer' AND c.ref = a.id::text
			WHERE COALESCE(a.undone_at, (a.undo->>'unknown_at')::timestamptz) > $1 AND c.state = 'done'
		), told AS (
			INSERT INTO chat_seen (connection_id, event_id, seen_at) SELECT connection_id, event, $2 FROM undone ON CONFLICT DO NOTHING RETURNING connection_id, event_id
		)
		UPDATE chat_posts c SET state = 'streaming' FROM undone u JOIN told t ON t.connection_id = u.connection_id AND t.event_id = u.event
		WHERE c.connection_id = u.connection_id AND c.channel_id = u.channel_id AND c.message_id = u.message_id`, now.Add(-keepSeen), now); err != nil {
		return fmt.Errorf("finding the messages of changes that were undone: %w", err)
	}
	return nil
}

func (s *store) closePost(ctx context.Context, connectionID string, at chat.Ref) error {
	ctx, cancel := context.WithTimeout(ctx, recordFor)
	defer cancel()
	if _, err := s.db.Exec(ctx, `UPDATE chat_posts SET state = $4 WHERE connection_id = $1 AND channel_id = $2 AND message_id = $3`, connectionID, at.ChannelID, at.MessageID, stateDone); err != nil {
		return fmt.Errorf("closing a message about a change: %w", err)
	}
	return nil
}

// isPostOf reports whether a message is one posted to a channel about a change.
func (s *store) isPostOf(ctx context.Context, connectionID string, at chat.Ref, proposalID string) (bool, error) {
	var is bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM chat_posts WHERE connection_id = $1 AND channel_id = $2 AND message_id = $3 AND kind = 'proposal' AND ref = $4)`,
		connectionID, at.ChannelID, at.MessageID, proposalID).Scan(&is)
	if err != nil {
		return false, fmt.Errorf("reading a message about a change: %w", err)
	}
	return is, nil
}

// channelTeams are the teams that use a channel now, whose people read it.
func (s *store) channelTeams(ctx context.Context, connectionID, channelID string) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT team_id::text FROM chat_destinations WHERE connection_id = $1 AND channel_id = $2 AND enabled ORDER BY 1`, connectionID, channelID)
	if err != nil {
		return nil, fmt.Errorf("reading who uses a channel: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading who uses a channel: %w", err)
	}
	return ids, nil
}

func (s *store) destination(ctx context.Context, id string) (*Destination, error) {
	d, err := scanDestination(s.db.QueryRow(ctx, `SELECT `+destinationColumns+` FROM chat_destinations WHERE id = $1`, id))
	if err != nil {
		return nil, fmt.Errorf("reading a chat channel: %w", notFound(err))
	}
	return d, nil
}

// claim records that a user looks at a change, unless somebody already does, and returns who does.
func (s *store) claim(ctx context.Context, proposalID, userID, provider string) (string, error) {
	var holder string
	err := s.db.QueryRow(ctx, `
		INSERT INTO chat_proposal_claims AS c (proposal_id, user_id, provider) VALUES ($1, $2, $3)
		ON CONFLICT (proposal_id) DO UPDATE SET user_id = c.user_id RETURNING user_id::text`, proposalID, userID, provider).Scan(&holder)
	if err != nil {
		return "", fmt.Errorf("claiming a change: %w", err)
	}
	return holder, nil
}

// claimedBy is who looks at a change, or empty.
func (s *store) claimedBy(ctx context.Context, proposalID string) (string, error) {
	var name string
	err := s.db.QueryRow(ctx, `SELECT COALESCE(NULLIF(u.name, ''), u.username) FROM chat_proposal_claims c JOIN users u ON u.id = c.user_id WHERE c.proposal_id::text = $1`, proposalID).Scan(&name)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("reading who claimed a change: %w", err)
	}
	return name, nil
}

// newButton keeps what a button under a message means and returns its id. Anyone may press it: what it does decides who may do that.
func (s *store) newButton(ctx context.Context, connectionID, kind, ref string, expires time.Time) (string, error) {
	id := strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := s.db.Exec(ctx, `INSERT INTO chat_buttons (id, connection_id, kind, ref, expires_at) VALUES ($1, $2, $3, $4, $5)`, id, connectionID, kind, ref, expires); err != nil {
		return "", fmt.Errorf("keeping a button: %w", err)
	}
	return id, nil
}
