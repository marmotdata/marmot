// Package datapage keeps the pages people make from what their data answered. A page is a list of parts that Marmot's own components draw, over a stored copy of the results it shows, so looking at one never runs a query.
package datapage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrNotFound is a page that does not exist or is someone else's, so ids cannot be probed.
	ErrNotFound = errors.New("page not found")
	// ErrChanged means the page is no longer the one the person was looking at, such as after an edit in another tab.
	ErrChanged = errors.New("the page changed since it was opened")
	// ErrBusy means the page's queries are running already.
	ErrBusy = errors.New("the page is being refreshed already")
	// ErrNothingToUndo means there is no earlier version to step back to.
	ErrNothingToUndo = errors.New("there is nothing to undo")
	// ErrTooManyPages, ErrTooMuchStored and ErrInstanceFull are the bounds on what pages may hold.
	ErrTooManyPages  = errors.New("too many pages")
	ErrTooMuchStored = errors.New("the person's pages hold too much data")
	ErrInstanceFull  = errors.New("the instance's pages hold too much data")
)

// Bounds on what is kept.
const (
	keptVersions   = 10
	keptTakes      = 2
	maxPages       = 50
	maxPersonBytes = 100 << 20
	maxTotalBytes  = 1 << 30
	// viewedStep is how much older the last view must be before a new one is written, so reading a page rarely writes.
	viewedStep = time.Hour
)

type store struct {
	db *pgxpool.Pool
}

// takeRow is one run of a page's queries as it is kept.
type takeRow struct {
	id      string
	takenAt time.Time
	class   string
	why     string
	results []byte
}

// versionRow is what a page says over a take, as it is kept.
type versionRow struct {
	version   int
	takeID    string
	title     string
	parts     []byte
	createdAt time.Time
}

// pageRow is a page with its current version and that version's take.
type pageRow struct {
	id        string
	createdAt time.Time
	canUndo   bool
	versionRow
	take takeRow
}

// Summary is a page in its owner's list.
type Summary struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// TakenAt is when the figures on it were read.
	TakenAt      time.Time `json:"taken_at"`
	LastViewedAt time.Time `json:"last_viewed_at"`
	// Archived is set for a page nobody opened for 90 days. Opening it brings it back.
	Archived bool `json:"archived"`
	// DeletedOn is when an archived page is deleted unless it is opened. Absent until its owner was told of it.
	DeletedOn *time.Time `json:"deleted_on,omitempty"`
	// MadeFrom is the chat message that asked the question it answers.
	MadeFrom *int64 `json:"made_from,omitempty"`
	// Shared is whether anyone else may open it.
	Shared bool `json:"shared"`
} // @name DataPageSummary

// create keeps a new page with its first version, or returns the id of the one the owner already made from the same answer.
func (s *store) create(ctx context.Context, id, ownerID string, madeFrom int64, v versionRow, t takeRow) (string, error) {
	var from *int64
	if madeFrom > 0 {
		from = &madeFrom
	}
	err := within(ctx, s.db, ownerID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO pages (id, owner_id, made_from, current_version, last_version, last_viewed_at, created_at)
			VALUES ($1, $2, $3, $4, $4, $5, $5)`, id, ownerID, from, v.version, v.createdAt); err != nil {
			return err
		}
		if err := insertTake(ctx, tx, id, t); err != nil {
			return err
		}
		return insertVersion(ctx, tx, id, v)
	})
	if err != nil {
		// The same answer twice at once: whichever came second gets the page of the first, also when that was the last there was room for
		if madeFrom > 0 {
			if id, err := s.madeFrom(ctx, ownerID, madeFrom); err == nil {
				return id, nil
			}
		}
		return "", fmt.Errorf("saving a page: %w", err)
	}
	return id, nil
}

// madeFrom is the page the owner made from an answer, or ErrNotFound.
func (s *store) madeFrom(ctx context.Context, ownerID string, messageID int64) (string, error) {
	var id string
	err := s.db.QueryRow(ctx, `SELECT id::text FROM pages WHERE owner_id = $1 AND made_from = $2`, ownerID, messageID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("looking for a page: %w", err)
	}
	return id, nil
}

// usage is what pages hold: a person's, and in bytes those of everyone.
type usage struct {
	pages      int
	own, total int64
}

func used(ctx context.Context, db interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, ownerID string) (usage, error) {
	var u usage
	err := db.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM pages WHERE owner_id = $1), COALESCE(sum(size) FILTER (WHERE owner_id = $1), 0), COALESCE(sum(size), 0)
		FROM (
			SELECT p.owner_id, octet_length(t.results) AS size FROM page_takes t JOIN pages p ON p.id = t.page_id
			UNION ALL
			SELECT p.owner_id, octet_length(v.parts) FROM page_versions v JOIN pages p ON p.id = v.page_id
		) kept`, ownerID).Scan(&u.pages, &u.own, &u.total)
	return u, err
}

// room refuses one more page for someone who has as much as they may keep.
func (s *store) room(ctx context.Context, ownerID string) error {
	u, err := used(ctx, s.db, ownerID)
	if err != nil {
		return fmt.Errorf("measuring pages: %w", err)
	}
	switch {
	case u.pages >= maxPages:
		return ErrTooManyPages
	case u.own >= maxPersonBytes:
		return ErrTooMuchStored
	case u.total >= maxTotalBytes:
		return ErrInstanceFull
	}
	return nil
}

// within makes a change to a person's pages and takes it back when it leaves more than they or the instance may keep. A change that takes no more than it frees is never refused. Changes wait for each other, so two at once cannot both slip under a bound.
func within(ctx context.Context, db *pgxpool.Pool, ownerID string, change func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('pages', 0))`); err != nil {
			return err
		}
		before, err := used(ctx, tx, ownerID)
		if err != nil {
			return err
		}
		if err := change(tx); err != nil {
			return err
		}
		after, err := used(ctx, tx, ownerID)
		if err != nil {
			return err
		}
		switch {
		case after.pages > maxPages && after.pages > before.pages:
			return ErrTooManyPages
		case after.own > maxPersonBytes && after.own > before.own:
			return ErrTooMuchStored
		case after.total > maxTotalBytes && after.total > before.total:
			return ErrInstanceFull
		}
		return nil
	})
}

func insertTake(ctx context.Context, tx pgx.Tx, pageID string, t takeRow) error {
	_, err := tx.Exec(ctx, `INSERT INTO page_takes (id, page_id, taken_at, class, class_why, results) VALUES ($1, $2, $3, $4, $5, $6)`,
		t.id, pageID, t.takenAt, t.class, t.why, t.results)
	return err
}

func insertVersion(ctx context.Context, tx pgx.Tx, pageID string, v versionRow) error {
	_, err := tx.Exec(ctx, `INSERT INTO page_versions (page_id, version, take_id, title, parts, created_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		pageID, v.version, v.takeID, v.title, v.parts, v.createdAt)
	return err
}

// page is the owner's page as it stands, or ErrNotFound.
func (s *store) page(ctx context.Context, ownerID, id string) (*pageRow, error) {
	p := &pageRow{}
	err := s.db.QueryRow(ctx, `
		SELECT p.id::text, p.created_at, v.version, v.take_id::text, v.title, v.parts, v.created_at,
			t.id::text, t.taken_at, t.class, t.class_why, t.results,
			EXISTS (SELECT 1 FROM page_versions e WHERE e.page_id = p.id AND e.version < v.version)
		FROM pages p
		JOIN page_versions v ON v.page_id = p.id AND v.version = p.current_version
		JOIN page_takes t ON t.id = v.take_id
		WHERE p.id = $1 AND p.owner_id = $2`, id, ownerID).Scan(
		&p.id, &p.createdAt, &p.version, &p.takeID, &p.title, &p.parts, &p.versionRow.createdAt,
		&p.take.id, &p.take.takenAt, &p.take.class, &p.take.why, &p.take.results, &p.canUndo)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading a page: %w", err)
	}
	return p, nil
}

// viewed notes that the owner opened the page, which also takes it out of the archive.
func (s *store) viewed(ctx context.Context, id string, now time.Time) error {
	if _, err := s.db.Exec(ctx, `
		UPDATE pages SET last_viewed_at = $2, archived_at = NULL, warned_at = NULL
		WHERE id = $1 AND (archived_at IS NOT NULL OR last_viewed_at < $3)`, id, now, now.Add(-viewedStep)); err != nil {
		return fmt.Errorf("noting that a page was opened: %w", err)
	}
	return nil
}

// list is the owner's pages, the last opened first. There are never more than maxPages of them.
// sharedNow is whether anyone else may open the page p at $2.
const sharedNow = `(EXISTS (SELECT 1 FROM page_shares WHERE page_id = p.id) OR EXISTS (SELECT 1 FROM page_links WHERE page_id = p.id AND ends_at > $2))`

func (s *store) list(ctx context.Context, ownerID string, now time.Time) ([]Summary, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.id::text, v.title, t.taken_at, p.last_viewed_at, p.archived_at, p.warned_at, p.made_from, `+sharedNow+`
		FROM pages p
		JOIN page_versions v ON v.page_id = p.id AND v.version = p.current_version
		JOIN page_takes t ON t.id = v.take_id
		WHERE p.owner_id = $1 ORDER BY p.archived_at IS NOT NULL, p.last_viewed_at DESC, p.id`, ownerID, now)
	if err != nil {
		return nil, fmt.Errorf("listing pages: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Summary, error) {
		var p Summary
		var archived, warned *time.Time
		err := row.Scan(&p.ID, &p.Title, &p.TakenAt, &p.LastViewedAt, &archived, &warned, &p.MadeFrom, &p.Shared)
		p.Archived = archived != nil
		// Nothing goes before its owner was told, so until then there is no day to give. It comes later when Marmot was off for a while
		if p.Archived && warned != nil {
			on := archived.Add(purgeAfter)
			if week := warned.Add(warnBefore); week.After(on) {
				on = week
			}
			p.DeletedOn = &on
		}
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing pages: %w", err)
	}
	return out, nil
}

// next saves a version after base, which must still be the current one, over a new take when t is given. Older versions and takes past what is kept go, and a version whose take went goes with it, so an undo always has its results.
func (s *store) next(ctx context.Context, ownerID, id string, base int, v versionRow, t *takeRow) error {
	err := within(ctx, s.db, ownerID, func(tx pgx.Tx) error {
		current, err := lockPage(ctx, tx, ownerID, id)
		if err != nil {
			return err
		}
		if current != base {
			return ErrChanged
		}
		if err := tx.QueryRow(ctx, `UPDATE pages SET last_version = last_version + 1, current_version = last_version + 1 WHERE id = $1 RETURNING current_version`, id).Scan(&v.version); err != nil {
			return err
		}
		if t != nil {
			if err := insertTake(ctx, tx, id, *t); err != nil {
				return err
			}
		}
		if err := insertVersion(ctx, tx, id, v); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM page_versions WHERE page_id = $1 AND version NOT IN (
				SELECT version FROM page_versions WHERE page_id = $1 ORDER BY version DESC LIMIT $2)`, id, keptVersions); err != nil {
			return err
		}
		return dropTakes(ctx, tx, id)
	})
	return named(err, "saving a page")
}

// dropTakes removes the page's takes no version shows, then all but the newest that are kept, each with the versions over it.
func dropTakes(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM page_takes t WHERE t.page_id = $1 AND NOT EXISTS (SELECT 1 FROM page_versions v WHERE v.take_id = t.id)`, id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		DELETE FROM page_takes WHERE page_id = $1 AND id NOT IN (
			SELECT take_id FROM page_versions WHERE page_id = $1 GROUP BY take_id ORDER BY max(version) DESC LIMIT $2)`, id, keptTakes)
	return err
}

// undo drops the version the person looks at and goes back to the one before it.
func (s *store) undo(ctx context.Context, ownerID, id string, base int) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		current, err := lockPage(ctx, tx, ownerID, id)
		if err != nil {
			return err
		}
		if current != base {
			return ErrChanged
		}
		tag, err := tx.Exec(ctx, `
			UPDATE pages SET current_version = e.version
			FROM (SELECT version FROM page_versions WHERE page_id = $1 AND version < $2 ORDER BY version DESC LIMIT 1) e
			WHERE id = $1`, id, current)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNothingToUndo
		}
		if _, err := tx.Exec(ctx, `DELETE FROM page_versions WHERE page_id = $1 AND version = $2`, id, current); err != nil {
			return err
		}
		return dropTakes(ctx, tx, id)
	})
	return named(err, "undoing a change to a page")
}

// lockPage holds the owner's page until the transaction ends and returns its current version.
func lockPage(ctx context.Context, tx pgx.Tx, ownerID, id string) (int, error) {
	var current int
	err := tx.QueryRow(ctx, `SELECT current_version FROM pages WHERE id = $1 AND owner_id = $2 FOR UPDATE`, id, ownerID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return current, err
}

// claim marks the page as being refreshed until until, unless it is already.
func (s *store) claim(ctx context.Context, ownerID, id string, now, until time.Time) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE pages SET busy_until = $4 WHERE id = $1 AND owner_id = $2 AND (busy_until IS NULL OR busy_until < $3)`, id, ownerID, now, until)
	if err != nil {
		return fmt.Errorf("starting to refresh a page: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrBusy
	}
	return nil
}

// release ends a claim, if it is still the one that was made until until.
func (s *store) release(ctx context.Context, id string, until time.Time) error {
	if _, err := s.db.Exec(ctx, `UPDATE pages SET busy_until = NULL WHERE id = $1 AND busy_until = $2`, id, until); err != nil {
		return fmt.Errorf("ending a page's refresh: %w", err)
	}
	return nil
}

// remove deletes the owner's page with its versions and results.
func (s *store) remove(ctx context.Context, ownerID, id string) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM pages WHERE id = $1 AND owner_id = $2`, id, ownerID)
	if err != nil {
		return fmt.Errorf("deleting a page: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// named wraps an error of the database with what was being done, and leaves nil as it is.
func named(err error, doing string) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", doing, err)
}
