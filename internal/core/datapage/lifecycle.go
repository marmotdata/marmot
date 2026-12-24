package datapage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/safetext"
)

// How long an unused page lasts: archived after archiveAfter without being opened and deleted purgeAfter later, with a second notice warnBefore ahead of that. Opening it at any time before starts its count again.
const (
	archiveAfter = 90 * 24 * time.Hour
	purgeAfter   = 30 * 24 * time.Hour
	warnBefore   = 7 * 24 * time.Hour
	// spareDay is how much longer a page stays than its owner is told, since the day named ends later west of Greenwich.
	spareDay      = 24 * time.Hour
	sweepInterval = time.Hour
)

// Notifier tells people about their pages. notification.Service is one.
type Notifier interface {
	// CreateSync returns once the notice is kept, where Create only queues it.
	CreateSync(ctx context.Context, input notification.CreateNotificationInput) (int, error)
}

// errNotReached is an owner who switched off the notices that would tell them.
var errNotReached = errors.New("the owner gets no notices")

// Start begins archiving and deleting unused pages hourly, on one replica at a time.
func (s *Service) Start(ctx context.Context) {
	s.sweeper = background.NewSingletonTask(background.SingletonConfig{
		Name: "page-retention", DB: s.store.db, Interval: sweepInterval, InitialDelay: 6 * time.Minute,
		TaskFn: func(ctx context.Context) error { return s.Sweep(ctx, s.now()) },
	})
	s.sweeper.Start(ctx)
}

// Stop ends what Start began.
func (s *Service) Stop() {
	if s.sweeper != nil {
		s.sweeper.Stop()
	}
}

// Sweep archives, warns about and deletes the pages whose time for it has come at now. A step that fails is taken up by the next sweep.
func (s *Service) Sweep(ctx context.Context, now time.Time) error {
	links := s.store.endLinks(ctx, now)
	// Without its key the server can open no page, which is not to be held against one
	if s.seal == nil {
		return links
	}
	archived := s.notify(ctx, false, `
		UPDATE pages SET archived_at = $2, warned_at = NULL
		WHERE owner_id = $1 AND archived_at IS NULL AND last_viewed_at <= $3
		RETURNING id::text, current_version`,
		`SELECT DISTINCT owner_id::text FROM pages WHERE archived_at IS NULL AND last_viewed_at <= $1`, now, now.Add(-archiveAfter),
		func(pages string, many bool) (string, string) {
			was, it := " was archived", "It is"
			if many {
				was, it = " were archived", "They are"
			}
			return pages + was, fmt.Sprintf("You have not opened %s for 90 days. %s deleted on %s unless you open %s.", them(many), it, now.Add(purgeAfter).Format("2 January 2006"), them(many))
		})
	warned := s.notify(ctx, true, `
		UPDATE pages SET warned_at = $2
		WHERE owner_id = $1 AND warned_at IS NULL AND archived_at <= $3
		RETURNING id::text, current_version`,
		`SELECT DISTINCT owner_id::text FROM pages WHERE warned_at IS NULL AND archived_at <= $1`, now, now.Add(warnBefore-purgeAfter),
		func(pages string, many bool) (string, string) {
			return pages + " will be deleted in a week", fmt.Sprintf("Open %s before %s to keep %s.", them(many), now.Add(warnBefore).Format("2 January 2006"), them(many))
		})
	// A page is only deleted a week after its owner was told, also when Marmot was off for a while, so that of someone who gets no such notices stays in the archive. Nobody can open those of an account that is gone, so they go on the same day without a word
	tag, err := s.store.db.Exec(ctx, `DELETE FROM pages WHERE archived_at <= $1 AND warned_at <= $2`, now.Add(-purgeAfter-spareDay), now.Add(-warnBefore-spareDay))
	if err != nil {
		err = fmt.Errorf("deleting unused pages: %w", err)
	} else if n := tag.RowsAffected(); n > 0 {
		log.Info().Int64("pages", n).Msg("Deleted unused pages")
	}
	return errors.Join(links, archived, warned, err)
}

func them(many bool) string {
	if many {
		return "them"
	}
	return "it"
}

// notify makes one change to the pages of each owner it is due for, and tells them once whatever number of pages that is. mark returns the pages it changed; who finds the owners. The change is taken back when telling them failed and, with mustReach, also when they get no such notices. An owner whose account is gone is nobody to tell.
func (s *Service) notify(ctx context.Context, mustReach bool, mark, who string, now, due time.Time, say func(pages string, many bool) (title, message string)) error {
	rows, err := s.store.db.Query(ctx, who, due)
	if err != nil {
		return fmt.Errorf("looking for unused pages: %w", err)
	}
	owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("looking for unused pages: %w", err)
	}
	var failed []error
	for _, owner := range owners {
		err := pgx.BeginFunc(ctx, s.store.db, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `
				WITH due AS (`+mark+`)
				SELECT due.id, v.title FROM due JOIN page_versions v ON v.page_id = due.id::uuid AND v.version = due.current_version ORDER BY v.title`, owner, now, due)
			if err != nil {
				return err
			}
			pages, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Title string }])
			if err != nil || len(pages) == 0 {
				return err
			}
			var there bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id::text = $1)`, owner).Scan(&there); err != nil || !there {
				return err
			}
			named, link := fmt.Sprintf("%d of your pages", len(pages)), "/pages"
			if len(pages) == 1 {
				named, link = "Your page “"+safetext.Truncate(pages[0].Title, 120)+"”", "/pages/"+pages[0].ID
			}
			title, message := say(named, len(pages) > 1)
			reached, err := s.deps.Notifier.CreateSync(ctx, notification.CreateNotificationInput{
				Recipients: []notification.Recipient{{Type: notification.RecipientTypeUser, ID: owner}},
				Type:       notification.TypeSystem, Title: title, Message: message, Data: map[string]any{"link": link},
			})
			if err == nil && reached == 0 && mustReach {
				return errNotReached
			}
			return err
		})
		if err != nil && !errors.Is(err, errNotReached) {
			failed = append(failed, fmt.Errorf("telling the owner of an unused page: %w", err))
		}
	}
	return errors.Join(failed...)
}
