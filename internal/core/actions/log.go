package actions

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// The action log is every state change, approval and refusal, in one chain per instance. Each entry's hash covers the hash before it and the entry's body, which is stored exactly as it was hashed, so editing, reordering or removing an entry breaks the chain from there on. Removing the last entries leaves a chain that still holds, which is why VerifyLog also compares every change with its last entry and takes a head noted earlier. The database refuses updates, deletes and TRUNCATE too, until someone who owns the table lifts that.
//
// The hashes have no key, so whoever can write to the table can add an entry that verifies, or rebuild the whole chain and the changes with it. Only a head kept outside the database catches a rebuilt chain, and nothing here catches a forged entry at its end.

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
	EventPathRefused          = "path_refused"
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
	EventRuleSet              = "rule_set"
	EventRuleRevoked          = "rule_revoked"
	EventRuleApplied          = "rule_applied"
	EventFollowUpOpened       = "follow_up_opened"
	EventFollowUpDone         = "follow_up_done"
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
	// BrokenAt is the first entry that does not verify, unset when the entries hold and it is what they should cover that does not. Problem says why.
	BrokenAt *int64 `json:"broken_at,omitempty"`
	Problem  string `json:"problem,omitempty"`
}

// LogHead is the length and last hash of the log at some moment, as LogVerification gave them then, kept somewhere other than this database.
type LogHead struct {
	Entries int64
	Head    string
}

// VerifyLog checks every entry of the action log: no gaps, each previous hash the hash before it, each hash over its body and each body saying what its row says. It then checks that every change stands where its last entry left it, which shows entries removed from the end, and that the log still holds the entry noted ends with, unless noted is zero. The package's comment on the log says what this does not show.
func (s *Service) VerifyLog(ctx context.Context, noted LogHead) (*LogVerification, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // nothing was written
	return verifyLog(ctx, tx, noted)
}

// verifyLog reads through q, which must see one moment throughout.
func verifyLog(ctx context.Context, q Queryer, noted LogHead) (*LogVerification, error) {
	rows, err := q.Query(ctx, `
		SELECT seq, COALESCE(proposal_id::text, ''), COALESCE(task_id::text, ''), kind, actor, body, prev_hash, hash, created_at
		FROM task_action_events ORDER BY seq`)
	if err != nil {
		return nil, fmt.Errorf("reading the action log: %w", err)
	}
	defer rows.Close()
	c, receipts := newChain(noted), receiptsLogged{}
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
		c.next(row, body, at, prevHash, hash)
		receipts.note(row, body)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := c.end()
	if !out.Valid {
		return out, nil
	}
	for _, check := range []func(context.Context, Queryer) (string, error){unlogged, receipts.swapped} {
		problem, err := check(ctx, q)
		if err != nil {
			return nil, err
		}
		if problem != "" {
			out.Valid, out.Problem = false, problem
			break
		}
	}
	return out, nil
}

// chain checks entries one after the other.
type chain struct {
	noted LogHead
	out   LogVerification
	prev  []byte
	want  int64
}

func newChain(noted LogHead) *chain {
	return &chain{noted: noted, out: LogVerification{Valid: true}, prev: genesisHash, want: 1}
}

// fail keeps the first problem only.
func (c *chain) fail(at *int64, problem string) {
	if c.out.Valid {
		c.out.Valid, c.out.BrokenAt, c.out.Problem = false, at, problem
	}
}

func (c *chain) next(row eventBody, body string, at time.Time, prevHash, hash []byte) {
	c.out.Entries++
	if problem := checkEntry(row, body, at, c.want, c.prev, prevHash, hash); problem != "" {
		c.fail(&row.Seq, problem)
	}
	if row.Seq == c.noted.Entries && hex.EncodeToString(hash) != c.noted.Head {
		c.fail(&row.Seq, "it is not the entry that was noted there: the log was rebuilt")
	}
	c.prev, c.want = hash, row.Seq+1
}

func (c *chain) end() *LogVerification {
	if c.out.Entries > 0 {
		c.out.Head = hex.EncodeToString(c.prev)
	}
	if c.out.Entries < c.noted.Entries {
		c.fail(nil, fmt.Sprintf("the log has %d entries and had %d: entries were removed from its end", c.out.Entries, c.noted.Entries))
	}
	return &c.out
}

// leftAt is the status each entry leaves its change in. An entry that is not here changes no status.
var leftAt = map[string]string{
	EventProposed: StatusPending, EventUndoProposed: StatusPending, EventReplanned: StatusPending, EventApprovalWindowClosed: StatusPending,
	EventApprovalOpened: StatusApproving, EventApproved: StatusApproving,
	EventExecuting: StatusExecuting, EventRanWithoutApproval: StatusExecuting,
	EventSucceeded: StatusSucceeded, EventFailed: StatusFailed, EventStale: StatusStale, EventRefused: StatusRefused,
	EventRejected: StatusRejected, EventExpired: StatusExpired, EventUndone: StatusUndone,
}

// unlogged describes a change whose status its last entry does not account for, or returns nothing.
func unlogged(ctx context.Context, q Queryer) (string, error) {
	var id, st, last string
	kinds := slices.Sorted(maps.Keys(leftAt))
	left := make([]string, 0, len(kinds))
	for _, k := range kinds {
		left = append(left, leftAt[k])
	}
	err := q.QueryRow(ctx, `
		WITH kinds AS (SELECT * FROM unnest($1::text[], $2::text[]) k(kind, status)),
			last AS (SELECT DISTINCT ON (e.proposal_id) e.proposal_id, e.kind, k.status FROM task_action_events e JOIN kinds k ON k.kind = e.kind
				WHERE e.proposal_id IS NOT NULL ORDER BY e.proposal_id, e.seq DESC)
		SELECT p.id::text, p.status, COALESCE(l.kind, '') FROM task_action_proposals p LEFT JOIN last l ON l.proposal_id = p.id
		WHERE l.status IS DISTINCT FROM p.status ORDER BY p.proposed_at, p.id LIMIT 1`, kinds, left).Scan(&id, &st, &last)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("comparing changes with their log entries: %w", err)
	case last == "":
		return fmt.Sprintf("change %s is %s and the log has nothing about it: entries are missing", id, st), nil
	}
	return fmt.Sprintf("change %s is %s and its last entry is %s: entries are missing or it was changed outside Marmot", id, st, last), nil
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
	rows, err := s.db.Query(ctx, `SELECT `+eventColumns+` FROM task_action_events e WHERE e.proposal_id = $1 ORDER BY e.seq LIMIT 500`, id)
	if err != nil {
		return nil, fmt.Errorf("listing action events: %w", err)
	}
	out, err := collectEvents(rows)
	return shownTo(out, by.HasPermission("assets", "view")), err
}

// fromCatalog is what an entry holds that was read from the catalog.
var fromCatalog = []string{"path_evidence", "target_mrn", "for_target"}

// shownTo leaves what the catalog said out of entries for someone who may not view assets.
func shownTo(es []Event, assets bool) []Event {
	for i, e := range es {
		var detail map[string]json.RawMessage
		if assets || json.Unmarshal(e.Detail, &detail) != nil {
			continue
		}
		n := len(detail)
		for _, k := range fromCatalog {
			delete(detail, k)
		}
		if e.Kind == EventPathRefused {
			// It names the repository the catalog says defines the asset
			delete(detail, "reason")
		}
		if len(detail) == n {
			continue
		}
		if data, err := json.Marshal(detail); err == nil {
			es[i].Detail = data
		}
	}
	return es
}

// EventsForTask returns a page of what the log holds about one task, newest first, and how many entries there are: at most limit, up to 100, after skipping offset. Whoever may read the task and admins get all of it, with the reads and the refused requests that became no change. Anyone else gets the entries of the changes they may see.
func (s *Service) EventsForTask(ctx context.Context, by auth.Principal, taskID string, limit, offset int) ([]Event, int, error) {
	v, err := s.viewerOf(ctx, by)
	if err != nil {
		return nil, 0, err
	}
	if uuid.Validate(taskID) != nil {
		return nil, 0, errors.New("a task's log needs the task's id")
	}
	all := v.admin
	if !all {
		if all, err = s.mayReadTask(ctx, by, taskID); err != nil {
			return nil, 0, err
		}
	}
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	where, args := `WHERE e.task_id = $1`, []any{taskID}
	if !all {
		seen, seenArgs, err := s.where(ctx, v, Filter{TaskID: taskID})
		if err != nil {
			return nil, 0, err
		}
		seenArgs = append(seenArgs, taskID)
		args = seenArgs
		where = fmt.Sprintf(`WHERE e.task_id = $%d AND e.proposal_id IN (SELECT p.id FROM task_action_proposals p %s)`, len(args), seen)
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM task_action_events e `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting action events: %w", err)
	}
	n := len(args)
	rows, err := s.db.Query(ctx, `SELECT `+eventColumns+` FROM task_action_events e `+where+fmt.Sprintf(` ORDER BY e.seq DESC LIMIT $%d OFFSET $%d`, n+1, n+2), append(args, limit, max(offset, 0))...)
	if err != nil {
		return nil, 0, fmt.Errorf("listing action events: %w", err)
	}
	out, err := collectEvents(rows)
	return shownTo(out, v.assets), total, err
}

const eventColumns = `e.seq, COALESCE(e.proposal_id::text, ''), COALESCE(e.task_id::text, ''), e.kind, e.actor, e.body, e.hash, e.created_at`

func collectEvents(rows pgx.Rows) ([]Event, error) {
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
