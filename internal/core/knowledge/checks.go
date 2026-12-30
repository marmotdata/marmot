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

func (s *service) RemoveCheck(ctx context.Context, assetID, checkID string, by Actor) error {
	if origin.IsAssistant(ctx) {
		return ErrNeedsPerson
	}
	if uuid.Validate(checkID) != nil {
		return ErrNoCheck
	}
	return s.repo.RemoveCheck(ctx, assetID, checkID, by)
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
			INSERT INTO knowledge_checks (entry_id, statement, condition, selector_type, selector_value, field, value, created_by, asset_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, CASE WHEN $4 = 'asset' THEN $5 END) RETURNING id::text`,
			assetID, in.Statement, in.Condition, in.SelectorType, in.SelectorValue, in.Field, in.Value, by).Scan(&id); err != nil {
			return fmt.Errorf("adding a check: %w", err)
		}
		return nil
	})
	return id, err
}

func (r *PostgresRepository) RemoveCheck(ctx context.Context, assetID, checkID string, by Actor) error {
	// A line of the history that goes from a status to the same one is no change of it
	tag, err := r.db.Exec(ctx, `
		WITH gone AS (DELETE FROM knowledge_checks WHERE entry_id = $1 AND id = $2 RETURNING entry_id, statement, state)
		INSERT INTO knowledge_status_events (asset_id, from_status, to_status, note, changed_by, changed_by_subject, by_person)
		SELECT g.entry_id, COALESCE(k.status, ''), COALESCE(k.status, ''), 'Removed the check "' || g.statement || '", which was ' || g.state || '.', $3, $4, $5
		FROM gone g LEFT JOIN knowledge_entries k ON k.asset_id = g.entry_id`, assetID, checkID, by.Name, by.Subject, by.isPerson(ctx))
	if err != nil {
		return fmt.Errorf("removing a check: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNoCheck
	}
	return nil
}

// checkSQL is a check c as JSON.
const checkSQL = `json_build_object('id', c.id, 'statement', c.statement, 'condition', c.condition, 'selector_type', c.selector_type, 'selector_value', COALESCE(c.asset_id, c.selector_value),
	'field', c.field, 'value', c.value, 'state', c.state, 'found', c.found, 'since', c.since, 'last_checked_at', c.last_checked_at, 'created_by', c.created_by)`

func (r *PostgresRepository) Check(ctx context.Context, assetID, checkID string) (*Check, error) {
	var c *Check
	if err := r.db.QueryRow(ctx, `SELECT `+checkSQL+` FROM knowledge_checks c WHERE c.entry_id = $1 AND c.id = $2`, assetID, checkID).Scan(&c); err != nil {
		return nil, fmt.Errorf("reading a check: %w", err)
	}
	return c, nil
}

// EvaluateChecks looks at the checks of an entry, or at all when entryID is empty. Each kind of selector has a query of its own that its index answers, and each selector is looked for once: two assets are enough, since an entry does not count itself. Locking the checks in order has two looks at once wait for each other.
func (r *PostgresRepository) EvaluateChecks(ctx context.Context, entryID string) error {
	// Without a LIMIT, for which Postgres would read the assets from the start in the hope of an early match
	const two = `(SELECT (array_agg(m.id))[1:2] FROM assets m WHERE NOT m.is_stub AND `
	if _, err := r.db.Exec(ctx, `
		WITH r AS MATERIALIZED (SELECT * FROM knowledge_checks WHERE $1 = '' OR entry_id = $1 ORDER BY id FOR UPDATE),
		s AS MATERIALIZED (SELECT DISTINCT selector_type, selector_value FROM r WHERE selector_type <> 'asset'),
		m AS MATERIALIZED (
			SELECT s.*, `+two+`m.tags @> ARRAY[s.selector_value]) AS ids FROM s WHERE s.selector_type = 'tag'
			UNION ALL
			SELECT s.*, `+two+`lower(m.type) = s.selector_value) FROM s WHERE s.selector_type = 'type'
			UNION ALL
			SELECT s.*, `+two+`m.providers && known.spellings) FROM s JOIN (
				SELECT lower(spelled) AS p, array_agg(spelled) AS spellings FROM (SELECT DISTINCT unnest(providers) AS spelled FROM assets) x GROUP BY 1
			) known ON known.p = s.selector_value WHERE s.selector_type = 'provider'
		),
		f AS (
			SELECT r.id, (SELECT COALESCE(a.name, a.mrn) FROM assets a WHERE a.id = ANY(m.ids) AND a.id <> r.entry_id LIMIT 1) AS found
			FROM r LEFT JOIN m USING (selector_type, selector_value) WHERE r.selector_type <> 'asset'
			UNION ALL
			SELECT r.id, CASE WHEN r.condition = 'field_equals' THEN COALESCE(m.metadata->>r.field, m.metadata #>> string_to_array(r.field, '.')) ELSE COALESCE(m.name, m.mrn) END
			FROM r LEFT JOIN assets m ON m.id = r.asset_id AND NOT m.is_stub AND m.id <> r.entry_id WHERE r.selector_type = 'asset'
		)
		UPDATE knowledge_checks c
		SET state = n.state, found = n.found, last_checked_at = NOW(), since = CASE WHEN c.state = n.state THEN COALESCE(c.since, NOW()) ELSE NOW() END
		FROM (
			SELECT r.id, left(COALESCE(f.found, ''), 200) AS found,
			       CASE r.condition WHEN 'matches_some' THEN CASE WHEN f.found IS NULL THEN 'false' ELSE 'true' END
			                        WHEN 'matches_none' THEN CASE WHEN f.found IS NULL THEN 'true' ELSE 'false' END
			                        ELSE CASE WHEN f.found IS NULL THEN 'unknown' WHEN f.found = r.value THEN 'true' ELSE 'false' END END AS state
			FROM r JOIN f ON f.id = r.id
		) n
		WHERE n.id = c.id`, entryID); err != nil {
		return fmt.Errorf("evaluating checks: %w", err)
	}
	return nil
}
