package datapage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/safetext"
)

// Who may see a page is worked out at every view and never kept: its owner and the people and teams it is shared with, each for as long as they may query the data on it themselves, or whatever they may query when someone who may show data to others shared it.

var (
	// ErrNoData refuses a page to someone it is shared with who may not query the data on it.
	ErrNoData = errors.New("the person may not query the data on the page")
	// ErrLostData refuses a page to its owner, who could query the data when it was made. They may still delete it.
	ErrLostData = fmt.Errorf("%w any longer", ErrNoData)
	// ErrCannotShare refuses a share with someone who may not query the data, from someone who may not show it to them.
	ErrCannotShare = errors.New("only someone who may share pages with people who cannot query can do this")
	// ErrNoSuchPerson is a person or team to share with that is not there, or was switched off.
	ErrNoSuchPerson = errors.New("no such person or team")
	// ErrTooManyShares means a page is shared with as many people and teams as it may be.
	ErrTooManyShares = errors.New("the page is shared with too many people")
	// ErrSearchBusy means one person searched for others more often than they may.
	ErrSearchBusy = errors.New("too many searches for people")
)

// maxShares is how many people and teams one page is shared with.
const maxShares = 100

// The kinds of who a page is shared with.
const (
	SharedWithPerson = "user"
	SharedWithTeam   = "team"
)

// Share is a person or a team that may open a page.
type Share struct {
	Kind string `json:"kind" enums:"user,team"`
	ID   string `json:"id"`
	Name string `json:"name"`
	// Picture is a person's profile picture.
	Picture string `json:"picture,omitempty"`
	// Beyond is whether they see the page also when they may not query its data themselves.
	Beyond bool `json:"beyond"`
} // @name DataPageShare

// Sharing is who may open a page beside its owner.
type Sharing struct {
	Shares []Share `json:"shares"`
	// Found is what Marmot found of the page's data that may be sensitive, in a sentence. Empty when it found nothing.
	Found string `json:"found,omitempty"`
	// WordsHidden is whether nobody sees some of the page's words, since figures they give are gone from its results.
	WordsHidden bool `json:"words_hidden,omitempty"`
	// Link is its link for people outside Marmot.
	Link *SharingLink `json:"link"`
} // @name DataPageSharing

// SharedPage is a page in the list of someone it is shared with.
type SharedPage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Owner is the name of whoever shares it.
	Owner string `json:"owner"`
	// TakenAt is when the figures on it were read.
	TakenAt time.Time `json:"taken_at"`
} // @name DataPageShared

// View is a page as one person may see it.
type View struct {
	*Page
	// Mine is whether they own it. Nobody else changes it.
	Mine bool
	// Owner is the name of whoever shares it, for anyone else.
	Owner string
	// MayQuery is whether they may query its data themselves. Without it they are not to be shown a statement.
	MayQuery bool
	// Shared is whether anyone else may open it, for its owner.
	Shared bool
}

// mayQuery reports whether a person may query everything a page read, asked with the very resources the query service named when it did. For a query that never ran, that is all of its source.
func (s *Service) mayQuery(ctx context.Context, p auth.Principal, results []Result, owner bool) (bool, error) {
	for _, r := range results {
		// Its owner sees nothing of it but that it is missing
		if owner && r.Unread() {
			continue
		}
		resources := r.Resources
		if r.WholeSource {
			resources = append(slices.Clone(resources), dataquery.SourceMRN(r.Source))
		}
		may, err := s.deps.Queries.MayRead(ctx, p, r.Source, resources)
		if errors.Is(err, dataquery.ErrSourceNotFound) && owner {
			// The source was taken out of Marmot, which takes nothing from whoever read it
			may, err = s.deps.Queries.Admits(ctx, p), nil
		}
		if errors.Is(err, dataquery.ErrSourceNotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("checking who may see a page: %w", err)
		}
		if !may {
			return false, nil
		}
	}
	return true, nil
}

// own is the owner's page, for as long as they may query its data.
func (s *Service) own(ctx context.Context, owner auth.Principal, id string) (*Page, error) {
	p, err := s.read(ctx, owner.ID(), id)
	if err != nil {
		return nil, err
	}
	may, err := s.mayQuery(ctx, owner, p.Results, true)
	if err != nil {
		return nil, err
	}
	if !may {
		return nil, ErrLostData
	}
	return p, nil
}

// Open returns a page as a person may see it and notes that it was opened. No query runs.
func (s *Service) Open(ctx context.Context, viewer auth.Principal, id string) (*View, error) {
	if s.seal == nil {
		return nil, ErrNoKey
	}
	if !validID(id) || !isPerson(viewer) {
		return nil, ErrNotFound
	}
	ownerID, err := s.store.ownerOf(ctx, id)
	if err != nil {
		return nil, err
	}
	v := &View{Mine: ownerID == viewer.ID(), MayQuery: true}
	if v.Mine {
		v.Page, err = s.own(ctx, viewer, id)
		// One that cannot be read was opened all the same, and may be readable again with the right key
		if err != nil && !errors.Is(err, ErrUnreadable) {
			return nil, err
		}
	} else if err = s.openShared(ctx, viewer, ownerID, id, v); err != nil {
		return nil, err
	}
	if err := s.store.viewed(ctx, id, s.now()); err != nil {
		log.Warn().Err(err).Str("page", id).Msg("Could not note that a page was opened")
	}
	if err != nil {
		return nil, err
	}
	if v.Mine {
		if v.Shared, err = s.store.isShared(ctx, id, s.now()); err != nil {
			return nil, err
		}
	}
	return v, nil
}

func (s *Service) openShared(ctx context.Context, viewer auth.Principal, ownerID, id string, v *View) error {
	owner, beyond, err := s.store.sharedWith(ctx, viewer.ID(), id)
	if err != nil {
		return err
	}
	v.Owner = owner
	if v.Page, err = s.read(ctx, ownerID, id); err != nil {
		return err
	}
	if v.MayQuery, err = s.mayQuery(ctx, viewer, v.Results, false); err != nil {
		return err
	}
	if !v.MayQuery && !beyond {
		return ErrNoData
	}
	v.CanUndo = false
	return nil
}

// Shared is the pages shared with a person, those last opened first. A page shared only with people who may query its data is left out for someone who may query nothing.
func (s *Service) Shared(ctx context.Context, viewer auth.Principal) ([]SharedPage, error) {
	return s.store.shared(ctx, viewer.ID(), s.deps.Queries.Admits(ctx, viewer))
}

// Sharing is who may open the owner's page.
func (s *Service) Sharing(ctx context.Context, owner auth.Principal, id string) (*Sharing, error) {
	p, err := s.own(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	shares, err := s.store.shares(ctx, id)
	if err != nil {
		return nil, err
	}
	out := &Sharing{Shares: shares, WordsHidden: slices.ContainsFunc(p.Parts, func(part Part) bool { return part.Hidden })}
	// What the catalogue says today counts too, since a table may have been marked after the page was read
	held := s.heldNow(ctx, p).With(heldByText(p)).With(p.held)
	if held.Class != sensitivity.Clean {
		out.Found = held.Why
	}
	out.Link, err = s.linkFor(ctx, owner, p)
	return out, err
}

// heldByText is what the model had read when it wrote the words a page shows.
func heldByText(p *Page) sensitivity.Held {
	held := sensitivity.Held{Class: sensitivity.Clean}
	for _, part := range p.Parts {
		if part.Kind == KindWords && part.Class != "" && !part.Hidden {
			held = held.With(sensitivity.Held{Class: part.Class.Known(), Why: part.Why})
		}
	}
	return held
}

// ShareWith is who the owner shares a page with: a person, as their own principal, or a team by its id.
type ShareWith struct {
	Person auth.Principal
	TeamID string
}

// Share lets a person or a team open the owner's page. beyond is whether the owner may show data to people who cannot query it.
func (s *Service) Share(ctx context.Context, owner auth.Principal, id string, with ShareWith, beyond bool) error {
	p, err := s.own(ctx, owner, id)
	if err != nil {
		return err
	}
	if with.Person == nil {
		if uuid.Validate(with.TeamID) != nil {
			return ErrNoSuchPerson
		}
		return s.noted(owner, id, with, s.store.share(ctx, owner.ID(), id, nil, &with.TeamID, beyond, s.now()))
	}
	if !isPerson(with.Person) || with.Person.ID() == owner.ID() {
		return ErrNoSuchPerson
	}
	if !beyond {
		may, err := s.mayQuery(ctx, with.Person, p.Results, false)
		if err != nil {
			return err
		}
		if !may {
			return ErrCannotShare
		}
	}
	personID := with.Person.ID()
	return s.noted(owner, id, with, s.store.share(ctx, owner.ID(), id, &personID, nil, beyond, s.now()))
}

// noted writes down who shared a page with whom, once it went well.
func (s *Service) noted(owner auth.Principal, id string, with ShareWith, err error) error {
	if err == nil {
		kind, whom := SharedWithTeam, with.TeamID
		if with.Person != nil {
			kind, whom = SharedWithPerson, with.Person.ID()
		}
		log.Info().Str("page", id).Str("user", owner.ID()).Str("with", kind).Str("with_id", whom).Msg("A page was shared")
	}
	return err
}

// Unshare takes a person or a team off the owner's page. It works also for an owner who may no longer query the data.
func (s *Service) Unshare(ctx context.Context, ownerID, id, kind, withID string) error {
	if !validID(id) || uuid.Validate(withID) != nil {
		return ErrNotFound
	}
	return s.store.unshare(ctx, ownerID, id, kind, withID)
}

// Someone is a person or a team a page can be shared with, by no more than it takes to tell them apart.
type Someone struct {
	Kind string `json:"kind" enums:"user,team"`
	ID   string `json:"id"`
	Name string `json:"name"`
	// Username is given only where two of those found have the same name.
	Username string `json:"username,omitempty"`
	// Picture is a person's profile picture.
	Picture string `json:"picture,omitempty"`
} // @name DataPageSomeone

const (
	// minSought is how much of a name it takes to find someone, so the search does not list everyone.
	minSought = 2
	maxFound  = 8
	// searchesPerMinute is how often one person searches, whatever the server's own limits are, since a search reads names they may not list.
	searchesPerMinute = 60
	// shownName is a name as Marmot shows it: one that is an email address only up to its @. Searching looks at nothing else, or a search would tell where someone's address is.
	shownName = `regexp_replace(%s, '(@|＠|%%40)\S+', '', 'gi')`
)

// Find gives people and teams the owner can share a page with, by part of their name. Searching members otherwise takes a permission most people do not have, so it finds no address and few at a time.
func (s *Service) Find(ctx context.Context, owner auth.Principal, id, name string) ([]Someone, error) {
	if !s.searches.Allow(owner.ID(), s.now()) {
		return nil, ErrSearchBusy
	}
	if _, err := s.own(ctx, owner, id); err != nil {
		return nil, err
	}
	if name = strings.TrimSpace(safetext.Clean(name)); utf8.RuneCountInString(name) < minSought {
		return []Someone{}, nil
	}
	return s.store.find(ctx, owner.ID(), id, name)
}

func (s *store) find(ctx context.Context, ownerID, id, name string) ([]Someone, error) {
	rows, err := s.db.Query(ctx, `
		WITH found AS (
			SELECT 'user' AS kind, u.id, `+fmt.Sprintf(shownName, "COALESCE(NULLIF(u.name, ''), u.username)")+` AS name, u.username, COALESCE(u.profile_picture, '') AS picture
			FROM users u
			WHERE (u.active OR EXISTS (SELECT 1 FROM user_invites i WHERE i.user_id = u.id)) AND u.id <> $1 AND u.username NOT IN ('anonymous', 'operator')
				AND NOT EXISTS (SELECT 1 FROM page_shares s WHERE s.page_id = $2 AND s.user_id = u.id)
			UNION ALL
			SELECT 'team', t.id, `+fmt.Sprintf(shownName, "t.name")+`, '', '' FROM teams t
			WHERE NOT EXISTS (SELECT 1 FROM page_shares s WHERE s.page_id = $2 AND s.team_id = t.id)
		), first AS (
			SELECT *, strpos(lower(name), lower($3)) > 1 AS inside FROM found WHERE strpos(lower(name), lower($3)) > 0 ORDER BY inside, name, id LIMIT $4
		)
		SELECT kind, id::text, name, CASE WHEN count(*) OVER (PARTITION BY kind, lower(name)) > 1 THEN split_part(username, '@', 1) ELSE '' END, picture
		FROM first ORDER BY inside, name, id`, ownerID, id, name, maxFound)
	if err != nil {
		return nil, fmt.Errorf("finding someone to share a page with: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Someone, error) {
		var p Someone
		err := row.Scan(&p.Kind, &p.ID, &p.Name, &p.Username, &p.Picture)
		p.Name, p.Username = sensitivity.NoAddress(p.Name), sensitivity.NoAddress(p.Username)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("finding someone to share a page with: %w", err)
	}
	return out, nil
}

func (s *store) isShared(ctx context.Context, id string, now time.Time) (bool, error) {
	var shared bool
	if err := s.db.QueryRow(ctx, `SELECT `+sharedNow+` FROM pages p WHERE p.id = $1`, id, now).Scan(&shared); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("reading who a page is shared with: %w", err)
	}
	return shared, nil
}

// ownerOf is the id of a page's owner.
func (s *store) ownerOf(ctx context.Context, id string) (string, error) {
	var owner string
	err := s.db.QueryRow(ctx, `SELECT owner_id::text FROM pages WHERE id = $1`, id).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("reading a page: %w", err)
	}
	return owner, nil
}

// theirs joins the shares s of a page that are the person's $1, by name or through a team.
const theirs = `(s.user_id = $1 OR s.team_id IN (SELECT team_id FROM team_members WHERE user_id = $1))`

// sharedWith is the owner's name and whether any of the shares that reach a person shows them data they may not query, or ErrNotFound when none does. A page whose owner is gone or switched off is shared with nobody.
func (s *store) sharedWith(ctx context.Context, personID, id string) (owner string, beyond bool, err error) {
	err = s.db.QueryRow(ctx, `
		SELECT COALESCE(NULLIF(o.name, ''), split_part(o.username, '@', 1)), bool_or(s.beyond)
		FROM page_shares s JOIN pages p ON p.id = s.page_id JOIN users o ON o.id = p.owner_id AND o.active
		WHERE s.page_id = $2 AND `+theirs+` GROUP BY o.id`, personID, id).Scan(&owner, &beyond)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrNotFound
	}
	if err != nil {
		return "", false, fmt.Errorf("reading who a page is shared with: %w", err)
	}
	return owner, beyond, nil
}

func (s *store) shared(ctx context.Context, personID string, mayQuery bool) ([]SharedPage, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.id::text, v.title, COALESCE(NULLIF(o.name, ''), split_part(o.username, '@', 1)), t.taken_at
		FROM pages p
		JOIN users o ON o.id = p.owner_id AND o.active
		JOIN page_versions v ON v.page_id = p.id AND v.version = p.current_version
		JOIN page_takes t ON t.id = v.take_id
		WHERE p.owner_id <> $1 AND EXISTS (SELECT 1 FROM page_shares s WHERE s.page_id = p.id AND (s.beyond OR $2) AND `+theirs+`)
		ORDER BY p.last_viewed_at DESC, p.id LIMIT 200`, personID, mayQuery)
	if err != nil {
		return nil, fmt.Errorf("listing shared pages: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SharedPage, error) {
		var p SharedPage
		err := row.Scan(&p.ID, &p.Title, &p.Owner, &p.TakenAt)
		p.Owner = sensitivity.NoAddress(p.Owner)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing shared pages: %w", err)
	}
	return out, nil
}

func (s *store) shares(ctx context.Context, id string) ([]Share, error) {
	rows, err := s.db.Query(ctx, `
		SELECT CASE WHEN u.id IS NULL THEN 'team' ELSE 'user' END, COALESCE(u.id, t.id)::text, COALESCE(NULLIF(u.name, ''), split_part(u.username, '@', 1), t.name), COALESCE(u.profile_picture, ''), s.beyond
		FROM page_shares s LEFT JOIN users u ON u.id = s.user_id LEFT JOIN teams t ON t.id = s.team_id
		WHERE s.page_id = $1 ORDER BY s.created_at, 3`, id)
	if err != nil {
		return nil, fmt.Errorf("reading who a page is shared with: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Share, error) {
		var h Share
		err := row.Scan(&h.Kind, &h.ID, &h.Name, &h.Picture, &h.Beyond)
		h.Name = sensitivity.NoAddress(h.Name)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("reading who a page is shared with: %w", err)
	}
	return out, nil
}

// share adds a person or a team. Shared again by an owner who may show it to anyone, they see it whatever they may query; never less than before.
func (s *store) share(ctx context.Context, ownerID, id string, personID, teamID *string, beyond bool, now time.Time) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := lockPage(ctx, tx, ownerID, id); err != nil {
			return err
		}
		var there bool
		var held int
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM users WHERE id = $2 AND (active OR EXISTS (SELECT 1 FROM user_invites i WHERE i.user_id = users.id))) OR EXISTS (SELECT 1 FROM teams WHERE id = $3),
				(SELECT count(*) FROM page_shares WHERE page_id = $1)`, id, personID, teamID).Scan(&there, &held); err != nil {
			return err
		}
		if !there {
			return ErrNoSuchPerson
		}
		tag, err := tx.Exec(ctx, `
			UPDATE page_shares SET beyond = beyond OR $4 WHERE page_id = $1 AND (user_id = $2 OR team_id = $3)`, id, personID, teamID, beyond)
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
		if held >= maxShares {
			return ErrTooManyShares
		}
		_, err = tx.Exec(ctx, `INSERT INTO page_shares (page_id, user_id, team_id, beyond, created_at) VALUES ($1, $2, $3, $4, $5)`, id, personID, teamID, beyond, now)
		return err
	})
	return named(err, "sharing a page")
}

func (s *store) unshare(ctx context.Context, ownerID, id, kind, withID string) error {
	var column string
	switch kind {
	case SharedWithPerson:
		column = "user_id"
	case SharedWithTeam:
		column = "team_id"
	default:
		return ErrNotFound
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := lockPage(ctx, tx, ownerID, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM page_shares WHERE page_id = $1 AND `+column+` = $2`, id, withID)
		return err
	})
	return named(err, "ending a page's share")
}
