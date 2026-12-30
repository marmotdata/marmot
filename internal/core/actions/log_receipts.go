package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// A runner signs what it did, and that receipt is kept with the change and not in the log. The entry that records it has its hash, so one that is swapped or removed later shows.
const (
	planReceiptKey = "plan_receipt_sha256"
	receiptKey     = "receipt_sha256"
)

// receiptHash is the hash of a receipt whatever way the database writes its JSON, empty for none.
func receiptHash(receipt []byte) string {
	if len(receipt) == 0 {
		return ""
	}
	v, err := decodeJSON(receipt)
	if err != nil {
		return "unreadable"
	}
	data, err := json.Marshal(v)
	if err != nil {
		return "unreadable"
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// receiptsLogged is the hashes that the last entries about each change give for its two receipts. An entry written before they were kept gives none, and then there is nothing to compare.
type receiptsLogged map[string]*struct{ plan, ran *string }

func (l receiptsLogged) note(row eventBody, body string) {
	left, ok := leftAt[row.Kind]
	if row.ProposalID == "" || !ok {
		return
	}
	var b struct {
		Detail struct {
			Plan *string `json:"plan_receipt_sha256"`
			Ran  *string `json:"receipt_sha256"`
		} `json:"detail"`
	}
	// One that does not parse has broken the chain already
	_ = json.Unmarshal([]byte(body), &b)
	r := l[row.ProposalID]
	if r == nil {
		r = &struct{ plan, ran *string }{}
		l[row.ProposalID] = r
	}
	switch {
	case row.Kind == EventProposed || row.Kind == EventUndoProposed || row.Kind == EventReplanned:
		r.plan, r.ran = b.Detail.Plan, nil
	case left == StatusSucceeded || left == StatusFailed || left == StatusStale || left == StatusRefused:
		r.ran = b.Detail.Ran
	}
}

// swapped describes a change whose receipts are not those that were logged, or returns nothing.
func (l receiptsLogged) swapped(ctx context.Context, q Queryer) (string, error) {
	rows, err := q.Query(ctx, `SELECT id::text, plan_receipt, execute_receipt FROM task_action_proposals ORDER BY proposed_at, id`)
	if err != nil {
		return "", fmt.Errorf("reading the receipts of changes: %w", err)
	}
	var (
		id, problem string
		plan, ran   []byte
	)
	_, err = pgx.ForEachRow(rows, []any{&id, &plan, &ran}, func() error {
		r := l[id]
		switch {
		case r == nil || problem != "":
		case r.plan != nil && *r.plan != receiptHash(plan):
			problem = fmt.Sprintf("the receipt for the plan of change %s is not the one that was logged", id)
		case r.ran != nil && *r.ran != receiptHash(ran):
			problem = fmt.Sprintf("the receipt for change %s is not the one that was logged", id)
		}
		plan, ran = nil, nil
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("reading the receipts of changes: %w", err)
	}
	return problem, nil
}
