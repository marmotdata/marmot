package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The action log is every state change of every proposal, every approval and every refusal, in one chain per instance. Each entry's hash covers the previous entry's hash and the entry's canonical body, and the body is stored exactly as it was hashed, so editing, removing or reordering any entry breaks every hash after it. The database also refuses updates and deletes on the table; the chain is what shows it when that is bypassed.

// actionLogLockID serialises appends, so the chain never forks. Arbitrary, fixed.
const actionLogLockID int64 = 0x6d61726d74616c // "marmtal"

// actionLogDomain starts every hash, so it can never equal another hash.
var actionLogDomain = []byte("marmot task action log v1\x00")

// genesisHash is the previous hash of the first entry.
var genesisHash = make([]byte, sha256.Size)

// Action event kinds.
const (
	EventProposed             = "proposed"
	EventProposalRefused      = "proposal_refused"
	EventObserved             = "observed"
	EventObserveRefused       = "observe_refused"
	EventApprovalOpened       = "approval_opened"
	EventApproved             = "approved"
	EventApprovalRefused      = "approval_refused"
	EventApprovalWindowClosed = "approval_window_closed"
	EventRejected             = "rejected"
	EventExecuting            = "executing"
	EventSucceeded            = "succeeded"
	EventFailed               = "failed"
	EventStale                = "stale"
	EventRefused              = "refused"
	EventExpired              = "expired"
	EventReplanned            = "replanned"
	EventUndoProposed         = "undo_proposed"
	EventUndone               = "undone"
	// EventRanWithoutApproval is a write whose binding needs no approval, run with none because its run read nothing sensitive.
	EventRanWithoutApproval = "ran_without_approval"
	EventBreakerTripped     = "breaker_tripped"
	EventTaskActionsPaused  = "actions_paused"
	EventTaskActionsResumed = "actions_resumed"
	EventInstancePaused     = "instance_actions_paused"
	EventInstanceResumed    = "instance_actions_resumed"
	EventWebhookRejected    = "webhook_rejected"
	EventAlertSourceCreated = "alert_source_created"
	EventAlertSourceRotated = "alert_source_rotated"
	EventAlertSourceDeleted = "alert_source_deleted"
)

// ActionEvent is one entry of the action log.
type ActionEvent struct {
	Seq        int64           `json:"seq"`
	ProposalID string          `json:"proposal_id,omitempty"`
	TaskID     string          `json:"task_id,omitempty"`
	Kind       string          `json:"kind"`
	Actor      string          `json:"actor"`
	Detail     json.RawMessage `json:"detail,omitempty" swaggertype:"object"`
	CreatedAt  time.Time       `json:"created_at"`
	// Hash is the entry's hash, hex, which the next entry chains to.
	Hash string `json:"hash"`
} // @name TaskActionEvent

// logEntry is an entry to append.
type logEntry struct {
	ProposalID string
	TaskID     string
	Kind       string
	Actor      string
	Detail     map[string]any
}

// eventBody is what is hashed, in a fixed field order. Detail is re-encoded by encoding/json, which sorts map keys, so it has one encoding.
type eventBody struct {
	V          int            `json:"v"`
	Seq        int64          `json:"seq"`
	ProposalID string         `json:"proposal_id"`
	TaskID     string         `json:"task_id"`
	Kind       string         `json:"kind"`
	Actor      string         `json:"actor"`
	Detail     map[string]any `json:"detail"`
	At         string         `json:"at"`
}

func chainHash(prev []byte, body []byte) []byte {
	h := sha256.New()
	h.Write(actionLogDomain)
	h.Write(prev)
	h.Write(body)
	return h.Sum(nil)
}

// appendEvent adds an entry to the chain inside tx, so an entry exists if and only if the change it records was committed.
func appendEvent(ctx context.Context, tx pgx.Tx, at time.Time, e logEntry) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, actionLogLockID); err != nil {
		return fmt.Errorf("taking the action log lock: %w", err)
	}
	var (
		seq  int64
		prev []byte
	)
	err := tx.QueryRow(ctx, `SELECT seq, hash FROM task_action_events ORDER BY seq DESC LIMIT 1`).Scan(&seq, &prev)
	if errors.Is(err, pgx.ErrNoRows) {
		seq, prev = 0, genesisHash
	} else if err != nil {
		return fmt.Errorf("reading the action log head: %w", err)
	}
	seq++
	// Postgres keeps microseconds; the body must say exactly what reads back.
	at = at.UTC().Truncate(time.Microsecond)
	detail := e.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	body, err := json.Marshal(eventBody{
		V: 1, Seq: seq, ProposalID: e.ProposalID, TaskID: e.TaskID, Kind: e.Kind, Actor: e.Actor,
		Detail: detail, At: at.Format(time.RFC3339Nano),
	})
	if err != nil {
		return fmt.Errorf("encoding an action log entry: %w", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO task_action_events (seq, proposal_id, task_id, kind, actor, body, prev_hash, hash, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		seq, nullUUID(e.ProposalID), nullUUID(e.TaskID), e.Kind, truncate(e.Actor, 255), string(body), prev, chainHash(prev, body), at)
	if err != nil {
		return fmt.Errorf("appending to the action log: %w", err)
	}
	return nil
}

// logEvent appends one entry in a transaction of its own.
func (s *store) logEvent(ctx context.Context, at time.Time, e logEntry) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	if err := appendEvent(ctx, tx, at, e); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func nullUUID(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// LogVerification is the outcome of checking the action log end to end.
type LogVerification struct {
	Valid   bool   `json:"valid"`
	Entries int64  `json:"entries"`
	Head    string `json:"head,omitempty"`
	// BrokenAt is the first entry that does not verify, and Problem why.
	BrokenAt *int64 `json:"broken_at,omitempty"`
	Problem  string `json:"problem,omitempty"`
} // @name TaskActionLogVerification

// VerifyActionLog checks every entry of the action log: sequence without gaps, each previous hash the hash before it, each hash over its body, and each body saying what its row says.
func (s *Service) VerifyActionLog(ctx context.Context) (*LogVerification, error) {
	return verifyIn(ctx, s.store.db)
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func verifyIn(ctx context.Context, q querier) (*LogVerification, error) {
	rows, err := q.Query(ctx, `
		SELECT seq, COALESCE(proposal_id::text, ''), COALESCE(task_id::text, ''), kind, actor, body, prev_hash, hash, created_at
		FROM task_action_events ORDER BY seq`)
	if err != nil {
		return nil, fmt.Errorf("reading the action log: %w", err)
	}
	defer rows.Close()
	out := &LogVerification{Valid: true}
	prev := genesisHash
	var want int64 = 1
	fail := func(seq int64, problem string) {
		if out.Valid {
			out.Valid, out.BrokenAt, out.Problem = false, &seq, problem
		}
	}
	for rows.Next() {
		var (
			seq                      int64
			proposalID, taskID, kind string
			actor, body              string
			prevHash, hash           []byte
			createdAt                time.Time
		)
		if err := rows.Scan(&seq, &proposalID, &taskID, &kind, &actor, &body, &prevHash, &hash, &createdAt); err != nil {
			return nil, fmt.Errorf("reading an action log entry: %w", err)
		}
		out.Entries++
		switch {
		case seq != want:
			fail(seq, fmt.Sprintf("entry %d follows entry %d: entries are missing", seq, want-1))
		case subtle.ConstantTimeCompare(prevHash, prev) != 1:
			fail(seq, "its previous hash is not the hash of the entry before it")
		case subtle.ConstantTimeCompare(hash, chainHash(prevHash, []byte(body))) != 1:
			fail(seq, "its hash does not cover its body: the entry was changed")
		default:
			var b eventBody
			dec := json.NewDecoder(bytes.NewReader([]byte(body)))
			dec.UseNumber()
			if err := dec.Decode(&b); err != nil {
				fail(seq, "its body does not parse")
				break
			}
			at, err := time.Parse(time.RFC3339Nano, b.At)
			if err != nil || b.Seq != seq || b.ProposalID != proposalID || b.TaskID != taskID ||
				b.Kind != kind || b.Actor != actor || !at.Equal(createdAt) {
				fail(seq, "its row does not say what its hashed body says")
			}
		}
		prev, want = hash, seq+1
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out.Entries > 0 {
		out.Head = hex.EncodeToString(prev)
	}
	return out, nil
}

// ListActionEvents returns the log entries about one proposal, or one task when proposalID is empty, oldest first.
func (s *Service) ListActionEvents(ctx context.Context, proposalID, taskID string, limit int) ([]ActionEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.store.db.Query(ctx, `
		SELECT seq, COALESCE(proposal_id::text, ''), COALESCE(task_id::text, ''), kind, actor, body, hash, created_at
		FROM task_action_events
		WHERE ($1 = '' OR proposal_id::text = $1) AND ($2 = '' OR task_id::text = $2) AND ($1 <> '' OR $2 <> '')
		ORDER BY seq LIMIT $3`, proposalID, taskID, limit)
	if err != nil {
		return nil, fmt.Errorf("listing action events: %w", err)
	}
	defer rows.Close()
	out := []ActionEvent{}
	for rows.Next() {
		var (
			e    ActionEvent
			body string
			hash []byte
		)
		if err := rows.Scan(&e.Seq, &e.ProposalID, &e.TaskID, &e.Kind, &e.Actor, &body, &hash, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("reading an action event: %w", err)
		}
		var b struct {
			Detail json.RawMessage `json:"detail"`
		}
		if json.Unmarshal([]byte(body), &b) == nil && string(b.Detail) != "{}" {
			e.Detail = b.Detail
		}
		e.CreatedAt = e.CreatedAt.UTC()
		e.Hash = hex.EncodeToString(hash)
		out = append(out, e)
	}
	return out, rows.Err()
}
