package knowledge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/ownership"
)

// ErrNotFound is returned for an asset that does not exist or is not a knowledge entry.
var ErrNotFound = errors.New("knowledge entry not found")

// AssetRef names another asset an entry points at.
type AssetRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
	MRN  string `json:"mrn"`
	// Provider is the asset's first provider, for its logo.
	Provider string `json:"provider,omitempty"`
	Status   string `json:"status,omitempty"`
} // @name KnowledgeAssetRef

// Owner is one owner of an entry, for list views that show who to ask.
type Owner struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
	// Closed is whether the person's account is closed.
	Closed bool `json:"-"`
} // @name KnowledgeOwner

// Link is one asset an entry is linked to, and how.
type Link struct {
	Relation string   `json:"relation"`
	Target   AssetRef `json:"target"`
	// Field is the one column of the target the entry is about, empty when it is about all of it.
	Field string `json:"field,omitempty"`
} // @name KnowledgeLink

// Rule links an entry to every asset matching a selector, evaluated when the asset is read. Matches counts the assets it covers today, up to MatchLimit.
type Rule struct {
	ID            string `json:"id"`
	Relation      string `json:"relation"`
	SelectorType  string `json:"selector_type"`
	SelectorValue string `json:"selector_value"`
	Matches       int    `json:"matches"`
} // @name KnowledgeRule

// MatchLimit caps how far a rule's coverage is counted, so a rule over a whole catalog stays cheap to show; more reads as "MatchLimit or more".
const MatchLimit = 10000

// Entry is an asset's knowledge record. An asset of a knowledge type that has never been saved here still has an entry, with no status and no fields.
type Entry struct {
	AssetID string `json:"asset_id"`
	Kind    string `json:"kind"`
	// Status is one of the kind's statuses, or empty for an entry nobody has set one on.
	Status string `json:"status"`
	// State is what Status means today: pending, current or historical. A current entry whose effective date is still ahead is pending.
	State  State          `json:"state,omitempty" swaggertype:"string" enums:"pending,current,historical"`
	Fields map[string]any `json:"fields"`
	// EffectiveFrom and ReviewBy are dates written as YYYY-MM-DD.
	EffectiveFrom  *string    `json:"effective_from,omitempty"`
	ReviewBy       *string    `json:"review_by,omitempty"`
	ReviewDue      bool       `json:"review_due"`
	LastReviewedAt *time.Time `json:"last_reviewed_at,omitempty"`
	LastReviewedBy string     `json:"last_reviewed_by,omitempty"`
	// Supersedes is the entry this one replaces, and SupersededBy the newer entries that replace this one.
	Supersedes   *AssetRef  `json:"supersedes,omitempty"`
	SupersededBy []AssetRef `json:"superseded_by"`
	// Links holds the first EntryLinkLimit links, and LinkCount how many there are; page through the rest with the entry's links endpoint.
	Links     []Link     `json:"links"`
	LinkCount int        `json:"link_count"`
	Rules     []Rule     `json:"rules"`
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	// LastStatusChange is the latest status change made with Publish, Approve, Request changes or Reject, so a note sent with it reaches the author.
	LastStatusChange *StatusChange `json:"last_status_change,omitempty"`
	// Origin says where an entry Marmot suggested came from. It is empty for one a person wrote.
	Origin *Origin `json:"origin,omitempty"`
	// ConfirmBy is the last day to confirm an entry Marmot suggested, as YYYY-MM-DD. An entry that has one was never confirmed, and nothing Marmot hands to a model holds it.
	ConfirmBy *string `json:"confirm_by,omitempty"`
	// PassedOn is set on an entry Marmot suggested that the person it came from has kept, and that waits for someone who may edit knowledge. Until then only that person sees it.
	PassedOn bool `json:"passed_on,omitempty"`
	// Confirmed is the person who last set the entry in force with a status change, and when. It is empty when a key or an app did.
	Confirmed *Confirmation `json:"confirmed,omitempty"`
	// ReviewReason says why the entry has to be looked at now, such as a column it names that is gone. Models are not given a fact that has one.
	ReviewReason string `json:"review_reason,omitempty"`
	// Checks are what has to be so for the entry to hold. Models are not given an entry with one that is false.
	Checks []Check `json:"checks,omitempty"`
} // @name KnowledgeEntry

// Origin is where an entry Marmot suggested came from: what a person said, and where.
type Origin struct {
	// Statement is what was suggested, and what a person who confirms it is shown. Only once they have is the asset named by it.
	Statement string `json:"statement"`
	// Via is what suggested it, such as assistant.
	Via string `json:"via"`
	// Reason is why it was suggested: asked, when the person asked to have it remembered, or corrected.
	Reason         string `json:"reason"`
	SaidBy         string `json:"said_by"`
	SaidByName     string `json:"said_by_name"`
	ConversationID string `json:"conversation_id,omitempty"`
	TurnID         string `json:"turn_id,omitempty"`
	// Evidence is the person's own words it rests on. Only they are shown it and the conversation it comes from.
	Evidence string `json:"evidence,omitempty"`
	// WordsKey is the same for the same words of one person about the same things, of which only one waits at a time.
	WordsKey string `json:"-"`
} // @name KnowledgeOrigin

// Confirmation is who set an entry in force, and when.
type Confirmation struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
} // @name KnowledgeConfirmation

// StatusChange is one status change of an entry, kept for the record.
type StatusChange struct {
	From string `json:"from"`
	To   string `json:"to"`
	Note string `json:"note,omitempty"`
	// Defaulted lists the fields filled in for the change, such as a decision's date.
	Defaulted []string  `json:"defaulted,omitempty"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`
} // @name KnowledgeStatusChange

// EntryLinkLimit is how many links an entry carries inline.
const EntryLinkLimit = 20

// Summary is one entry in a list.
type Summary struct {
	AssetID       string    `json:"asset_id"`
	Name          string    `json:"name"`
	Summary       string    `json:"summary,omitempty"`
	MRN           string    `json:"mrn"`
	Kind          string    `json:"kind"`
	Status        string    `json:"status"`
	State         State     `json:"state,omitempty"`
	EffectiveFrom *string   `json:"effective_from,omitempty"`
	ReviewBy      *string   `json:"review_by,omitempty"`
	ReviewDue     bool      `json:"review_due"`
	Owners        []Owner   `json:"owners"`
	UpdatedAt     time.Time `json:"updated_at"`
	// Suggested is set on an entry Marmot suggested that nobody has confirmed. Only a list that asks for them holds any.
	Suggested bool `json:"suggested,omitempty"`
	// PassedOn is set on a suggested entry that waits for someone who may edit knowledge, after the person it came from has kept it.
	PassedOn bool `json:"passed_on,omitempty"`
	// Confirmed is the person who last set the entry in force with a status change, and when.
	Confirmed *Confirmation `json:"confirmed,omitempty"`
	// ReviewReason says why the entry has to be looked at now. Models are not given a fact that has one.
	ReviewReason string `json:"review_reason,omitempty"`
	// CheckFailing is set on an entry with a check that is false, which is held back like one with a reason to look at it.
	CheckFailing bool `json:"check_failing,omitempty"`
} // @name KnowledgeSummary

// AboutItem is one entry about an asset, with where it came from: Relation for every source, Via for an inherited entry (the containing asset it is linked to) and Rule for a matched one.
type AboutItem struct {
	Summary
	Source   string `json:"source"`
	Relation string `json:"relation"`
	// Field is the one column the entry is about, for an entry linked to the asset or to what contains it.
	Field string    `json:"field,omitempty"`
	Via   *AssetRef `json:"via,omitempty"`
	Rule  *Rule     `json:"rule,omitempty"`
} // @name KnowledgeAboutItem

// AboutPage is a page of entries about an asset, with totals over every page. Next is the cursor for the following page, empty on the last.
type AboutPage struct {
	Entries  []AboutItem    `json:"entries"`
	Next     string         `json:"next,omitempty"`
	Total    int            `json:"total"`
	ByKind   map[string]int `json:"by_kind"`
	BySource map[string]int `json:"by_source"`
} // @name KnowledgeAboutPage

// AboutFilter narrows the entries about an asset. Empty fields match everything.
type AboutFilter struct {
	Kinds    []string
	States   []State
	Sources  []string
	Relation string
	// Suggested lists the entries Marmot suggested that wait to be confirmed, and nothing else. Without it none is listed.
	Suggested bool
	// Reader narrows the suggested ones to those this person may see. A caller that shows them to someone sets it.
	Reader *Actor
	// Readable keeps what may be handed to a model: in force today, with no reason to look at it again and no check that fails.
	Readable bool
	// NotHeld leaves out what is held back from models, whatever its state: what has to be looked at again or has a check that fails.
	NotHeld bool
	Limit   int
	Cursor  string
}

// LinkPage is a page of an entry's links.
type LinkPage struct {
	Links []Link `json:"links"`
	Next  string `json:"next,omitempty"`
	Total int    `json:"total"`
} // @name KnowledgeLinkPage

// Counts sums every entry by kind, state and owning team, for an overview of what has been written down and what needs attention.
type Counts struct {
	Total     int            `json:"total"`
	ByKind    map[string]int `json:"by_kind"`
	ByState   map[string]int `json:"by_state"`
	ByTeam    []TeamCount    `json:"by_team"`
	ReviewDue int            `json:"review_due"`
	// Unset counts entries nobody has given a status yet.
	Unset int `json:"unset"`
} // @name KnowledgeCounts

// TeamCount is how many entries a team owns.
type TeamCount struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
} // @name KnowledgeTeamCount

// ListFilter narrows a list of entries. Kinds and Statuses are ORed within themselves and ANDed together; ReviewDue keeps entries whose review date has passed, OwnerID those owned by a user or a team they are in, and TeamIDs those owned by any of the teams.
type ListFilter struct {
	Kinds    []string
	Statuses []string
	Query    string
	// AnyWord matches entries holding any word of Query rather than every word, ranked by how many they hold, for callers that fall back when nothing matches every word.
	AnyWord   bool
	ReviewDue bool
	// Suggested lists the entries Marmot suggested that nobody has confirmed, and nothing else: those that wait, or those in Statuses. Without it none is listed.
	Suggested bool
	// Reader narrows the suggested ones to those this person may see. A caller that shows them to someone sets it.
	Reader *Actor
	// Readable keeps what may be handed to a model: in force today, with no reason to look at it again and no check that fails.
	Readable bool
	// NotHeld leaves out what is held back from models, whatever its state: what has to be looked at again or has a check that fails.
	NotHeld bool
	OwnerID string
	TeamIDs []string
	Sort    string
	Limit   int
	Offset  int
}

type linkKey struct {
	relation, target string
}

type link struct {
	linkKey
	// field is nil to keep the column the link names now.
	field *string
}

type record struct {
	kind          string
	status        string
	fields        map[string]any
	effectiveFrom *string
	reviewBy      *string
	supersedes    *string
	// links and rules replace the entry's when set and are left alone when nil.
	links     *[]link
	rules     *[]RuleInput
	updatedBy string
	// retire is the entry Supersedes points at when this one is current, which is then marked superseded.
	retire *string
	// event records a status change made on its own, in the same transaction as the change.
	event *statusEvent
	// origin and confirmBy are set for an entry Marmot suggests, when it is made and never after.
	origin    *Origin
	confirmBy *string
	// confirmed says that a person confirmed it, which brings its asset into sight.
	confirmed bool
}

type statusEvent struct {
	from, to, note    string
	defaulted         []string
	byName, bySubject string
	byPerson          bool
}

type Repository interface {
	AssetType(ctx context.Context, assetID string, unconfirmedToo bool) (string, error)
	AssetTypes(ctx context.Context, ids []string) (map[string]string, error)
	Schema(ctx context.Context, assetID string) (map[string]string, error)
	Get(ctx context.Context, assetID string) (*Entry, error)
	Save(ctx context.Context, assetID string, r record) error
	MaySee(ctx context.Context, assetID string, reader Actor) (bool, error)
	PassOn(ctx context.Context, assetID string) error
	Held(ctx context.Context, assetIDs []string) (map[string]string, error)
	Noted(ctx context.Context, assetIDs []string, declinedSince time.Time, saidBy string) ([]Noted, error)
	ExpireUnconfirmed(ctx context.Context, now time.Time) (int, error)
	FlagStale(ctx context.Context, assetID string, now time.Time) (int, error)
	Flag(ctx context.Context, assetID, reason string) error
	AddCheck(ctx context.Context, assetID string, in NewCheck, by string) (string, error)
	RemoveCheck(ctx context.Context, assetID, checkID string, by Actor) error
	Check(ctx context.Context, assetID, checkID string) (*Check, error)
	EvaluateChecks(ctx context.Context, entryID string) error
	MarkReviewed(ctx context.Context, assetID string, reviewBy *string, by string, vouched bool) error
	List(ctx context.Context, f ListFilter) ([]Summary, int, error)
	Links(ctx context.Context, assetID, relation, cursor string, limit int) (*LinkPage, error)
	About(ctx context.Context, assetID string, f AboutFilter) (*AboutPage, error)
	Counts(ctx context.Context) (*Counts, error)
}

type PostgresRepository struct {
	db *pgxpool.Pool
}

func NewPostgresRepository(db *pgxpool.Pool) *PostgresRepository {
	return &PostgresRepository{db: db}
}

func (r *PostgresRepository) AssetType(ctx context.Context, assetID string, unconfirmedToo bool) (string, error) {
	var t string
	err := r.db.QueryRow(ctx, `SELECT type FROM assets a WHERE id = $1 AND (NOT is_stub OR $2 AND EXISTS (SELECT 1 FROM knowledge_entries k WHERE k.asset_id = a.id AND k.confirm_by IS NOT NULL))`, assetID, unconfirmedToo).Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("reading asset type: %w", err)
	}
	return t, nil
}

// AssetTypes returns the types of the assets there are among ids. An entry nobody has confirmed is not among them, so that nothing is linked to it or says that it replaces it.
func (r *PostgresRepository) AssetTypes(ctx context.Context, ids []string) (map[string]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, type FROM assets WHERE id = ANY($1)
		  AND NOT EXISTS (SELECT 1 FROM knowledge_entries k WHERE k.asset_id = assets.id AND k.confirm_by IS NOT NULL)`, ids)
	if err != nil {
		return nil, fmt.Errorf("checking assets: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, t string
		if err := rows.Scan(&id, &t); err != nil {
			return nil, fmt.Errorf("reading asset: %w", err)
		}
		out[id] = t
	}
	return out, rows.Err()
}

// Noted is a fact that says something about an asset, or that a person said is not true.
type Noted struct {
	AssetID string
	Title   string
	State   State
	// Unconfirmed is set on one Marmot suggested that waits to be confirmed. What it says must not reach a model.
	Unconfirmed bool
	// Declined is set on one a person turned down or retired.
	Declined bool
}

// maySeeSQL is whether a person sees an entry k nobody has confirmed: the one it came from always, those who may edit once it was passed on to them, and whoever turned it down. first is the number of the first of the arguments seeing gives.
func maySeeSQL(first int) string {
	return fmt.Sprintf(`(k.origin->>'said_by' = $%d OR k.passed_on AND (k.state_rank = %d AND $%d OR EXISTS (
		SELECT 1 FROM knowledge_status_events ev WHERE k.state_rank = %d AND ev.asset_id = k.asset_id AND ev.to_status = 'retired' AND ev.changed_by_subject = $%d AND ev.changed_by_subject <> '')))`,
		first, waitingRank, first+1, declinedRank, first+2)
}

func seeing(reader Actor) []any { return []any{reader.ID, reader.MayEdit, reader.Subject} }

// MaySee reports whether a person is shown an entry nobody has confirmed.
func (r *PostgresRepository) MaySee(ctx context.Context, assetID string, reader Actor) (bool, error) {
	var sees bool
	err := r.db.QueryRow(ctx, `SELECT COALESCE((SELECT `+maySeeSQL(2)+` FROM knowledge_entries k WHERE k.asset_id = $1), false)`, append([]any{assetID}, seeing(reader)...)...).Scan(&sees)
	if err != nil {
		return false, fmt.Errorf("reading who may see a suggested fact: %w", err)
	}
	return sees, nil
}

// PassOn shows a suggestion that waits to those who may edit knowledge, who get as long to answer as the person it came from had.
func (r *PostgresRepository) PassOn(ctx context.Context, assetID string) error {
	if _, err := r.db.Exec(ctx, `
		UPDATE knowledge_entries SET passed_on = TRUE, confirm_by = CURRENT_DATE + (confirm_by - created_at::date)
		WHERE asset_id = $1 AND state_rank = $2 AND NOT passed_on`, assetID, waitingRank); err != nil {
		return fmt.Errorf("passing a suggested fact on: %w", err)
	}
	return nil
}

// Held returns why each of the assets that is an entry held back from models is.
func (r *PostgresRepository) Held(ctx context.Context, assetIDs []string) (map[string]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT k.asset_id, CASE WHEN k.confirm_by IS NOT NULL THEN 'Nobody has confirmed it.' WHEN k.review_reason <> '' THEN k.review_reason
			ELSE 'It rests on something that is no longer so: ' || (SELECT kc.statement FROM knowledge_checks kc WHERE kc.entry_id = k.asset_id AND kc.state = 'false' ORDER BY kc.created_at LIMIT 1) END
		FROM knowledge_entries k WHERE k.asset_id = ANY($1) AND (k.confirm_by IS NOT NULL OR NOT `+notHeldSQL+`)`, assetIDs)
	if err != nil {
		return nil, fmt.Errorf("reading what is held back: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, why string
		if err := rows.Scan(&id, &why); err != nil {
			return nil, fmt.Errorf("reading what is held back: %w", err)
		}
		out[id] = why
	}
	return out, rows.Err()
}

// Noted returns the newest facts linked to any of the assets, or those that are about no asset when none is given: the ones in force or waiting, and the ones a person retired since a day. Of those nobody confirmed it returns what came from saidBy, since nobody else is told that they are there.
func (r *PostgresRepository) Noted(ctx context.Context, assetIDs []string, declinedSince time.Time, saidBy string) ([]Noted, error) {
	about := `EXISTS (SELECT 1 FROM knowledge_links l WHERE l.entry_id = k.asset_id AND l.target_id = ANY($1))`
	if len(assetIDs) == 0 {
		about = `cardinality($1::text[]) = 0 AND NOT EXISTS (SELECT 1 FROM knowledge_links l WHERE l.entry_id = k.asset_id) AND NOT EXISTS (SELECT 1 FROM knowledge_rules ru WHERE ru.entry_id = k.asset_id)`
		assetIDs = []string{}
	}
	rows, err := r.db.Query(ctx, `
		SELECT k.asset_id, `+titleSQL+`, k.state_rank, d.declined
		FROM knowledge_entries k JOIN assets a ON a.id = k.asset_id
		CROSS JOIN LATERAL (SELECT k.status = 'retired' AND EXISTS (SELECT 1 FROM knowledge_status_events ev
			WHERE ev.asset_id = k.asset_id AND ev.from_status <> 'retired' AND ev.to_status = 'retired' AND ev.changed_by_subject <> '' AND ev.created_at >= $2) AS declined) d
		WHERE k.kind = 'fact' AND (k.state_rank IN (0, 1, 4) OR d.declined) AND (k.confirm_by IS NULL OR k.origin->>'said_by' = $3) AND `+about+`
		ORDER BY k.updated_at DESC, k.asset_id LIMIT 500`, assetIDs, declinedSince, saidBy)
	if err != nil {
		return nil, fmt.Errorf("reading what is noted: %w", err)
	}
	defer rows.Close()
	var out []Noted
	for rows.Next() {
		var n Noted
		var rank int16
		if err := rows.Scan(&n.AssetID, &n.Title, &rank, &n.Declined); err != nil {
			return nil, fmt.Errorf("reading what is noted: %w", err)
		}
		n.Unconfirmed = rank >= waitingRank
		switch rank {
		case 0:
			n.State = StateCurrent
		case 1, waitingRank:
			n.State = StatePending
		default:
			n.State = StateHistorical
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Schema returns the schemas of an asset by their keys.
func (r *PostgresRepository) Schema(ctx context.Context, assetID string) (map[string]string, error) {
	var raw []byte
	if err := r.db.QueryRow(ctx, `SELECT schema FROM assets WHERE id = $1`, assetID).Scan(&raw); err != nil {
		return nil, fmt.Errorf("reading an asset's schema: %w", err)
	}
	return decodeSchema(raw)
}

func decodeSchema(raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var schema map[string]string
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, fmt.Errorf("reading an asset's schema: %w", err)
	}
	return schema, nil
}

// waitingRank and declinedRank are the state_rank of an entry nobody has confirmed, which migration 126 puts after every state's: while it waits and once it is retired.
const (
	waitingRank  = 4
	declinedRank = 5
)

const (
	// These are of an entry k with the asset a. Who confirmed a suggestion is not said of one that says something else since. A line of the history that changes no status, such as for a check that was removed, is no confirmation.
	titleSQL        = `(CASE WHEN k.confirm_by IS NOT NULL THEN COALESCE(k.origin->>'statement', '') ELSE COALESCE(a.name, '') END)`
	reviewDueSQL    = `COALESCE(k.review_by <= CURRENT_DATE OR k.review_reason <> '' OR ` + checkFailingSQL + `, false)`
	checkFailingSQL = `EXISTS (SELECT 1 FROM knowledge_checks kc WHERE kc.entry_id = k.asset_id AND kc.state = 'false')`
	notHeldSQL      = `(k.review_reason = '' AND NOT ` + checkFailingSQL + `)`
	asConfirmedSQL  = `(a.name = k.origin->>'statement' AND COALESCE(a.user_description, a.description, '') = '' AND k.updated_at = cv.created_at
		AND NOT EXISTS (SELECT 1 FROM doc_pages dp WHERE dp.entity_type = 'asset' AND dp.entity_id = a.mrn AND (dp.content IS DISTINCT FROM a.name OR dp.title IS DISTINCT FROM a.name)))`
	// saysSQL stands for the name and the text of an asset a. An entry someone wrote has no statement to compare with, so its confirmation keeps this instead. Times would not do, since an edit is dated before it waits for its turn.
	saysSQL = `md5(json_build_array(a.name, a.description, a.user_description,
		(SELECT json_agg(json_build_array(dp.title, dp.content) ORDER BY dp.id) FROM doc_pages dp WHERE dp.entity_type = 'asset' AND dp.entity_id = a.mrn))::text)`
	unchangedSQL = `(k.updated_at = cv.created_at AND cv.says = ` + saysSQL + `)`
	confirmedSQL = `(SELECT CASE WHEN cv.by_person AND CASE WHEN k.origin IS NULL THEN ` + unchangedSQL + ` ELSE ` + asConfirmedSQL + ` END THEN json_build_object('by', cv.changed_by, 'at', cv.created_at) END FROM knowledge_status_events cv
		WHERE cv.asset_id = k.asset_id AND cv.from_status <> cv.to_status AND knowledge_state_rank(cv.to_status) = 0 AND k.state_rank = 0 ORDER BY cv.id DESC LIMIT 1)`
)

// readableSQL is whether the entry named by an alias may be handed to a model.
func readableSQL(k string) string {
	return strings.ReplaceAll(`(k.state_rank = 0 AND (k.effective_from IS NULL OR k.effective_from <= CURRENT_DATE) AND `+notHeldSQL+`)`, "k.", k+".")
}

const refSQL = `json_build_object('id', x.id, 'name', COALESCE(x.name, ''), 'type', x.type, 'mrn', COALESCE(x.mrn, ''), 'provider', COALESCE(x.providers[1], ''), 'status', COALESCE(xk.status, ''))`

// selectorMatchesSQL is whether an asset m is one the selector of a rule r chooses.
const selectorMatchesSQL = `CASE r.selector_type
	WHEN 'tag' THEN m.tags @> ARRAY[r.selector_value]
	WHEN 'type' THEN lower(m.type) = r.selector_value
	ELSE EXISTS (SELECT 1 FROM unnest(m.providers) p WHERE lower(p) = r.selector_value) END`

// ruleMatchesSQL counts the assets a rule r covers, stopping at MatchLimit.
var ruleMatchesSQL = fmt.Sprintf(`(SELECT COUNT(*) FROM (SELECT 1 FROM assets m WHERE NOT m.is_stub AND m.id <> r.entry_id AND %s LIMIT %d) c)`, selectorMatchesSQL, MatchLimit)

func (r *PostgresRepository) Get(ctx context.Context, assetID string) (*Entry, error) {
	var (
		e                                 Entry
		fields, supersedes, lastChange    []byte
		supersededBy, links, rules        []byte
		status, updatedBy, lastReviewedBy *string
		origin, confirmed, checks         []byte
	)
	err := r.db.QueryRow(ctx, `
		SELECT k.status, k.fields, k.effective_from::text, k.review_by::text, `+reviewDueSQL+`,
		       k.last_reviewed_at, k.last_reviewed_by,
		       (SELECT `+refSQL+` FROM assets x LEFT JOIN knowledge_entries xk ON xk.asset_id = x.id WHERE x.id = k.supersedes),
		       COALESCE((SELECT json_agg(`+refSQL+` ORDER BY x.name) FROM knowledge_entries xk JOIN assets x ON x.id = xk.asset_id WHERE xk.supersedes = a.id AND xk.confirm_by IS NULL), '[]'),
		       COALESCE((SELECT json_agg(json_build_object('relation', l.relation, 'field', l.field_path, 'target', `+refSQL+`) ORDER BY l.relation, lower(x.name), x.id)
		                 FROM (SELECT * FROM knowledge_links WHERE entry_id = a.id ORDER BY relation, target_id LIMIT `+strconv.Itoa(EntryLinkLimit)+`) l
		                 JOIN assets x ON x.id = l.target_id LEFT JOIN knowledge_entries xk ON xk.asset_id = x.id), '[]'),
		       (SELECT COUNT(*) FROM knowledge_links WHERE entry_id = a.id),
		       COALESCE((SELECT json_agg(json_build_object('id', r.id, 'relation', r.relation, 'selector_type', r.selector_type,
		                    'selector_value', r.selector_value, 'matches', `+ruleMatchesSQL+`) ORDER BY r.created_at)
		                 FROM knowledge_rules r WHERE r.entry_id = a.id), '[]'),
		       k.updated_by, k.updated_at,
		       (SELECT json_build_object('from', ev.from_status, 'to', ev.to_status, 'note', ev.note, 'defaulted', ev.defaulted,
		                                 'by', ev.changed_by, 'at', ev.created_at)
		        FROM knowledge_status_events ev WHERE ev.asset_id = a.id AND ev.from_status <> ev.to_status ORDER BY ev.id DESC LIMIT 1),
		       k.origin, k.confirm_by::text, COALESCE(k.passed_on, false), COALESCE(k.review_reason, ''), `+confirmedSQL+`,
		       (SELECT json_agg(`+checkSQL+` ORDER BY c.created_at, c.id) FROM knowledge_checks c WHERE c.entry_id = a.id)
		FROM assets a
		LEFT JOIN knowledge_entries k ON k.asset_id = a.id
		WHERE a.id = $1`, assetID).Scan(&status, &fields, &e.EffectiveFrom, &e.ReviewBy, &e.ReviewDue,
		&e.LastReviewedAt, &lastReviewedBy, &supersedes, &supersededBy, &links, &e.LinkCount, &rules, &updatedBy, &e.UpdatedAt, &lastChange,
		&origin, &e.ConfirmBy, &e.PassedOn, &e.ReviewReason, &confirmed, &checks)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading knowledge entry: %w", err)
	}
	e.AssetID = assetID
	e.Fields = map[string]any{}
	if len(fields) > 0 {
		if err := json.Unmarshal(fields, &e.Fields); err != nil {
			return nil, fmt.Errorf("decoding fields: %w", err)
		}
	}
	if len(supersedes) > 0 {
		e.Supersedes = &AssetRef{}
		if err := json.Unmarshal(supersedes, e.Supersedes); err != nil {
			return nil, fmt.Errorf("decoding supersedes: %w", err)
		}
	}
	for _, d := range []struct {
		raw  []byte
		into any
	}{{supersededBy, &e.SupersededBy}, {links, &e.Links}, {rules, &e.Rules}} {
		if err := json.Unmarshal(d.raw, d.into); err != nil {
			return nil, fmt.Errorf("decoding entry: %w", err)
		}
	}
	if len(lastChange) > 0 {
		e.LastStatusChange = &StatusChange{}
		if err := json.Unmarshal(lastChange, e.LastStatusChange); err != nil {
			return nil, fmt.Errorf("decoding the last status change: %w", err)
		}
	}
	if len(origin) > 0 {
		if err := json.Unmarshal(origin, &e.Origin); err != nil {
			return nil, fmt.Errorf("decoding the entry's origin: %w", err)
		}
	}
	if len(confirmed) > 0 {
		if err := json.Unmarshal(confirmed, &e.Confirmed); err != nil {
			return nil, fmt.Errorf("decoding who confirmed the entry: %w", err)
		}
	}
	if len(checks) > 0 {
		if err := json.Unmarshal(checks, &e.Checks); err != nil {
			return nil, fmt.Errorf("decoding the entry's checks: %w", err)
		}
	}
	e.Status = deref(status)
	e.UpdatedBy = deref(updatedBy)
	e.LastReviewedBy = deref(lastReviewedBy)
	return &e, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (r *PostgresRepository) Save(ctx context.Context, assetID string, rec record) error {
	fields, err := json.Marshal(rec.fields)
	if err != nil {
		return fmt.Errorf("encoding fields: %w", err)
	}
	var origin []byte
	var wordsKey *string
	if rec.origin != nil {
		if rec.origin.WordsKey != "" {
			wordsKey = &rec.origin.WordsKey
		}
		if origin, err = json.Marshal(rec.origin); err != nil {
			return fmt.Errorf("encoding the entry's origin: %w", err)
		}
	}
	err = pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		if ev := rec.event; ev != nil {
			// The asset first, as an edit of it locks them, so that the two wait for each other. New links only need it to stay, which this lock leaves them.
			if _, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 FOR NO KEY UPDATE`, assetID); err != nil {
				return fmt.Errorf("locking the entry's asset: %w", err)
			}
			// Two people may decide at once, and the second has not seen what the first made of it
			var now string
			if err := tx.QueryRow(ctx, `SELECT status FROM knowledge_entries WHERE asset_id = $1 FOR UPDATE`, assetID).Scan(&now); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("reading the entry's status: %w", err)
			}
			if now != ev.from {
				return ErrStale
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO knowledge_entries (asset_id, kind, status, fields, effective_from, review_by, supersedes, updated_by, origin, confirm_by, words_key)
			VALUES ($1, $2, $3, $4, $5::date, $6::date, $7, $8, $9, $10::date, $11)
			ON CONFLICT (asset_id) DO UPDATE SET
				kind = EXCLUDED.kind, status = EXCLUDED.status, fields = EXCLUDED.fields,
				effective_from = EXCLUDED.effective_from, review_by = EXCLUDED.review_by,
				supersedes = EXCLUDED.supersedes, updated_by = EXCLUDED.updated_by, updated_at = NOW()`,
			assetID, rec.kind, rec.status, fields, rec.effectiveFrom, rec.reviewBy, rec.supersedes, rec.updatedBy, origin, rec.confirmBy, wordsKey); err != nil {
			return fmt.Errorf("saving knowledge entry: %w", err)
		}
		if rec.confirmed {
			// The asset stays out of sight for as long as confirm_by is set, so that goes first
			// What it was about may have been removed since, and then it stays held back
			if _, err := tx.Exec(ctx, `
				UPDATE knowledge_entries SET confirm_by = NULL,
				       review_reason = CASE WHEN EXISTS (SELECT 1 FROM knowledge_links WHERE entry_id = $1) THEN '' ELSE review_reason END
				WHERE asset_id = $1`, assetID); err != nil {
				return fmt.Errorf("confirming the entry: %w", err)
			}
			if err := bringIntoSight(ctx, tx, assetID); err != nil {
				return err
			}
		}
		if rec.links != nil {
			if err := saveLinks(ctx, tx, assetID, *rec.links, rec.updatedBy); err != nil {
				return err
			}
		}
		if rec.kind == "fact" && rec.event != nil {
			if err := forgetRest(ctx, tx, assetID); err != nil {
				return err
			}
		}
		if rec.rules != nil {
			if err := saveRules(ctx, tx, assetID, *rec.rules, rec.updatedBy); err != nil {
				return err
			}
		}
		if rec.retire != nil {
			// The replaced entry is checked to be the same kind before saving, so "superseded" is one of its statuses too.
			if _, err := tx.Exec(ctx, `
				INSERT INTO knowledge_entries (asset_id, kind, status, updated_by)
				VALUES ($1, $2, 'superseded', $3)
				ON CONFLICT (asset_id) DO UPDATE SET status = 'superseded', updated_by = EXCLUDED.updated_by, updated_at = NOW()`,
				*rec.retire, rec.kind, rec.updatedBy); err != nil {
				return fmt.Errorf("marking the replaced entry superseded: %w", err)
			}
		}
		if ev := rec.event; ev != nil {
			defaulted := ev.defaulted
			if defaulted == nil {
				defaulted = []string{}
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO knowledge_status_events (asset_id, from_status, to_status, note, defaulted, changed_by, changed_by_subject, by_person, says)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, (SELECT `+saysSQL+` FROM assets a WHERE a.id = $1::varchar))`,
				assetID, ev.from, ev.to, ev.note, defaulted, ev.byName, ev.bySubject, ev.byPerson); err != nil {
				return fmt.Errorf("recording the status change: %w", err)
			}
		}
		return nil
	})
	if err == nil && rec.kind == "fact" {
		r.rest(ctx, assetID)
	}
	return err
}

// bringIntoSight gives the asset of a confirmed suggestion the name and the text the person was shown, in place of anything written to it while it waited.
func bringIntoSight(ctx context.Context, tx pgx.Tx, assetID string) error {
	const said = `(SELECT origin->>'statement' FROM knowledge_entries WHERE asset_id = $1)`
	for _, sql := range []string{
		`UPDATE asset_contributions SET fields = jsonb_strip_nulls(jsonb_build_object('type', fields->'type', 'providers', fields->'providers', 'name', ` + said + `)) WHERE asset_id = $1`,
		`DELETE FROM doc_pages WHERE entity_type = 'asset' AND entity_id = (SELECT mrn FROM assets WHERE id = $1)`,
		`UPDATE assets SET is_stub = FALSE, name = ` + said + `, description = NULL, user_description = NULL, tags = '{}', metadata = '{}', external_links = '[]' WHERE id = $1`,
		`INSERT INTO doc_pages (entity_type, entity_id, title, content, created_by)
		 SELECT 'asset', a.mrn, a.name, a.name, (SELECT id FROM users WHERE id::text = k.origin->>'said_by')
		 FROM assets a JOIN knowledge_entries k ON k.asset_id = a.id WHERE a.id = $1`,
	} {
		if _, err := tx.Exec(ctx, sql, assetID); err != nil {
			return fmt.Errorf("bringing the entry into sight: %w", err)
		}
	}
	return nil
}

// saveLinks writes only the links that changed, so saving an entry linked to thousands of assets costs what was edited.
func saveLinks(ctx context.Context, tx pgx.Tx, assetID string, links []link, by string) error {
	relations := make([]string, len(links))
	targets := make([]string, len(links))
	fields := make([]*string, len(links))
	for i, l := range links {
		relations[i], targets[i], fields[i] = l.relation, l.target, l.field
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM knowledge_links l WHERE l.entry_id = $1
		AND NOT EXISTS (SELECT 1 FROM unnest($2::text[], $3::text[]) AS w(relation, target_id) WHERE w.relation = l.relation AND w.target_id = l.target_id)`,
		assetID, relations, targets); err != nil {
		return fmt.Errorf("removing links: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO knowledge_links (entry_id, relation, target_id, kind, state_rank, name_key, created_by, field_path)
		SELECT $1, w.relation, w.target_id, k.kind, k.state_rank, lower(COALESCE(a.name, '')), $4, COALESCE(w.field, '')
		FROM unnest($2::text[], $3::text[], $5::text[]) AS w(relation, target_id, field)
		JOIN knowledge_entries k ON k.asset_id = $1
		JOIN assets a ON a.id = $1
		ON CONFLICT DO NOTHING`, assetID, relations, targets, by, fields); err != nil {
		return fmt.Errorf("adding links: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE knowledge_links l SET field_path = w.field, seen = '{}'
		FROM unnest($2::text[], $3::text[], $4::text[]) AS w(relation, target_id, field)
		WHERE l.entry_id = $1 AND l.relation = w.relation AND l.target_id = w.target_id AND l.field_path <> w.field`, assetID, relations, targets, fields); err != nil {
		return fmt.Errorf("setting the columns of links: %w", err)
	}
	return nil
}

func saveRules(ctx context.Context, tx pgx.Tx, assetID string, rules []RuleInput, by string) error {
	ruleRel := make([]string, len(rules))
	ruleType := make([]string, len(rules))
	ruleValue := make([]string, len(rules))
	for i, ru := range rules {
		ruleRel[i], ruleType[i], ruleValue[i] = ru.Relation, ru.SelectorType, ru.SelectorValue
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM knowledge_rules r WHERE r.entry_id = $1
		AND NOT EXISTS (SELECT 1 FROM unnest($2::text[], $3::text[], $4::text[]) AS w(relation, selector_type, selector_value)
			WHERE w.relation = r.relation AND w.selector_type = r.selector_type AND w.selector_value = r.selector_value)`,
		assetID, ruleRel, ruleType, ruleValue); err != nil {
		return fmt.Errorf("removing rules: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO knowledge_rules (entry_id, relation, selector_type, selector_value, created_by)
		SELECT $1, w.relation, w.selector_type, w.selector_value, $5
		FROM unnest($2::text[], $3::text[], $4::text[]) AS w(relation, selector_type, selector_value)
		ON CONFLICT DO NOTHING`, assetID, ruleRel, ruleType, ruleValue, by); err != nil {
		return fmt.Errorf("adding rules: %w", err)
	}
	return nil
}

// MarkReviewed leaves updated_at alone, since that tells whether the entry is still the one a person confirmed.
func (r *PostgresRepository) MarkReviewed(ctx context.Context, assetID string, reviewBy *string, by string, vouched bool) error {
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
		UPDATE knowledge_entries
		SET last_reviewed_at = NOW(), last_reviewed_by = $2, review_by = COALESCE($3::date, review_by), review_reason = ''
		WHERE asset_id = $1`, assetID, by, reviewBy)
		if err != nil {
			return fmt.Errorf("marking entry reviewed: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrUnsaved
		}
		if vouched {
			return forgetRest(ctx, tx, assetID)
		}
		return nil
	})
	if err == nil {
		r.rest(ctx, assetID)
	}
	return err
}

// summaryColumns selects one list row from assets a left-joined to knowledge_entries k.
const summaryColumns = `
	a.id, ` + titleSQL + `, COALESCE(NULLIF(a.user_description, ''), a.description, ''), COALESCE(a.mrn, ''), a.type,
	COALESCE(k.status, ''), k.effective_from::text, k.review_by::text, ` + reviewDueSQL + `,
	k.confirm_by IS NOT NULL, COALESCE(k.passed_on, false), COALESCE(k.review_reason, ''), ` + checkFailingSQL + `, ` + confirmedSQL + `,
	COALESCE((SELECT json_agg(json_build_object(
	             'id', COALESCE(u.id::text, t.id::text),
	             'name', COALESCE(u.name, t.name, ''),
	             'type', CASE WHEN ao.user_id IS NOT NULL THEN 'user' ELSE 'team' END,
	             'closed', ` + ownership.ClosedSQL + `) ORDER BY COALESCE(u.name, t.name))
	          FROM asset_owners ao
	          LEFT JOIN users u ON u.id = ao.user_id
	          LEFT JOIN teams t ON t.id = ao.team_id
	          WHERE ao.asset_id = a.id), '[]'),
	GREATEST(a.updated_at, COALESCE(k.updated_at, a.updated_at))`

// summaryScanner scans summaryColumns followed by any extra columns.
type summaryScanner struct {
	s      Summary
	typ    string
	owners []byte
	conf   []byte
}

func (sc *summaryScanner) targets(extra ...any) []any {
	return append([]any{&sc.s.AssetID, &sc.s.Name, &sc.s.Summary, &sc.s.MRN, &sc.typ, &sc.s.Status, &sc.s.EffectiveFrom,
		&sc.s.ReviewBy, &sc.s.ReviewDue, &sc.s.Suggested, &sc.s.PassedOn, &sc.s.ReviewReason, &sc.s.CheckFailing, &sc.conf, &sc.owners, &sc.s.UpdatedAt}, extra...)
}

func (sc *summaryScanner) summary(now time.Time) (Summary, error) {
	s := sc.s
	var owners []struct {
		Owner
		Closed bool `json:"closed"`
	}
	if err := json.Unmarshal(sc.owners, &owners); err != nil {
		return s, fmt.Errorf("decoding owners: %w", err)
	}
	s.Owners = make([]Owner, len(owners))
	for i, o := range owners {
		s.Owners[i] = o.Owner
		s.Owners[i].Closed = o.Closed
	}
	if len(sc.conf) > 0 {
		if err := json.Unmarshal(sc.conf, &s.Confirmed); err != nil {
			return s, fmt.Errorf("decoding who confirmed the entry: %w", err)
		}
	}
	if k, ok := KindOfType(sc.typ); ok {
		s.Kind = k.ID
		s.State = stateOn(k, s.Status, s.EffectiveFrom, now)
	}
	return s, nil
}

var sorts = map[string]string{
	"updated":   "COALESCE(k.state_rank, 3) = 2, changed_at DESC, a.id",
	"name":      "COALESCE(k.state_rank, 3) = 2, lower(a.name), a.id",
	"review":    "k.review_by ASC NULLS LAST, a.id",
	"relevance": "COALESCE(k.state_rank, 3) = 2, ts_rank(k.search_text, query) DESC, changed_at DESC, a.id",
}

// prefixQuery turns what someone typed into a tsquery that matches each word as a prefix, so "expen pol" finds the expenses policy. It returns "" when there are no words.
func prefixQuery(q string, anyWord bool) string {
	words := strings.FieldsFunc(strings.ToLower(q), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for i, w := range words {
		words[i] = w + ":*"
	}
	if anyWord {
		return strings.Join(words, " | ")
	}
	return strings.Join(words, " & ")
}

func (r *PostgresRepository) List(ctx context.Context, f ListFilter) ([]Summary, int, error) {
	types := Types()
	if len(f.Kinds) > 0 {
		types = types[:0:0]
		for _, id := range f.Kinds {
			if k, ok := KindByID(id); ok {
				types = append(types, strings.ToLower(k.Type))
			}
		}
	}
	args := []any{types}
	where := []string{"lower(a.type) = ANY($1)"}
	if f.Suggested {
		if f.Reader != nil {
			where = append(where, maySeeSQL(len(args)+1))
			args = append(args, seeing(*f.Reader)...)
		}
		where = append(where, "k.confirm_by IS NOT NULL")
		if len(f.Statuses) == 0 {
			where = append(where, fmt.Sprintf("k.state_rank = %d", waitingRank))
		}
	} else {
		where = append(where, "NOT a.is_stub", "k.confirm_by IS NULL")
	}
	if f.Readable {
		where = append(where, readableSQL("k"))
	}
	if f.NotHeld {
		where = append(where, "(k.asset_id IS NULL OR "+notHeldSQL+")")
	}
	queryExpr := "NULL::tsquery"
	if len(f.Statuses) > 0 {
		args = append(args, f.Statuses)
		where = append(where, fmt.Sprintf("k.status = ANY($%d)", len(args)))
	}
	if q := prefixQuery(f.Query, f.AnyWord); q != "" {
		args = append(args, q, "%"+escapeLike(strings.TrimSpace(f.Query))+"%")
		queryExpr = fmt.Sprintf("to_tsquery('simple', $%d)", len(args)-1)
		// Entries never saved have no search text, so their title is matched directly.
		// The text that a source holds of an entry is matched by the words kept for searches, looked up entry by entry, since a common word stands in far more documents than there are entries.
		where = append(where, fmt.Sprintf(`(k.search_text @@ %s OR (k.asset_id IS NULL AND a.name ILIKE $%d)
			OR (SELECT w.words @@ to_tsquery('english', $%d) FROM document_words w WHERE w.of_type = 'asset' AND w.of_id = a.id AND %s))`, queryExpr, len(args), len(args)-1, assetdocs.OpenSQL("w")))
	}
	if f.ReviewDue {
		where = append(where, reviewDueSQL)
	}
	if f.OwnerID != "" {
		args = append(args, f.OwnerID)
		where = append(where, fmt.Sprintf(`EXISTS (SELECT 1 FROM asset_owners ao WHERE ao.asset_id = a.id
			AND (ao.user_id::text = $%[1]d OR ao.team_id IN (SELECT tm.team_id FROM team_members tm WHERE tm.user_id::text = $%[1]d)))`, len(args)))
	}
	if len(f.TeamIDs) > 0 {
		args = append(args, f.TeamIDs)
		where = append(where, fmt.Sprintf(`EXISTS (SELECT 1 FROM asset_owners ao WHERE ao.asset_id = a.id AND ao.team_id::text = ANY($%d))`, len(args)))
	}
	from := `FROM assets a LEFT JOIN knowledge_entries k ON k.asset_id = a.id WHERE ` + strings.Join(where, " AND ")

	var total int
	if err := r.db.QueryRow(ctx, `SELECT COUNT(*) `+from, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting knowledge entries: %w", err)
	}
	sort := f.Sort
	if sort == "" && f.Query != "" && queryExpr != "NULL::tsquery" {
		sort = "relevance"
	}
	order, ok := sorts[sort]
	if !ok || (sort == "relevance" && queryExpr == "NULL::tsquery") {
		order = sorts["updated"]
	}
	args = append(args, f.Limit, f.Offset)
	order = strings.Replace(order, "ts_rank(k.search_text, query)", "ts_rank(k.search_text, "+queryExpr+")", 1)
	sql := fmt.Sprintf(`SELECT %s AS changed_at %s ORDER BY %s LIMIT $%d OFFSET $%d`, summaryColumns, from, order, len(args)-1, len(args))
	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("listing knowledge entries: %w", err)
	}
	defer rows.Close()
	out := []Summary{}
	now := time.Now()
	for rows.Next() {
		var sc summaryScanner
		if err := rows.Scan(sc.targets()...); err != nil {
			return nil, 0, fmt.Errorf("reading knowledge entry: %w", err)
		}
		s, err := sc.summary(now)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, s)
	}
	return out, total, rows.Err()
}

type cursor struct {
	rank int16
	name string
	id   string
}

func encodeCursor(c cursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d\x00%s\x00%s", c.rank, c.name, c.id)))
}

func decodeCursor(s string) (*cursor, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, invalid("the cursor is not one this server issued")
	}
	parts := strings.SplitN(string(raw), "\x00", 3)
	if len(parts) != 3 {
		return nil, invalid("the cursor is not one this server issued")
	}
	rank, err := strconv.ParseInt(parts[0], 10, 16)
	if err != nil {
		return nil, invalid("the cursor is not one this server issued")
	}
	return &cursor{rank: int16(rank), name: parts[1], id: parts[2]}, nil
}

func (r *PostgresRepository) Links(ctx context.Context, assetID, relation, after string, limit int) (*LinkPage, error) {
	c, err := decodeCursor(after)
	if err != nil {
		return nil, err
	}
	args := []any{assetID, relation, limit + 1}
	keyset := ""
	if c != nil {
		args = append(args, c.name, c.id)
		keyset = `AND (lower(COALESCE(x.name, '')), x.id) > ($4, $5)`
	}
	rows, err := r.db.Query(ctx, `
		SELECT l.relation, l.field_path, `+refSQL+`, lower(COALESCE(x.name, ''))
		FROM knowledge_links l JOIN assets x ON x.id = l.target_id LEFT JOIN knowledge_entries xk ON xk.asset_id = x.id
		WHERE l.entry_id = $1 AND ($2 = '' OR l.relation = $2) `+keyset+`
		ORDER BY lower(COALESCE(x.name, '')), x.id
		LIMIT $3`, args...)
	if err != nil {
		return nil, fmt.Errorf("listing links: %w", err)
	}
	defer rows.Close()
	page := &LinkPage{Links: []Link{}}
	var lastName string
	for rows.Next() {
		var l Link
		var ref []byte
		if err := rows.Scan(&l.Relation, &l.Field, &ref, &lastName); err != nil {
			return nil, fmt.Errorf("reading link: %w", err)
		}
		if err := json.Unmarshal(ref, &l.Target); err != nil {
			return nil, fmt.Errorf("decoding link: %w", err)
		}
		page.Links = append(page.Links, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(page.Links) > limit {
		last := page.Links[limit-1]
		page.Links = page.Links[:limit]
		page.Next = encodeCursor(cursor{name: strings.ToLower(last.Target.Name), id: last.Target.ID})
	}
	if err := r.db.QueryRow(ctx, `SELECT COUNT(*) FROM knowledge_links WHERE entry_id = $1 AND ($2 = '' OR relation = $2)`, assetID, relation).Scan(&page.Total); err != nil {
		return nil, fmt.Errorf("counting links: %w", err)
	}
	return page, nil
}

// aboutSources is the candidate set of entries about asset $1: its own links, rules matching its tags, type or providers, and the links of what contains it, up to five levels up the CONTAINS edges plugins write. Each source is cut to its first $2 rows after the keyset when it is paged, so a page reads a few index pages per source whatever the totals. Filters are applied inside each source so the cut keeps only rows that can be shown.
func aboutSources(filters, keyset, limit string) string {
	return `
	target AS (SELECT id, mrn, type, tags, providers FROM assets WHERE id = $1),
	up AS (
		SELECT t.mrn, 0 AS depth FROM target t
		UNION ALL
		SELECT e.source_mrn, up.depth + 1 FROM lineage_edges e JOIN up ON e.target_mrn = up.mrn
		WHERE e.type = 'CONTAINS' AND up.depth < 5
	) CYCLE mrn SET is_cycle USING path,
	anc AS (
		SELECT a.id, min(up.depth) AS depth FROM up JOIN assets a ON a.mrn = up.mrn
		WHERE NOT up.is_cycle AND up.depth > 0 GROUP BY a.id
	),
	direct AS (
		SELECT l.entry_id, l.state_rank, l.name_key, l.relation, 'direct'::text AS source, NULL::text AS via, NULL::uuid AS rule_id, 0 AS depth
		FROM knowledge_links l WHERE l.target_id = $1 ` + filters + keyset + `
		ORDER BY l.state_rank, l.name_key, l.entry_id ` + limit + `
	),
	inherited AS (
		SELECT p.* FROM anc CROSS JOIN LATERAL (
			SELECT l.entry_id, l.state_rank, l.name_key, l.relation, 'inherited'::text AS source, anc.id::text AS via, NULL::uuid AS rule_id, anc.depth
			FROM knowledge_links l WHERE l.target_id = anc.id ` + filters + keyset + `
			ORDER BY l.state_rank, l.name_key, l.entry_id ` + limit + `
		) p
	),
	probes AS (
		SELECT 'tag'::text AS t, unnest(target.tags) AS v FROM target
		UNION ALL SELECT 'type', lower(target.type) FROM target
		UNION ALL SELECT 'provider', lower(unnest(target.providers)) FROM target
	),
	ruled AS (
		SELECT * FROM (
			SELECT DISTINCT ON (r.entry_id) r.entry_id, k.state_rank, lower(COALESCE(e.name, '')) AS name_key, r.relation, 'rule'::text AS source, NULL::text AS via, r.id AS rule_id, 0 AS depth, k.kind
			FROM probes s JOIN knowledge_rules r ON r.selector_type = s.t AND r.selector_value = s.v
			JOIN knowledge_entries k ON k.asset_id = r.entry_id JOIN assets e ON e.id = r.entry_id
			WHERE r.entry_id <> $1
			ORDER BY r.entry_id, r.created_at
		) l WHERE true ` + filters + keyset + `
	),
	candidates AS (
		SELECT DISTINCT ON (entry_id) * FROM (
			SELECT entry_id, state_rank, name_key, relation, source, via, rule_id, depth FROM direct
			UNION ALL SELECT entry_id, state_rank, name_key, relation, source, via, rule_id, depth FROM ruled
			UNION ALL SELECT entry_id, state_rank, name_key, relation, source, via, rule_id, depth FROM inherited
		) u
		ORDER BY entry_id, CASE source WHEN 'direct' THEN 0 WHEN 'rule' THEN 1 ELSE 2 END, depth
	)`
}

func (r *PostgresRepository) About(ctx context.Context, assetID string, f AboutFilter) (*AboutPage, error) {
	c, err := decodeCursor(f.Cursor)
	if err != nil {
		return nil, err
	}
	args := []any{assetID, f.Limit + 1}
	var filters []string
	if len(f.Kinds) > 0 {
		args = append(args, f.Kinds)
		filters = append(filters, fmt.Sprintf("l.kind = ANY($%d)", len(args)))
	}
	if len(f.States) > 0 && !f.Suggested {
		ranks := make([]int16, 0, len(f.States))
		for _, s := range f.States {
			if rk, ok := stateRanks[s]; ok {
				ranks = append(ranks, rk)
			}
		}
		args = append(args, ranks)
		filters = append(filters, fmt.Sprintf("l.state_rank = ANY($%d::smallint[])", len(args)))
	}
	if f.Relation != "" {
		args = append(args, f.Relation)
		filters = append(filters, fmt.Sprintf("l.relation = $%d", len(args)))
	}
	if f.Suggested {
		filters = append(filters, fmt.Sprintf("l.state_rank = %d", waitingRank))
		if f.Reader != nil {
			filters = append(filters, "EXISTS (SELECT 1 FROM knowledge_entries k WHERE k.asset_id = l.entry_id AND "+maySeeSQL(len(args)+1)+")")
			args = append(args, seeing(*f.Reader)...)
		}
	} else {
		filters = append(filters, fmt.Sprintf("l.state_rank < %d", waitingRank))
	}
	if f.Readable {
		filters = append(filters, "EXISTS (SELECT 1 FROM knowledge_entries rk WHERE rk.asset_id = l.entry_id AND "+readableSQL("rk")+")")
	}
	if f.NotHeld {
		filters = append(filters, "EXISTS (SELECT 1 FROM knowledge_entries k WHERE k.asset_id = l.entry_id AND "+notHeldSQL+")")
	}
	filterSQL := "AND " + strings.Join(filters, " AND ") + " "
	sourceSQL := "true"
	if len(f.Sources) > 0 {
		args = append(args, f.Sources)
		sourceSQL = fmt.Sprintf("c.source = ANY($%d)", len(args))
	}
	countArgs := append([]any{}, args...)

	keyset := ""
	if c != nil {
		args = append(args, c.rank, c.name, c.id)
		n := len(args)
		keyset = fmt.Sprintf("AND (l.state_rank, l.name_key, l.entry_id) > ($%d::smallint, $%d, $%d) ", n-2, n-1, n)
	}

	rows, err := r.db.Query(ctx, `WITH RECURSIVE `+aboutSources(filterSQL, keyset, "LIMIT $2")+`,
	page AS (SELECT * FROM candidates c WHERE `+sourceSQL+` ORDER BY state_rank, name_key, entry_id LIMIT $2)
	SELECT `+summaryColumns+`, page.source, page.relation,
	       COALESCE((SELECT fl.field_path FROM knowledge_links fl WHERE fl.entry_id = page.entry_id AND fl.relation = page.relation
	                 AND fl.target_id = CASE page.source WHEN 'direct' THEN $1 WHEN 'inherited' THEN page.via END), ''),
	       page.state_rank, page.name_key,
	       (SELECT `+refSQL+` FROM assets x LEFT JOIN knowledge_entries xk ON xk.asset_id = x.id WHERE x.id = page.via),
	       (SELECT json_build_object('id', r.id, 'relation', r.relation, 'selector_type', r.selector_type, 'selector_value', r.selector_value)
	        FROM knowledge_rules r WHERE r.id = page.rule_id)
	FROM page JOIN assets a ON a.id = page.entry_id LEFT JOIN knowledge_entries k ON k.asset_id = a.id
	ORDER BY page.state_rank, page.name_key, page.entry_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("listing entries about the asset: %w", err)
	}
	defer rows.Close()
	out := &AboutPage{Entries: []AboutItem{}, ByKind: map[string]int{}, BySource: map[string]int{}}
	now := time.Now()
	var last cursor
	for rows.Next() {
		var (
			sc        summaryScanner
			item      AboutItem
			via, rule []byte
			rank      int16
			nameKey   string
		)
		if err := rows.Scan(sc.targets(&item.Source, &item.Relation, &item.Field, &rank, &nameKey, &via, &rule)...); err != nil {
			return nil, fmt.Errorf("reading entry about the asset: %w", err)
		}
		s, err := sc.summary(now)
		if err != nil {
			return nil, err
		}
		item.Summary = s
		if len(via) > 0 {
			item.Via = &AssetRef{}
			if err := json.Unmarshal(via, item.Via); err != nil {
				return nil, fmt.Errorf("decoding via: %w", err)
			}
		}
		if len(rule) > 0 {
			item.Rule = &Rule{}
			if err := json.Unmarshal(rule, item.Rule); err != nil {
				return nil, fmt.Errorf("decoding rule: %w", err)
			}
		}
		out.Entries = append(out.Entries, item)
		if len(out.Entries) == f.Limit {
			last = cursor{rank: rank, name: nameKey, id: s.AssetID}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out.Entries) > f.Limit {
		out.Entries = out.Entries[:f.Limit]
		out.Next = encodeCursor(last)
	}

	// Totals cover every page, so the counts are taken over the whole candidate set rather than the cut one.
	countRows, err := r.db.Query(ctx, `WITH RECURSIVE `+aboutSources(filterSQL, "", "")+`
	SELECT ek.kind, c.source, COUNT(*) FROM candidates c JOIN knowledge_entries ek ON ek.asset_id = c.entry_id
	WHERE `+sourceSQL+` AND $2::int > 0 GROUP BY 1, 2`, countArgs...)
	if err != nil {
		return nil, fmt.Errorf("counting entries about the asset: %w", err)
	}
	defer countRows.Close()
	for countRows.Next() {
		var kind, source string
		var n int
		if err := countRows.Scan(&kind, &source, &n); err != nil {
			return nil, fmt.Errorf("reading counts: %w", err)
		}
		out.Total += n
		out.ByKind[kind] += n
		out.BySource[source] += n
	}
	return out, countRows.Err()
}

func (r *PostgresRepository) Counts(ctx context.Context) (*Counts, error) {
	rows, err := r.db.Query(ctx, `
		SELECT lower(a.type), COALESCE(k.status, ''), k.effective_from::text, COUNT(*), COUNT(*) FILTER (WHERE `+reviewDueSQL+`)
		FROM assets a LEFT JOIN knowledge_entries k ON k.asset_id = a.id
		WHERE lower(a.type) = ANY($1) AND NOT a.is_stub
		GROUP BY 1, 2, 3`, Types())
	if err != nil {
		return nil, fmt.Errorf("counting knowledge entries: %w", err)
	}
	defer rows.Close()
	c := &Counts{ByKind: map[string]int{}, ByState: map[string]int{}, ByTeam: []TeamCount{}}
	now := time.Now()
	for rows.Next() {
		var (
			typ, status string
			effective   *string
			n, due      int
		)
		if err := rows.Scan(&typ, &status, &effective, &n, &due); err != nil {
			return nil, fmt.Errorf("reading counts: %w", err)
		}
		k, ok := KindOfType(typ)
		if !ok {
			continue
		}
		c.Total += n
		c.ReviewDue += due
		c.ByKind[k.ID] += n
		if state := stateOn(k, status, effective, now); state != "" {
			c.ByState[string(state)] += n
		} else {
			c.Unset += n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	teams, err := r.db.Query(ctx, `
		SELECT t.id::text, t.name, COUNT(*)
		FROM asset_owners ao JOIN teams t ON t.id = ao.team_id JOIN assets a ON a.id = ao.asset_id
		WHERE lower(a.type) = ANY($1) AND NOT a.is_stub
		GROUP BY 1, 2 ORDER BY 3 DESC, 2 LIMIT 50`, Types())
	if err != nil {
		return nil, fmt.Errorf("counting entries by team: %w", err)
	}
	defer teams.Close()
	for teams.Next() {
		var tc TeamCount
		if err := teams.Scan(&tc.ID, &tc.Name, &tc.Count); err != nil {
			return nil, fmt.Errorf("reading team counts: %w", err)
		}
		c.ByTeam = append(c.ByTeam, tc)
	}
	return c, teams.Err()
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
