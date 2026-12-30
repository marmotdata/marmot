package land

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/auth"
)

func init() { newLander = func(_ *testing.T, db *pgxpool.Pool) lander { return judged{db} } }

// judged is this package as the judge speaks to it.
type judged struct{ db *pgxpool.Pool }

// Place says again what changed, which the database has listed by itself, and with no ids has everything looked at.
func (j judged) Place(ctx context.Context, ids ...string) error {
	if _, err := j.db.Exec(ctx, `INSERT INTO land_changed (asset_id) SELECT unnest($1::text[]) UNION ALL SELECT id FROM assets WHERE cardinality($1::text[]) = 0`, append([]string{}, ids...)); err != nil {
		return err
	}
	if err := Refresh(ctx, j.db); err != nil {
		return err
	}
	return markLand(ctx, j.db, true)
}

func (j judged) Lies(ctx context.Context) (map[string]lying, error) {
	rows, err := j.db.Query(ctx, `SELECT asset_id, COALESCE(place_id::text, ''), COALESCE(inner_id::text, ''), rule FROM land_members WHERE rule <> 'holds'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]lying{}
	for rows.Next() {
		var id string
		var l lying
		if err := rows.Scan(&id, &l.Place, &l.Inner, &l.Rule); err != nil {
			return nil, err
		}
		out[id] = l
	}
	return out, rows.Err()
}

type seeing func(string) bool

func (s seeing) SeesEverything(context.Context, auth.Principal) (bool, error) { return s == nil, nil }
func (s seeing) Sees(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = s(id)
	}
	return out, nil
}

// Get answers as the handler does, whose own tests hold it to that.
func (j judged) Get(ctx context.Context, path string, sees func(string) bool) (int, []byte) {
	s := NewStore(j.db, seeing(sees))
	var body any
	var err error
	if id, one := strings.CutPrefix(path, "/api/v1/land/"); one {
		body, err = s.Place(ctx, nil, id, "", 50)
	} else {
		body, err = s.Overview(ctx, nil)
	}
	if errors.Is(err, ErrNotFound) {
		return http.StatusNotFound, []byte(`{"error":"Place not found"}`)
	}
	if err != nil {
		return http.StatusInternalServerError, []byte(err.Error())
	}
	b, err := json.Marshal(body)
	if err != nil {
		return http.StatusInternalServerError, []byte(err.Error())
	}
	return http.StatusOK, b
}
