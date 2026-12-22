package actions

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// The action log is every state change, approval and refusal, in one chain per instance. Each entry's hash covers the hash before it and the entry's body, which is stored exactly as it was hashed, so editing, removing or reordering an entry breaks every hash after it. The database refuses updates and deletes too, and the chain shows it when that is bypassed. Someone who can rewrite the whole table can rebuild the chain, so a head kept elsewhere is what catches that.

// actionLogLockID serialises appends, so the chain never forks. Arbitrary, fixed.
const actionLogLockID int64 = 0x6d61726d74616c

// actionLogDomain starts every hash, so it can never equal a hash of anything else.
var actionLogDomain = []byte("marmot task action log v1\x00")

// genesisHash is the previous hash of the first entry.
var genesisHash = make([]byte, sha256.Size)

// Kinds of log entry.
const (
	EventProposed             = "proposed"
	EventProposalRefused      = "proposal_refused"
	EventRead                 = "observed"
	EventReadRefused          = "observe_refused"
	EventApprovalOpened       = "approval_opened"
	EventApproved             = "approved"
	EventApprovalRefused      = "approval_refused"
	EventApprovalDropped      = "approval_dropped"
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
	EventRanWithoutApproval   = "ran_without_approval"
	EventPaused               = "instance_actions_paused"
	EventResumed              = "instance_actions_resumed"
)

// byMarmot is the actor of what nobody asked for by hand.
const byMarmot = "marmot"

// Event is one entry of the action log.
type Event struct {
	Seq        int64           `json:"seq"`
	ProposalID string          `json:"proposal_id,omitempty"`
	TaskID     string          `json:"task_id,omitempty"`
	Kind       string          `json:"kind"`
	Actor      string          `json:"actor"`
	Detail     json.RawMessage `json:"detail,omitempty" swaggertype:"object"`
	CreatedAt  time.Time       `json:"created_at"`
	// Hash is the entry's hash in hex, which the next entry chains to.
	Hash string `json:"hash"`
}

// Entry is an entry to append.
type Entry struct {
	ProposalID string
	TaskID     string
	Kind       string
	Actor      string
	Detail     map[string]any
}

func (p *Proposal) entry(kind, actor string, detail map[string]any) Entry {
	return Entry{ProposalID: p.ID, TaskID: p.TaskID, Kind: kind, Actor: actor, Detail: detail}
}

// eventBody is what is hashed, in this field order. encoding/json sorts Detail's keys, so a body has one encoding.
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

func chainHash(prev, body []byte) []byte {
	h := sha256.New()
	h.Write(actionLogDomain)
	h.Write(prev)
	h.Write(body)
	return h.Sum(nil)
}

// Append adds an entry to the chain inside tx, so it exists if and only if the change it records was committed. It holds the chain's lock until tx ends, so it comes after every row tx changes.
func Append(ctx context.Context, tx pgx.Tx, at time.Time, e Entry) error {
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
	// Postgres keeps microseconds, and the body must say exactly what reads back.
	at = at.UTC().Truncate(time.Microsecond)
	detail := e.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	actor := cleanLine(e.Actor, 255)
	body, err := json.Marshal(eventBody{
		V: 1, Seq: seq, ProposalID: e.ProposalID, TaskID: e.TaskID, Kind: e.Kind, Actor: actor,
		Detail: detail, At: at.Format(time.RFC3339Nano),
	})
	if err != nil {
		return fmt.Errorf("encoding an action log entry: %w", err)
	}
	if _, err = tx.Exec(ctx, `
		INSERT INTO task_action_events (seq, proposal_id, task_id, kind, actor, body, prev_hash, hash, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		seq, nullUUID(e.ProposalID), nullUUID(e.TaskID), e.Kind, actor, string(body), prev, chainHash(prev, body), at); err != nil {
		return fmt.Errorf("appending to the action log: %w", err)
	}
	return nil
}

// logEvent appends one entry in a transaction of its own.
func (s *Service) logEvent(ctx context.Context, e Entry) error {
	return s.inTx(ctx, func(tx pgx.Tx) error { return Append(ctx, tx, s.now(), e) })
}

func nullUUID(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// LogVerification is what checking the action log end to end found.
type LogVerification struct {
	Valid   bool   `json:"valid"`
	Entries int64  `json:"entries"`
	Head    string `json:"head,omitempty"`
	// BrokenAt is the first entry that does not verify, and Problem why.
	BrokenAt *int64 `json:"broken_at,omitempty"`
	Problem  string `json:"problem,omitempty"`
}

// VerifyLog checks every entry of the action log: no gaps, each previous hash the hash before it, each hash over its body and each body saying what its row says.
func (s *Service) VerifyLog(ctx context.Context) (*LogVerification, error) {
	return verifyLog(ctx, s.db)
}

func verifyLog(ctx context.Context, q Queryer) (*LogVerification, error) {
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
	for rows.Next() {
		var (
			row            eventBody
			body           string
			prevHash, hash []byte
			at             time.Time
		)
		if err := rows.Scan(&row.Seq, &row.ProposalID, &row.TaskID, &row.Kind, &row.Actor, &body, &prevHash, &hash, &at); err != nil {
			return nil, fmt.Errorf("reading an action log entry: %w", err)
		}
		out.Entries++
		if out.Valid {
			if problem := checkEntry(row, body, at, want, prev, prevHash, hash); problem != "" {
				seq := row.Seq
				out.Valid, out.BrokenAt, out.Problem = false, &seq, problem
			}
		}
		prev, want = hash, row.Seq+1
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out.Entries > 0 {
		out.Head = hex.EncodeToString(prev)
	}
	return out, nil
}

func checkEntry(row eventBody, body string, at time.Time, want int64, prev, prevHash, hash []byte) string {
	switch {
	case row.Seq != want:
		return fmt.Sprintf("entry %d follows entry %d: entries are missing", row.Seq, want-1)
	case subtle.ConstantTimeCompare(prevHash, prev) != 1:
		return "its previous hash is not the hash of the entry before it"
	case subtle.ConstantTimeCompare(hash, chainHash(prevHash, []byte(body))) != 1:
		return "its hash does not cover its body: the entry was changed"
	}
	var b eventBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return "its body does not parse"
	}
	said, err := time.Parse(time.RFC3339Nano, b.At)
	if err != nil || b.Seq != row.Seq || b.ProposalID != row.ProposalID || b.TaskID != row.TaskID || b.Kind != row.Kind || b.Actor != row.Actor || !said.Equal(at) {
		return "its row does not say what its hashed body says"
	}
	return ""
}

// Events returns a proposal's log entries, oldest first, to whoever may see the proposal.
func (s *Service) Events(ctx context.Context, by auth.Principal, id string) ([]Event, error) {
	if _, err := s.Get(ctx, by, id); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `
		SELECT seq, COALESCE(proposal_id::text, ''), COALESCE(task_id::text, ''), kind, actor, body, hash, created_at
		FROM task_action_events WHERE proposal_id = $1 ORDER BY seq LIMIT 500`, id)
	if err != nil {
		return nil, fmt.Errorf("listing action events: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Event, error) {
		var (
			e    Event
			body string
			hash []byte
		)
		if err := r.Scan(&e.Seq, &e.ProposalID, &e.TaskID, &e.Kind, &e.Actor, &body, &hash, &e.CreatedAt); err != nil {
			return e, err
		}
		var b struct {
			Detail json.RawMessage `json:"detail"`
		}
		if json.Unmarshal([]byte(body), &b) == nil && string(b.Detail) != "{}" {
			e.Detail = b.Detail
		}
		e.CreatedAt, e.Hash = e.CreatedAt.UTC(), hex.EncodeToString(hash)
		return e, nil
	})
}
