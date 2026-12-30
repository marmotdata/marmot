package tablefacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/ownership"
	"github.com/marmotdata/marmot/internal/core/sight"
)

// replacedSource stands where the lines somebody turned off have an ID, as what a person said of a whole table is kept beside those: it outlasts runs and comes back with the table.
const replacedSource = "replaced by"

// ErrSaidOpposite means that a table which is to be replaced is itself said to replace the other.
var ErrSaidOpposite = errors.New("the other table is said to be replaced by this one")

// ErrNotATable means that something is none that another can stand in for.
var ErrNotATable = errors.New("not two tables")

// replacedWord is what a person said, as it is stored. The new table is found by its ID and, once that is gone, by its MRN, so that it holds for one that was deleted and catalogued again.
type replacedWord struct {
	To          string `json:"to"`
	MRN         string `json:"mrn"`
	By          string `json:"by"`
	ByID        string `json:"by_id"`
	Confirmed   bool   `json:"confirmed,omitempty"`
	ConfirmedBy string `json:"confirmed_by,omitempty"`
}

// successor is a word with the table it leads to as that is now.
type successor struct {
	replacedWord
	id, mrn, name string
	at            time.Time
	owned         bool
}

// weaker reports whether of two words that contradict each other this one gives way: to a confirmed one, else to a later one.
func (s successor) weaker(than successor) bool {
	if s.Confirmed != than.Confirmed {
		return !s.Confirmed
	}
	return s.at.Before(than.at)
}

const saidReplaced = `f.schema_name = '' AND f.field_path = '' AND f.kind = '` + kindRefused + `' AND f.source = '` + replacedSource + `'`

// standsFor is the asset that a word f leads to.
const standsFor = `SELECT a.id, a.mrn, COALESCE(a.name, a.mrn) AS name FROM assets a WHERE NOT a.is_stub AND a.id = COALESCE(
	(SELECT id FROM assets WHERE id = f.fact->>'to'), (SELECT id FROM assets WHERE mrn = marmot_resolve_asset_mrn(f.fact->>'mrn')))`

// hasOwner is whether anybody can answer for the asset $1 or an SQL expression: a person, or a team with one, whose account isn't closed.
func hasOwner(assetID string) string {
	return `EXISTS (SELECT 1 FROM asset_owners o LEFT JOIN team_members m ON m.team_id = o.team_id JOIN users u ON u.id = COALESCE(o.user_id, m.user_id)
		WHERE o.asset_id = ` + assetID + ` AND NOT ` + ownership.ClosedSQL + `)`
}

// successors are the words about some tables and about all that these lead to, by the table that is replaced. Words that lead round in a circle lose their weakest, so whoever follows them comes to an end.
func successors(ctx context.Context, db sight.Querier, assetIDs []string) (map[string]successor, error) {
	rows, err := db.Query(ctx, `
		WITH RECURSIVE link AS (
			SELECT f.asset_id AS old, n.id AS new FROM asset_facts f, LATERAL (`+standsFor+`) n WHERE f.asset_id = ANY($1) AND `+saidReplaced+`
			UNION
			SELECT f.asset_id, n.id FROM link JOIN asset_facts f ON f.asset_id = link.new, LATERAL (`+standsFor+`) n WHERE `+saidReplaced+`
		)
		SELECT f.asset_id, f.fact, f.measured_at, n.id, n.mrn, n.name, `+hasOwner("f.asset_id")+`
		FROM link JOIN asset_facts f ON f.asset_id = link.old, LATERAL (`+standsFor+`) n WHERE `+saidReplaced, assetIDs)
	if err != nil {
		return nil, fmt.Errorf("reading what replaces tables: %w", err)
	}
	next := map[string]successor{}
	var old string
	var raw []byte
	var s successor
	if _, err := pgx.ForEachRow(rows, []any{&old, &raw, &s.at, &s.id, &s.mrn, &s.name, &s.owned}, func() error {
		s.replacedWord = replacedWord{}
		if err := json.Unmarshal(raw, &s.replacedWord); err != nil {
			return err
		}
		next[old] = s
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading what replaces tables: %w", err)
	}
	withoutCircles(next)
	return next, nil
}

func withoutCircles(next map[string]successor) {
	done := map[string]bool{}
	for start := range next {
		var path []string
		at := start
		for ; !done[at] && !slices.Contains(path, at); at = next[at].id {
			if _, ok := next[at]; !ok {
				break
			}
			path = append(path, at)
		}
		if i := slices.Index(path, at); i >= 0 {
			weakest := path[i]
			for _, id := range path[i+1:] {
				if a, b := next[id], next[weakest]; a.weaker(b) || !b.weaker(a) && id < weakest {
					weakest = id
				}
			}
			delete(next, weakest)
		}
		for _, id := range path {
			done[id] = true
		}
	}
}

// Replaced says of some tables, by ID, which one somebody said replaces them. Whoever may not view that one is told nothing of it, and sees is what they may view. What is said holds until it is taken back, whether or not Marmot counts anything.
func (r *Reader) Replaced(ctx context.Context, sees Sees, assetIDs ...string) (map[string]*asset.Replaced, error) {
	if r == nil || len(assetIDs) == 0 {
		return nil, nil
	}
	next, err := successors(ctx, r.store.db, assetIDs)
	if err != nil || len(next) == 0 {
		return nil, err
	}
	var mrns []string
	for _, s := range next {
		if !slices.Contains(mrns, s.mrn) {
			mrns = append(mrns, s.mrn)
		}
	}
	seen, err := sees(ctx, mrns)
	if err != nil {
		return nil, fmt.Errorf("asking which tables somebody may view: %w", err)
	}
	out := map[string]*asset.Replaced{}
	for _, id := range assetIDs {
		var is *asset.Replaced
		confirmed := true
		for s, ok := next[id]; ok && seen[s.mrn]; s, ok = next[s.id] {
			by := asset.ReplacedBy{ID: s.id, MRN: s.mrn, Name: s.name, SaidBy: s.By, SaidAt: s.at, Confirmed: s.Confirmed, ConfirmedBy: s.ConfirmedBy, Owned: s.owned}
			if is == nil {
				is = &asset.Replaced{ReplacedBy: by, SaidByID: s.ByID}
			} else {
				is.Then = &by
			}
			if confirmed = confirmed && s.Confirmed; confirmed {
				is.Newer = append([]string{s.id}, is.Newer...)
			}
		}
		if is != nil {
			out[id] = is
		}
	}
	return out, nil
}

// MayConfirm reports whether a person's word would confirm what another said of a table: an owner's does, and anybody else's where there is no owner.
func (r *Reader) MayConfirm(ctx context.Context, assetID, personID string, is *asset.Replaced) (bool, error) {
	if r == nil || is == nil || is.Confirmed {
		return false, nil
	}
	owner, _, err := ownerOf(ctx, r.store.db, assetID, personID)
	return owner || !is.Owned && personID != is.SaidByID, err
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ownerOf reports whether a person owns an asset, by themselves or in a team, and whether anybody does.
func ownerOf(ctx context.Context, db rowQuerier, assetID, personID string) (is, owned bool, err error) {
	err = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM asset_owners o LEFT JOIN team_members m ON m.team_id = o.team_id WHERE o.asset_id = $1 AND $2 IN (o.user_id::text, m.user_id::text)), `+hasOwner("$1"), assetID, personID).Scan(&is, &owned)
	if err != nil {
		return false, false, fmt.Errorf("reading who owns a table: %w", err)
	}
	return is, owned, nil
}

// holdsRows reports whether an asset is a table or something that is read like one.
func holdsRows(a *asset.Asset) bool {
	kind := strings.ToLower(a.Type)
	return a.MRN != nil && !a.IsStub && slices.ContainsFunc([]string{"table", "view", "dataset"}, func(k string) bool { return strings.Contains(kind, k) })
}

// SayReplaced keeps a person's word that a table is replaced by another, which they may view. Saying what somebody else said already confirms it, where MayConfirm says so, and leaves the first name. news is set when the table's owners don't know of it yet.
func (r *Reader) SayReplaced(ctx context.Context, old, by *asset.Asset, personID, person string) (news bool, err error) {
	if r == nil || old.ID == by.ID || !holdsRows(old) || !holdsRows(by) {
		return false, ErrNotATable
	}
	err = pgx.BeginFunc(ctx, r.store.db, func(tx pgx.Tx) error {
		// Two who say it at once are the first and the second
		if held, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 FOR NO KEY UPDATE`, old.ID); err != nil {
			return fmt.Errorf("holding a table: %w", err)
		} else if held.RowsAffected() == 0 {
			return asset.ErrAssetNotFound
		}
		owner, owned, err := ownerOf(ctx, tx, old.ID, personID)
		if err != nil {
			return err
		}
		next, err := successors(ctx, tx, []string{old.ID})
		if err != nil {
			return err
		}
		word, at := replacedWord{To: by.ID, MRN: *by.MRN, By: person, ByID: personID, Confirmed: owner}, r.now()
		if was, ok := next[old.ID]; ok && was.id == by.ID {
			if was.Confirmed || !owner && (owned || was.ByID == personID) {
				return nil
			}
			word, at = was.replacedWord, was.at
			if word.Confirmed = true; word.ByID != personID {
				word.ConfirmedBy = person
			}
		} else {
			news = !owner
		}
		raw, err := json.Marshal(word)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO asset_facts (asset_id, field_path, kind, fact, source, measured_at) VALUES ($1, '', '`+kindRefused+`', $2, '`+replacedSource+`', $3)
			ON CONFLICT (asset_id, schema_name, field_path, kind, source) DO UPDATE SET fact = EXCLUDED.fact, measured_at = EXCLUDED.measured_at`, old.ID, raw, at); err != nil {
			return fmt.Errorf("keeping that a table is replaced: %w", err)
		}
		if next, err = successors(ctx, tx, []string{old.ID}); err != nil {
			return err
		}
		if _, holds := next[old.ID]; !holds {
			return ErrSaidOpposite
		}
		return nil
	})
	return news && err == nil, err
}

// TakeBackReplaced forgets that a table is replaced.
func (r *Reader) TakeBackReplaced(ctx context.Context, assetID string) error {
	if r == nil {
		return nil
	}
	if _, err := r.store.db.Exec(ctx, `DELETE FROM asset_facts f WHERE f.asset_id = $1 AND `+saidReplaced, assetID); err != nil {
		return fmt.Errorf("taking back that a table is replaced: %w", err)
	}
	return nil
}
