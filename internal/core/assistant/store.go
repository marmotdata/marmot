package assistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	faults "github.com/marmotdata/marmot/internal/fault"
)

// Conversation is one person's chat with the assistant.
type Conversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Surface is where it began: web, or a chat platform's name such as slack. Absent for one from before that was kept.
	Surface string `json:"surface,omitempty"`
} // @name AssistantConversation

// Message is one entry the person sees in a conversation. Role is user, assistant, step (a tool the assistant used), action (a change it asked for), navigate (a page it offered), notice (something Marmot itself tells the person, such as that another model carries on), items (things it showed as rows), query (the result of a query it ran) or error.
type Message struct {
	ID        int64           `json:"id"`
	Role      string          `json:"role"`
	Body      json.RawMessage `json:"body" swaggertype:"object"`
	CreatedAt time.Time       `json:"created_at"`
} // @name AssistantMessage

// Action statuses.
const (
	ActionPending   = "pending"
	ActionRunning   = "running"
	ActionDone      = "done"
	ActionFailed    = "failed"
	ActionRejected  = "rejected"
	ActionExpired   = "expired"
	ActionDismissed = "dismissed"
	// ActionWaiting is an action from ExtraTools that waits for someone other than its person, and ActionStale one whose target moved on before it ran, which can be planned again. Neither is stored.
	ActionWaiting = "waiting"
	ActionStale   = "stale"
)

// Action is a change the assistant asked to make, held for its person.
type Action struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	Operation      string `json:"operation"`
	Method         string `json:"method"`
	Path           string `json:"path"`
	// Ref is what the change is known by outside Marmot's API, when it came from a tool beside it. Its method is then TOOL.
	Ref string `json:"ref,omitempty"`
	// Open is set by a tool for a change that waits like any other while the model goes on with the result beside it, such as to ask the person something. Their next message closes it.
	Open bool `json:"-"`
	// Say is what the person reads beside the card when no model writes about it, see Meaner.
	Say string `json:"-"`
	// Page and PageLabel make a button to a page of Marmot rather than a change, when a tool knows where its person can put right what stopped it. The rest is then not read.
	Page      string `json:"-"`
	PageLabel string `json:"-"`
	// Stays is set for a change that is kept outside the conversation: writing a new message leaves it waiting, someone else may decide it, and its status and Details are how it stands there now.
	Stays bool `json:"stays,omitempty"`
	// Details is what its card shows beyond Display. For a change through a plugin's tool, whose operation is run_action, it is the ToolAction that GET /api/v1/actions/{id} answers, for the person looking, without its receipts.
	Details any             `json:"details,omitempty" swaggertype:"object"`
	Body    json.RawMessage `json:"body,omitempty" swaggertype:"object"`
	// Summary is the operation's own description, from the API's spec.
	Summary string `json:"summary"`
	// Reason is what the model said the change is for. It is the model's words, not a fact, and is kept for the record but not shown.
	Reason string `json:"reason"`
	// Display is what the card says, built from the request and what the person could read when it was asked for. Absent on older changes.
	Display *Display `json:"display,omitempty"`
	// Undo is the request that puts the change back, when one allowed request can and the change has run.
	Undo *UndoRequest `json:"undo,omitempty"`
	// UndoneAt is when the person undid the change.
	UndoneAt *time.Time `json:"undone_at,omitempty"`
	// UndoUnknown is set on a change that ran and may have been undone since: Marmot stopped while it was being undone.
	UndoUnknown bool `json:"undo_unknown,omitempty"`
	Destructive bool `json:"destructive"`
	// Status is pending, running, done, failed, rejected, expired or dismissed, and for a change that Stays also waiting, while it waits for someone else, or stale, when its target moved on before it ran.
	Status         string `json:"status"`
	ResponseStatus *int   `json:"response_status,omitempty"`
	// OutcomeUnknown is set on a failed change that may have been made all the same: Marmot stopped while it ran.
	OutcomeUnknown bool       `json:"outcome_unknown,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	ExpiresAt      time.Time  `json:"expires_at"`
	DecidedAt      *time.Time `json:"decided_at,omitempty"`

	userID     string
	toolCallID string
	digest     string
	// undoing is the undo that began and has not ended.
	undoing *UndoRequest
} // @name AssistantAction

// UndoRequest is the request that puts a change back: an allowed operation, checked again when it runs.
type UndoRequest struct {
	Operation  string            `json:"operation"`
	PathParams map[string]string `json:"path_params,omitempty"`
	Query      map[string]any    `json:"query,omitempty"`
	Body       json.RawMessage   `json:"body,omitempty" swaggertype:"object"`
} // @name AssistantUndoRequest

// storedUndo is an undo as it is kept: with when it began while nobody has heard how it ended, and with when it was given up on.
type storedUndo struct {
	UndoRequest
	BeganAt   *time.Time `json:"began_at,omitempty"`
	UnknownAt *time.Time `json:"unknown_at,omitempty"`
}

// held is a tool result waiting to go back to the model with the others from the same reply. A pending one stands for a change not yet decided. One with no call is what became of a change the model went on without, which it reads as words.
type held struct {
	CallID   string `json:"call_id"`
	Content  string `json:"content"`
	IsError  bool   `json:"is_error,omitempty"`
	ActionID string `json:"action_id,omitempty"`
	Pending  bool   `json:"pending,omitempty"`
	// Decided is set for what came of a change that was decided on while the model waited, which it hears of for the first time.
	Decided bool `json:"decided,omitempty"`
	// From is where Content came from. One stored before Marmot kept it is untraced.
	From label `json:"from,omitzero"`
}

func (h held) result() modelconn.Result {
	return modelconn.Result{ToolResult: llm.ToolResult{CallID: h.CallID, Content: h.Content, IsError: h.IsError}, From: sensitivity.Origin(h.From)}
}

// Usage is what the assistant used on the instance, for its budget.
type Usage struct {
	TurnsToday      int64 `json:"turns_today"`
	TokensThisMonth int64 `json:"tokens_this_month"`
}

type store struct {
	db *pgxpool.Pool
}

// errBusy means another turn of the conversation is running.
var errBusy = errors.New("the conversation is busy")

func (s *store) createConversation(ctx context.Context, userID, title, nonce, surface string, now time.Time) (*Conversation, error) {
	c := &Conversation{Title: title, Surface: surface}
	err := s.db.QueryRow(ctx, `
		INSERT INTO assistant_conversations (user_id, title, nonce, created_at, updated_at, surface) VALUES ($1, $2, $3, $4, $4, $5)
		RETURNING id::text, created_at, updated_at`, userID, title, nonce, now, surface).Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("creating a conversation: %w", err)
	}
	return c, nil
}

// conversation returns the person's conversation, or ErrNotFound when it is not theirs.
func (s *store) conversation(ctx context.Context, userID, id string) (*Conversation, error) {
	c := &Conversation{}
	err := s.db.QueryRow(ctx, `
		SELECT id::text, title, created_at, updated_at, surface FROM assistant_conversations
		WHERE id::text = $1 AND user_id = $2`, id, userID).Scan(&c.ID, &c.Title, &c.CreatedAt, &c.UpdatedAt, &c.Surface)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading a conversation: %w", err)
	}
	return c, nil
}

func (s *store) listConversations(ctx context.Context, userID string, limit, offset int) ([]*Conversation, int, error) {
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM assistant_conversations WHERE user_id = $1`, userID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting conversations: %w", err)
	}
	rows, err := s.db.Query(ctx, `
		SELECT id::text, title, created_at, updated_at, surface FROM assistant_conversations
		WHERE user_id = $1 ORDER BY updated_at DESC, id LIMIT $2 OFFSET $3`, userID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("listing conversations: %w", err)
	}
	defer rows.Close()
	out := []*Conversation{}
	for rows.Next() {
		c := &Conversation{}
		if err := rows.Scan(&c.ID, &c.Title, &c.CreatedAt, &c.UpdatedAt, &c.Surface); err != nil {
			return nil, 0, fmt.Errorf("reading a conversation: %w", err)
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}

func (s *store) renameConversation(ctx context.Context, userID, id, title string) error {
	tag, err := s.db.Exec(ctx, `UPDATE assistant_conversations SET title = $3 WHERE id::text = $1 AND user_id = $2`, id, userID, title)
	if err != nil {
		return fmt.Errorf("renaming a conversation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *store) deleteConversation(ctx context.Context, userID, id string) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM assistant_conversations WHERE id::text = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return fmt.Errorf("deleting a conversation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// deleteAllConversations removes every one of the person's conversations but those a turn is running in, and returns how many went.
func (s *store) deleteAllConversations(ctx context.Context, userID string, now time.Time) (int64, error) {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM assistant_conversations
		WHERE user_id = $1 AND (busy_until IS NULL OR busy_until < $2)`, userID, now)
	if err != nil {
		return 0, fmt.Errorf("deleting conversations: %w", err)
	}
	return tag.RowsAffected(), nil
}

// deleteStale removes conversations nobody has written in since before, except those a turn is running in, and returns how many went.
func (s *store) deleteStale(ctx context.Context, before, now time.Time) (int64, error) {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM assistant_conversations
		WHERE updated_at < $1 AND (busy_until IS NULL OR busy_until < $2)`, before, now)
	if err != nil {
		return 0, fmt.Errorf("deleting old conversations: %w", err)
	}
	return tag.RowsAffected(), nil
}

// claimed is a conversation's model state, held by one turn.
type claimed struct {
	history json.RawMessage
	held    []held
	// decided are the calls whose changes were decided on for this turn.
	decided []string
	nonce   string
	// read is where the results in history came from. One that is not among them was stored before that was kept, or is judged once and for all.
	read []readFrom
	// holds is what the conversation holds, which only ever gets worse.
	holds sensitivity.Held
	// token is this claim's; only it can release the conversation.
	token string
	// kept lasts as long as the claim is kept up, which letGo ends.
	kept  context.Context
	letGo context.CancelFunc
}

// waitsOn reports whether the model is held up by an action, rather than having gone on without it.
func (c *claimed) waitsOn(actionID string) bool {
	return slices.ContainsFunc(c.held, func(h held) bool { return h.ActionID == actionID && h.Pending })
}

// errLostClaim means a turn ran past its claim and another took the conversation, so what it would save is dropped.
var errLostClaim = errors.New("the conversation was claimed by a later turn")

// A claim is kept up while its process lives, so the conversation of one that was killed is free again a claimFor after. It is shorter than a chat thread is held for, so a message that is let into a thread never meets it.
const (
	claimFor  = time.Minute
	claimStep = 20 * time.Second
)

// claim marks the conversation busy until it is released, or until until at the latest, unless a live turn holds it, and returns its model state.
func (s *store) claim(ctx context.Context, userID, id string, now, until time.Time) (*claimed, error) {
	token, err := newSecret()
	if err != nil {
		return nil, err
	}
	c := claimed{token: token}
	var heldRaw, readRaw []byte
	err = s.db.QueryRow(ctx, `
		UPDATE assistant_conversations SET busy_until = $4, busy_token = $5
		WHERE id::text = $1 AND user_id = $2 AND (busy_until IS NULL OR busy_until < $3)
		RETURNING history, held, nonce, held_class, held_why, read_from`, id, userID, now, earlier(now.Add(claimFor), until), token).Scan(&c.history, &heldRaw, &c.nonce, &c.holds.Class, &c.holds.Why, &readRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, gerr := s.conversation(ctx, userID, id); gerr != nil {
			return nil, gerr
		}
		return nil, errBusy
	}
	if err != nil {
		return nil, fmt.Errorf("claiming a conversation: %w", err)
	}
	if err := json.Unmarshal(heldRaw, &c.held); err != nil {
		return nil, fmt.Errorf("reading held results: %w", err)
	}
	if err := json.Unmarshal(readRaw, &c.read); err != nil {
		return nil, fmt.Errorf("reading where the results in a conversation came from: %w", err)
	}
	if c.holds.Class == "" && len(c.held) == 0 && slices.Contains([]string{"", "[]"}, string(bytes.TrimSpace(c.history))) {
		c.holds.Class = sensitivity.Clean
	}
	c.holds.Class = c.holds.Class.Known()
	c.kept, c.letGo = context.WithDeadline(context.WithoutCancel(ctx), time.Now().Add(until.Sub(now)))
	go s.keepClaim(c.kept, id, token, now, until, claimStep)
	return &c, nil
}

// keepClaim keeps a claim up until ctx ends or a later turn has the conversation.
func (s *store) keepClaim(ctx context.Context, id, token string, from, until time.Time, step time.Duration) {
	began := time.Now()
	tick := time.NewTicker(step)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		// A database that is away for a moment is asked again at the next step
		stepCtx, cancel := context.WithTimeout(ctx, claimStep)
		var tag pgconn.CommandTag
		err := faults.Try(faults.About{"conversation_id": id}, "Keeping a conversation for its turn failed", func() (err error) {
			tag, err = s.db.Exec(stepCtx, `UPDATE assistant_conversations SET busy_until = $3 WHERE id::text = $1 AND busy_token = $2`,
				id, token, earlier(from.Add(time.Since(began)+claimFor), until))
			return err
		})
		cancel()
		if err == nil && tag.RowsAffected() == 0 {
			return
		}
	}
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// release saves the model's history and held results and frees the conversation for the next turn, if this claim still holds it.
func (s *store) release(ctx context.Context, id string, c *claimed, history json.RawMessage, h []held, now time.Time) error {
	c.letGo()
	if h == nil {
		h = []held{}
	}
	heldRaw, err := json.Marshal(h)
	if err != nil {
		return fmt.Errorf("writing held results: %w", err)
	}
	readRaw, err := json.Marshal(append([]readFrom{}, c.read...))
	if err != nil {
		return fmt.Errorf("writing where the results in a conversation came from: %w", err)
	}
	if len(history) == 0 {
		history = json.RawMessage("[]")
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE assistant_conversations SET history = $2, held = $3, nonce = $6, held_class = $7, held_why = $8, read_from = $9, busy_until = NULL, busy_token = NULL, updated_at = $4
		WHERE id::text = $1 AND busy_token = $5`, id, history, heldRaw, now, c.token, c.nonce, c.holds.Class.Known(), c.holds.Why, readRaw)
	if err != nil {
		return fmt.Errorf("saving a conversation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errLostClaim
	}
	return nil
}

func (s *store) addMessage(ctx context.Context, conversationID, role string, body any, now time.Time) (*Message, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("writing a message: %w", err)
	}
	m := &Message{Role: role, Body: raw, CreatedAt: now}
	if err := s.db.QueryRow(ctx, `
		INSERT INTO assistant_messages (conversation_id, role, body, created_at) VALUES ($1, $2, $3, $4)
		RETURNING id`, conversationID, role, raw, now).Scan(&m.ID); err != nil {
		return nil, fmt.Errorf("saving a message: %w", err)
	}
	return m, nil
}

// maxMessages bounds how much of a conversation is read back at once.
const maxMessages = 500

func (s *store) messages(ctx context.Context, conversationID string) ([]*Message, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, role, body, created_at FROM (
			SELECT id, role, body, created_at FROM assistant_messages
			WHERE conversation_id::text = $1 ORDER BY id DESC LIMIT $2
		) recent ORDER BY id`, conversationID, maxMessages)
	if err != nil {
		return nil, fmt.Errorf("reading messages: %w", err)
	}
	defer rows.Close()
	out := []*Message{}
	for rows.Next() {
		m := &Message{}
		if err := rows.Scan(&m.ID, &m.Role, &m.Body, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("reading a message: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// connectionRef is what a turn keeps of the connection it runs on. A connection from the configuration has no time of its last edit, as it is only in memory, so its id carries a digest of where it points and a restart with another address shows. The digest keeps the address itself out of the database.
func connectionRef(conn modelconn.Connection) string {
	if !conn.ReadOnly {
		return conn.ID
	}
	sum := sha256.Sum256([]byte(string(conn.Protocol) + "\n" + conn.BaseURL))
	return conn.ID + "#" + hex.EncodeToString(sum[:8])
}

// sameConnection reports whether a turn's stored connection is conn as it is now. A turn stored without a digest is compared by its id alone.
func sameConnection(stored string, conn modelconn.Connection) bool {
	return stored == connectionRef(conn) || stored == conn.ID
}

// startTurn records the turn id, or that it goes on with another model when it is there already.
func (s *store) startTurn(ctx context.Context, id, conversationID, userID, model string, conn modelconn.Connection, now time.Time) error {
	if _, err := s.db.Exec(ctx, `
		INSERT INTO assistant_turns (id, conversation_id, user_id, model, connection_id, connection_name, started_at) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (id) DO UPDATE SET model = EXCLUDED.model, connection_id = EXCLUDED.connection_id, connection_name = EXCLUDED.connection_name`, id, conversationID, userID, model, connectionRef(conn), conn.Name, now); err != nil {
		return fmt.Errorf("starting a turn: %w", err)
	}
	return nil
}

// movedModel reports whether the conversation's last answered turn ran on another connection or model. When it cannot tell it says no, and the history is sent as it is.
func (s *store) movedModel(ctx context.Context, conversationID string, conn modelconn.Connection, model string) bool {
	var lastConn, lastModel string
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE(connection_id, ''), model FROM assistant_turns
		WHERE conversation_id::text = $1 AND steps > 0 ORDER BY started_at DESC LIMIT 1`, conversationID).Scan(&lastConn, &lastModel)
	return err == nil && (!sameConnection(lastConn, conn) || lastModel != model)
}

// movedConnection reports whether the conversation now runs on another connection than its last turn did, whether or not that turn was answered. A connection edited since counts too, since the edit may have pointed it at another provider, and so does one from the configuration that now has another address or protocol.
func (s *store) movedConnection(ctx context.Context, conversationID string, conn modelconn.Connection) (bool, error) {
	var last string
	var at time.Time
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE(connection_id, ''), started_at FROM assistant_turns
		WHERE conversation_id::text = $1 ORDER BY started_at DESC LIMIT 1`, conversationID).Scan(&last, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading a conversation's last turn: %w", err)
	}
	return !sameConnection(last, conn) || conn.UpdatedAt.After(at), nil
}

// hasWithheld reports whether a conversation shows the result of a query that its model was refused.
func (s *store) hasWithheld(ctx context.Context, conversationID string) (bool, error) {
	var found bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM assistant_messages WHERE conversation_id::text = $1 AND role = 'query' AND body->>'withheld' = 'true')`, conversationID).Scan(&found); err != nil {
		return false, fmt.Errorf("reading which results of a conversation were withheld: %w", err)
	}
	return found, nil
}

// addUsage counts one model call, as soon as it is answered, so a turn that is cut off still counts.
func (s *store) addUsage(ctx context.Context, turnID string, in, out, cacheRead, cacheWrite int64) error {
	if _, err := s.db.Exec(ctx, `
		UPDATE assistant_turns SET steps = steps + 1, input_tokens = input_tokens + $2, output_tokens = output_tokens + $3,
			cache_read_tokens = cache_read_tokens + $4, cache_write_tokens = cache_write_tokens + $5
		WHERE id::text = $1`, turnID, in, out, cacheRead, cacheWrite); err != nil {
		return fmt.Errorf("counting a turn's usage: %w", err)
	}
	return nil
}

func (s *store) finishTurn(ctx context.Context, turnID, status string, now time.Time) error {
	if _, err := s.db.Exec(ctx, `UPDATE assistant_turns SET status = $2, finished_at = $3 WHERE id::text = $1`, turnID, status, now); err != nil {
		return fmt.Errorf("finishing a turn: %w", err)
	}
	return nil
}

// usage counts the instance's turns since the start of the day and tokens since the start of the month, both UTC.
func (s *store) usage(ctx context.Context, now time.Time) (Usage, error) {
	now = now.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	var u Usage
	if err := s.db.QueryRow(ctx, `
		SELECT COUNT(*) FILTER (WHERE started_at >= $1),
		       COALESCE(SUM(input_tokens + output_tokens), 0)
		FROM assistant_turns WHERE started_at >= $2`, day, month).Scan(&u.TurnsToday, &u.TokensThisMonth); err != nil {
		return Usage{}, fmt.Errorf("reading the assistant's usage: %w", err)
	}
	return u, nil
}

func (s *store) addAction(ctx context.Context, a *Action) error {
	var body any
	if len(a.Body) > 0 {
		body = string(a.Body)
	}
	if err := s.db.QueryRow(ctx, `
		INSERT INTO assistant_actions (conversation_id, user_id, tool_call_id, operation, method, path, body, summary, reason,
			destructive, digest, status, created_at, expires_at, display, undo)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'pending', $12, $13, $14, $15)
		RETURNING id::text`,
		a.ConversationID, a.userID, a.toolCallID, a.Operation, a.Method, a.Path, body, a.Summary, a.Reason,
		a.Destructive, a.digest, a.CreatedAt, a.ExpiresAt, storedDisplayOf(a), jsonOrNil(a.Undo)).Scan(&a.ID); err != nil {
		return fmt.Errorf("saving an action: %w", err)
	}
	a.Status = ActionPending
	return nil
}

// storedDisplay is the display column: the card's words, and with them whether the action Stays.
type storedDisplay struct {
	*Display
	Stays bool `json:"stays,omitempty"`
}

func storedDisplayOf(a *Action) any {
	if a.Display == nil && !a.Stays {
		return nil
	}
	return jsonOrNil(&storedDisplay{Display: a.Display, Stays: a.Stays})
}

const actionColumns = `id::text, conversation_id::text, user_id::text, tool_call_id, operation, method, path, body, summary, reason,
	destructive, digest, status, response_status, created_at, expires_at, decided_at, display, undo, undone_at`

func scanAction(row pgx.Row) (*Action, error) {
	a := &Action{}
	var body, display, undo []byte
	if err := row.Scan(&a.ID, &a.ConversationID, &a.userID, &a.toolCallID, &a.Operation, &a.Method, &a.Path, &body,
		&a.Summary, &a.Reason, &a.Destructive, &a.digest, &a.Status, &a.ResponseStatus, &a.CreatedAt, &a.ExpiresAt, &a.DecidedAt,
		&display, &undo, &a.UndoneAt); err != nil {
		return nil, err
	}
	if len(body) > 0 {
		a.Body = body
	}
	if a.Method == methodTool {
		a.Ref = a.Path
	}
	if len(display) > 0 {
		var d storedDisplay
		if err := json.Unmarshal(display, &d); err == nil {
			a.Display, a.Stays = d.Display, d.Stays
		}
	}
	a.OutcomeUnknown = a.Status == ActionFailed && a.ResponseStatus == nil && !a.Stays
	if len(undo) > 0 {
		var u storedUndo
		if err := json.Unmarshal(undo, &u); err == nil {
			if u.BeganAt == nil {
				a.Undo = &u.UndoRequest
			} else {
				// One that has begun is not offered again
				a.undoing = &u.UndoRequest
			}
		}
		a.UndoUnknown = u.UnknownAt != nil && a.UndoneAt == nil
	}
	return a, nil
}

// action returns the person's action, or ErrNotFound when it is not theirs.
func (s *store) action(ctx context.Context, userID, id string) (*Action, error) {
	a, err := scanAction(s.db.QueryRow(ctx, `SELECT `+actionColumns+` FROM assistant_actions WHERE id::text = $1 AND user_id = $2`, id, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading an action: %w", err)
	}
	return a, nil
}

func (s *store) actions(ctx context.Context, conversationID string) ([]*Action, error) {
	rows, err := s.db.Query(ctx, `SELECT `+actionColumns+` FROM assistant_actions WHERE conversation_id::text = $1 ORDER BY created_at, id`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("listing actions: %w", err)
	}
	defer rows.Close()
	out := []*Action{}
	for rows.Next() {
		a, err := scanAction(rows)
		if err != nil {
			return nil, fmt.Errorf("reading an action: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// decide moves a pending action to status, once: a second decision finds it no longer pending and changes nothing.
func (s *store) decide(ctx context.Context, id, status string, now time.Time) (bool, error) {
	tag, err := s.db.Exec(ctx, `
		UPDATE assistant_actions SET status = $2, decided_at = $3
		WHERE id::text = $1 AND status = 'pending' AND expires_at > $3`, id, status, now)
	if err != nil {
		return false, fmt.Errorf("deciding an action: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *store) finishAction(ctx context.Context, id, status string, responseStatus int) error {
	if _, err := s.db.Exec(ctx, `UPDATE assistant_actions SET status = $2, response_status = $3 WHERE id::text = $1`, id, status, responseStatus); err != nil {
		return fmt.Errorf("recording an action's result: %w", err)
	}
	return nil
}

// reopen puts a change back to waiting for a decision, when the one just made did not take effect.
func (s *store) reopen(ctx context.Context, id string) error {
	if _, err := s.db.Exec(ctx, `UPDATE assistant_actions SET status = 'pending', decided_at = NULL WHERE id::text = $1 AND status IN ('running', 'rejected')`, id); err != nil {
		return fmt.Errorf("reopening an action: %w", err)
	}
	return nil
}

// setTold records what the model has heard of an action that Stays.
func (s *store) setTold(ctx context.Context, id, status string, decidedAt, undoneAt *time.Time) error {
	if _, err := s.db.Exec(ctx, `UPDATE assistant_actions SET status = $2, decided_at = $3, undone_at = $4 WHERE id::text = $1`, id, status, decidedAt, undoneAt); err != nil {
		return fmt.Errorf("recording what was said of an action: %w", err)
	}
	return nil
}

// setUndo records that a change that ran can be undone.
func (s *store) setUndo(ctx context.Context, id string, undo *UndoRequest) error {
	if _, err := s.db.Exec(ctx, `UPDATE assistant_actions SET undo = $2 WHERE id::text = $1`, id, jsonOrNil(undo)); err != nil {
		return fmt.Errorf("recording an undo: %w", err)
	}
	return nil
}

// beginUndo records that a change is being undone, once: a change that has not run, has no undo, is being undone or was undone is left as it is.
func (s *store) beginUndo(ctx context.Context, id string, now time.Time) (bool, error) {
	tag, err := s.db.Exec(ctx, `
		UPDATE assistant_actions SET undo = undo || jsonb_build_object('began_at', $2::timestamptz)
		WHERE id::text = $1 AND status = 'done' AND undo IS NOT NULL AND NOT undo ? 'began_at' AND undone_at IS NULL`, id, now)
	if err != nil {
		return false, fmt.Errorf("undoing an action: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// undoneSince are the changes of a conversation the person undid since its last turn began, those whose undo nobody knows the end of among them.
func (s *store) undoneSince(ctx context.Context, conversationID string) ([]*Action, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+actionColumns+`
		FROM assistant_actions, LATERAL (SELECT COALESCE(undone_at, (undo->>'unknown_at')::timestamptz) AS at) ended
		WHERE conversation_id::text = $1
			AND ended.at >= (SELECT max(started_at) FROM assistant_turns WHERE conversation_id::text = $1)
		ORDER BY ended.at`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("reading undone changes: %w", err)
	}
	undone, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*Action, error) { return scanAction(row) })
	if err != nil {
		return nil, fmt.Errorf("reading undone changes: %w", err)
	}
	return undone, nil
}

// endUndo records that an undo that began was made.
func (s *store) endUndo(ctx context.Context, id string, now time.Time) error {
	if _, err := s.db.Exec(ctx, `UPDATE assistant_actions SET undone_at = $2, undo = undo - 'began_at' - 'unknown_at' WHERE id::text = $1`, id, now); err != nil {
		return fmt.Errorf("recording an undo: %w", err)
	}
	return nil
}

// clearUndo takes back beginUndo when the undo did not run.
func (s *store) clearUndo(ctx context.Context, id string) error {
	if _, err := s.db.Exec(ctx, `UPDATE assistant_actions SET undo = undo - 'began_at' WHERE id::text = $1`, id); err != nil {
		return fmt.Errorf("clearing an undo: %w", err)
	}
	return nil
}

// closePending ends every undecided action of a conversation as status: expired when its time ran out, dismissed when the person moved on. Those that Stay are not the conversation's to end.
func (s *store) closePending(ctx context.Context, conversationID, status string, now time.Time) error {
	if _, err := s.db.Exec(ctx, `
		UPDATE assistant_actions SET status = $2, decided_at = $3
		WHERE conversation_id::text = $1 AND status = 'pending' AND NOT COALESCE((display->>'stays')::boolean, false)`, conversationID, status, now); err != nil {
		return fmt.Errorf("closing actions: %w", err)
	}
	return nil
}

func (s *store) event(ctx context.Context, userID, conversationID, actionID, kind string, detail map[string]any, now time.Time) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("writing an event: %w", err)
	}
	var conv, action any
	if conversationID != "" {
		conv = conversationID
	}
	if actionID != "" {
		action = actionID
	}
	if _, err := s.db.Exec(ctx, `
		INSERT INTO assistant_events (user_id, conversation_id, action_id, kind, detail, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, userID, conv, action, kind, raw, now); err != nil {
		return fmt.Errorf("recording an event: %w", err)
	}
	return nil
}

// jsonOrNil is v as JSON for a JSONB column, or NULL when v is nil.
func jsonOrNil[T any](v *T) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return string(b)
}
