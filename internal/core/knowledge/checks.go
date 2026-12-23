package knowledge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

// Check is something about the catalog that has to be so for an entry to hold. An entry with one that is false is not given to models.
type Check struct {
	ID string `json:"id"`
	// Statement says in words what is checked.
	Statement string `json:"statement"`
	Condition string `json:"condition" enums:"matches_some,matches_none,field_equals"`
	// SelectorType is what the assets are chosen by, and asset for one asset by its ID.
	SelectorType  string `json:"selector_type" enums:"tag,type,provider,asset"`
	SelectorValue string `json:"selector_value"`
	// Field is the metadata field of field_equals, with a dot between the names of one inside another, and Value what it has to be.
	Field string `json:"field,omitempty"`
	Value string `json:"value,omitempty"`
	// State is unknown until the first look, and while the asset or field of field_equals is not there to compare.
	State string `json:"state" enums:"unknown,true,false"`
	// Found is what the last look found: an asset that matches, or the field's value.
	Found string `json:"found,omitempty"`
	// Since is when it came to be in this state.
	Since         *time.Time `json:"since,omitempty"`
	LastCheckedAt *time.Time `json:"last_checked_at,omitempty"`
	CreatedBy     string     `json:"created_by,omitempty"`
} // @name KnowledgeCheck

// NewCheck is a check to add to an entry.
type NewCheck struct {
	Statement     string `json:"statement" validate:"required" example:"A table is tagged pii"`
	Condition     string `json:"condition" validate:"required" enums:"matches_some,matches_none,field_equals"`
	SelectorType  string `json:"selector_type" validate:"required" enums:"tag,type,provider,asset"`
	SelectorValue string `json:"selector_value" validate:"required"`
	// Field and Value are for field_equals, which is of one asset.
	Field string `json:"field,omitempty"`
	Value string `json:"value,omitempty"`
} // @name KnowledgeCheckInput

// ErrNoCheck is returned for a check the entry does not have.
var ErrNoCheck = errors.New("the entry has no such check")

const (
	matchesSome = "matches_some"
	matchesNone = "matches_none"
	fieldEquals = "field_equals"

	selectorAsset = "asset"

	maxChecks = 10
	// recheck is how old a look may be before one that finds the same is recorded again.
	recheck = "50 minutes"
)

func (s *service) AddCheck(ctx context.Context, assetID string, in NewCheck, by Actor) (*Check, error) {
	if origin.IsAssistant(ctx) {
		return nil, ErrNeedsPerson
	}
	if _, err := s.kindOf(ctx, assetID, false); err != nil {
		return nil, err
	}
	for _, f := range []*string{&in.Statement, &in.SelectorValue, &in.Field, &in.Value} {
		*f = strings.TrimSpace(*f)
		if utf8.RuneCountInString(*f) > maxText || strings.ContainsRune(*f, 0) {
			return nil, invalid("each part of a check must be at most %d characters", maxText)
		}
	}
	if in.Statement == "" || in.SelectorValue == "" {
		return nil, invalid("a check says in words what it checks, and names what to look for")
	}
	switch in.Condition {
	case matchesSome, matchesNone:
		if in.Field != "" || in.Value != "" {
			return nil, invalid("only field_equals has a field and a value")
		}
	case fieldEquals:
		if in.SelectorType != selectorAsset || in.Field == "" {
			return nil, invalid("field_equals needs one asset and a field of it")
		}
	default:
		return nil, invalid("condition must be matches_some, matches_none or field_equals")
	}
	switch in.SelectorType {
	case SelectorTag:
	case SelectorType, SelectorProvider:
		in.SelectorValue = strings.ToLower(in.SelectorValue)
	case selectorAsset:
		found, err := s.repo.AssetTypes(ctx, []string{in.SelectorValue})
		if err != nil {
			return nil, err
		}
		if _, ok := found[in.SelectorValue]; !ok {
			return nil, invalid("no asset has the id %q", in.SelectorValue)
		}
	default:
		return nil, invalid("a check looks for a tag, type, provider or asset")
	}
	c, err := s.repo.AddCheck(ctx, assetID, in, by.Name)
	if err != nil {
		return nil, err
	}
	if err := s.repo.EvaluateChecks(ctx, assetID); err != nil {
		return nil, err
	}
	return s.repo.Check(ctx, assetID, c)
}

func (s *service) RemoveCheck(ctx context.Context, assetID, checkID string) error {
	if origin.IsAssistant(ctx) {
		return ErrNeedsPerson
	}
	if uuid.Validate(checkID) != nil {
		return ErrNoCheck
	}
	return s.repo.RemoveCheck(ctx, assetID, checkID)
}

func (s *service) EvaluateChecks(ctx context.Context, entryID string) error {
	return s.repo.EvaluateChecks(ctx, entryID)
}

func (r *PostgresRepository) AddCheck(ctx context.Context, assetID string, in NewCheck, by string) (string, error) {
	var id string
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		// Locked, so that two at once do not both find room for the last
		var n int
		if err := tx.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM knowledge_checks WHERE entry_id = a.id) FROM assets a WHERE id = $1 FOR UPDATE`, assetID).Scan(&n); err != nil {
			return fmt.Errorf("counting checks: %w", err)
		}
		if n >= maxChecks {
			return invalid("an entry can have at most %d checks", maxChecks)
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO knowledge_checks (entry_id, statement, condition, selector_type, selector_value, field, value, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id::text`,
			assetID, in.Statement, in.Condition, in.SelectorType, in.SelectorValue, in.Field, in.Value, by).Scan(&id); err != nil {
			return fmt.Errorf("adding a check: %w", err)
		}
		return nil
	})
	return id, err
}

func (r *PostgresRepository) RemoveCheck(ctx context.Context, assetID, checkID string) error {
	tag, err := r.db.Exec(ctx, `DELETE FROM knowledge_checks WHERE entry_id = $1 AND id = $2`, assetID, checkID)
	if err != nil {
		return fmt.Errorf("removing a check: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNoCheck
	}
	return nil
}

// checkSQL is a check c as JSON.
const checkSQL = `json_build_object('id', c.id, 'statement', c.statement, 'condition', c.condition, 'selector_type', c.selector_type, 'selector_value', c.selector_value,
	'field', c.field, 'value', c.value, 'state', c.state, 'found', c.found, 'since', c.since, 'last_checked_at', c.last_checked_at, 'created_by', c.created_by)`

func (r *PostgresRepository) Check(ctx context.Context, assetID, checkID string) (*Check, error) {
	var c *Check
	if err := r.db.QueryRow(ctx, `SELECT `+checkSQL+` FROM knowledge_checks c WHERE c.entry_id = $1 AND c.id = $2`, assetID, checkID).Scan(&c); err != nil {
		return nil, fmt.Errorf("reading a check: %w", err)
	}
	return c, nil
}

// EvaluateChecks looks at the checks of an entry, or at all when entryID is empty. One statement does it, so that two servers at once come to the same.
func (r *PostgresRepository) EvaluateChecks(ctx context.Context, entryID string) error {
	if _, err := r.db.Exec(ctx, `
		UPDATE knowledge_checks c
		SET state = n.state, found = n.found, last_checked_at = NOW(), since = CASE WHEN c.state = n.state THEN COALESCE(c.since, NOW()) ELSE NOW() END
		FROM (
			SELECT r.id, left(COALESCE(m.found, ''), 200) AS found,
			       CASE r.condition WHEN 'matches_some' THEN CASE WHEN m.found IS NULL THEN 'false' ELSE 'true' END
			                        WHEN 'matches_none' THEN CASE WHEN m.found IS NULL THEN 'true' ELSE 'false' END
			                        ELSE CASE WHEN m.found IS NULL THEN 'unknown' WHEN m.found = r.value THEN 'true' ELSE 'false' END END AS state
			FROM knowledge_checks r
			LEFT JOIN LATERAL (
				SELECT CASE WHEN r.condition = 'field_equals' THEN COALESCE(m.metadata->>r.field, m.metadata #>> string_to_array(r.field, '.')) ELSE COALESCE(m.name, m.mrn) END AS found
				FROM assets m WHERE NOT m.is_stub AND m.id <> r.entry_id AND `+selectorMatchesSQL+`
				LIMIT 1
			) m ON TRUE
			WHERE $1 = '' OR r.entry_id = $1
		) n
		WHERE n.id = c.id AND (c.state <> n.state OR c.condition = 'field_equals' AND c.found <> n.found OR c.last_checked_at IS NULL OR c.last_checked_at < NOW() - INTERVAL '`+recheck+`')`, entryID); err != nil {
		return fmt.Errorf("evaluating checks: %w", err)
	}
	return nil
}
