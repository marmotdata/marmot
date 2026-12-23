package actions

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// LogFilter narrows the log.
type LogFilter struct {
	Kind   string
	Actor  string
	TaskID string
	Since  time.Time
	Until  time.Time
	// Before keeps the entries before one, to go on from the last of a page.
	Before int64
	Limit  int
}

// mayReadLog is for all of the log at once: it says what everybody asked for and what the catalog said about it.
func mayReadLog(by auth.Principal) error {
	if by == nil || !by.HasPermission("tool", "manage") || !by.HasPermission("assets", "view") {
		return ErrNotAllowed
	}
	return nil
}

// Log returns a page of the whole log, newest first: at most f.Limit entries, up to 100.
func (s *Service) Log(ctx context.Context, by auth.Principal, f LogFilter) ([]Event, error) {
	if err := mayReadLog(by); err != nil {
		return nil, err
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 25
	}
	args, conds := []any{f.Limit}, []string{"true"}
	where := func(cond string, arg any) {
		args = append(args, arg)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if f.Kind != "" {
		where(`e.kind = $%d`, f.Kind)
	}
	if f.Actor != "" {
		where(`e.actor = $%d`, f.Actor)
	}
	if f.TaskID != "" {
		where(`e.task_id::text = $%d`, f.TaskID)
	}
	if !f.Since.IsZero() {
		where(`e.created_at >= $%d`, f.Since)
	}
	if !f.Until.IsZero() {
		where(`e.created_at < $%d`, f.Until)
	}
	if f.Before > 0 {
		where(`e.seq < $%d`, f.Before)
	}
	rows, err := s.db.Query(ctx, `SELECT `+eventColumns+` FROM task_action_events e WHERE `+strings.Join(conds, ` AND `)+` ORDER BY e.seq DESC LIMIT $1`, args...)
	if err != nil {
		return nil, fmt.Errorf("listing the action log: %w", err)
	}
	return collectEvents(rows)
}

// logLine is one line of an export. The last has only Entries and Head, which show that nothing is missing after it.
type logLine struct {
	// Body is exactly what was hashed.
	Body    string `json:"body,omitempty"`
	Prev    string `json:"prev_hash,omitempty"`
	Hash    string `json:"hash,omitempty"`
	Entries *int64 `json:"entries,omitempty"`
	Head    string `json:"head,omitempty"`
}

const exportBatch = 500

// ExportLog writes the whole log to w as it stands now, oldest first, one JSON object to a line, for VerifyExport to check anywhere.
func (s *Service) ExportLog(ctx context.Context, by auth.Principal, w io.Writer) error {
	if err := mayReadLog(by); err != nil {
		return err
	}
	var last int64
	if err := s.db.QueryRow(ctx, `SELECT COALESCE(MAX(seq), 0) FROM task_action_events`).Scan(&last); err != nil {
		return fmt.Errorf("reading the end of the action log: %w", err)
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	var (
		n, seq int64
		head   string
	)
	// Entries never change, so batches show the same log as one read would, and nothing is held open for a slow reader
	for seq < last {
		rows, err := s.db.Query(ctx, `SELECT seq, body, prev_hash, hash FROM task_action_events WHERE seq > $1 AND seq <= $2 ORDER BY seq LIMIT $3`, seq, last, exportBatch)
		if err != nil {
			return fmt.Errorf("reading the action log: %w", err)
		}
		type entry struct {
			seq  int64
			line logLine
		}
		batch, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (e entry, err error) {
			var prev, hash []byte
			err = r.Scan(&e.seq, &e.line.Body, &prev, &hash)
			e.line.Prev, e.line.Hash = hex.EncodeToString(prev), hex.EncodeToString(hash)
			return e, err
		})
		if err != nil {
			return fmt.Errorf("reading the action log: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		for _, e := range batch {
			if err := enc.Encode(e.line); err != nil {
				return err
			}
			n, seq, head = n+1, e.seq, e.line.Hash
		}
	}
	return enc.Encode(logLine{Entries: &n, Head: head})
}

// VerifyExport checks what ExportLog wrote, with no database. noted is as for VerifyLog. It cannot tell whether a change stands where its last entry left it, or whether its receipts are those that were logged: only VerifyLog has them.
func VerifyExport(r io.Reader, noted LogHead) (*LogVerification, error) {
	dec, c := json.NewDecoder(r), newChain(noted)
	for {
		var line logLine
		if err := dec.Decode(&line); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			c.fail(nil, "the export has no last line: it was cut short")
			return c.end(), nil
		} else if err != nil {
			return nil, fmt.Errorf("reading an exported entry: %w", err)
		}
		if line.Entries != nil {
			out := c.end()
			if out.Entries != *line.Entries || out.Head != line.Head {
				c.fail(nil, "its last line is about another log")
			}
			if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
				c.fail(nil, "there is more after its last line")
			}
			return out, nil
		}
		// The body is all an exported entry says of itself, so a row that differs cannot be told here
		var row eventBody
		_ = json.Unmarshal([]byte(line.Body), &row)
		at, _ := time.Parse(time.RFC3339Nano, row.At)
		prev, _ := hex.DecodeString(line.Prev)
		hash, _ := hex.DecodeString(line.Hash)
		c.next(row, line.Body, at, prev, hash)
	}
}
