package datapage

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/settings"
)

// A page's link opens it for anyone who has it, without signing in, while an administrator allows such links at all. Whether it still may is worked out at every view: nothing on the page is sensitive, its owner is there and may query its data.

var (
	// ErrLinksOff refuses a link while no administrator allows them.
	ErrLinksOff = errors.New("links for people outside Marmot are off")
	// ErrNoLink is all anyone learns of a link that does not open a page, whatever the reason.
	ErrNoLink = errors.New("the link opens no page")
	// ErrLinkBusy is a link opened more often than it may be.
	ErrLinkBusy = errors.New("the link was opened too often")
	// ErrLinkDays refuses a link that would last for another time than LinkDays.
	ErrLinkDays = errors.New("a link lasts 7 or 30 days")
)

// Refusal is why a page can have no link, or why the one it has opens nothing at present.
type Refusal struct {
	// For is what stands against it: data or text that may be sensitive, figures read when their data was (read), rows picked by something sensitive, which can be those of one person (filter), data marked as internal (internal), or a source that is closed to queries (source).
	For string `json:"for" enums:"data,read,text,filter,internal,source"`
	// Why is what Marmot found, in a sentence without its subject. Empty for a source.
	Why string `json:"why,omitempty"`
} // @name DataPageLinkRefusal

func (r *Refusal) Error() string {
	return "the page can have no link because of its " + r.For + ": " + r.Why
}

// LinkDays are how many days a link may last, the usual first.
var LinkDays = []int{7, 30}

const (
	// linkSetting is the instance setting that holds linkSettings.
	linkSetting = "pages.links"
	// linkBytes is how much of a link is random.
	linkBytes = 32
	// viewsPerMinute is how often one link is opened at once, and how many of those come back each minute.
	viewsPerMinute = 60
)

// linkSettings is what an administrator decides about links. Without a stored one they are off.
type linkSettings struct {
	Allowed bool `json:"allowed"`
}

// Link is a page's link as its owner and administrators see it. What it holds is shown once, when it is made.
type Link struct {
	EndsAt time.Time `json:"ends_at"`
	// Days is how long it was made for.
	Days int `json:"days"`
	// Openings is how often the page was opened with it.
	Openings int64 `json:"openings"`
} // @name DataPageLink

// SharingLink is what there is to know of a page's link before and after making one.
type SharingLink struct {
	// Allowed is whether an administrator allows links for people outside Marmot.
	Allowed bool `json:"allowed"`
	// Refused is why this page can have none, or why the one it has opens nothing at present. Absent when it can.
	Refused *Refusal `json:"refused,omitempty"`
	// Current is the link the page has.
	Current *Link `json:"current,omitempty"`
} // @name DataPageSharingLink

// OutsideView is a page as someone with its link sees it.
type OutsideView struct {
	*Page
	// Owner is the name of whoever shares it.
	Owner string
}

func hashOf(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// heldNow is what the catalogue says today of the results a page shows.
func (s *Service) heldNow(ctx context.Context, p *Page) sensitivity.Held {
	held, _, _ := s.said(ctx, p)
	return held
}

// neverRead is what stands for a result whose query never ran: the words may give its figures, and nothing tells what they were read from.
var neverRead = sensitivity.Held{Class: sensitivity.UntracedText, Why: "One of its results could not be read"}

// said is what the catalogue says today of the results a page shows, with the labels on what they read and what sensitive value one of them picks its rows by.
func (s *Service) said(ctx context.Context, p *Page) (held sensitivity.Held, labels []Label, pickedBy string) {
	held = sensitivity.Held{Class: sensitivity.Clean}
	for _, r := range p.Results {
		if r.Unread() {
			held = held.With(neverRead)
			continue
		}
		names := make([]string, 0, len(r.Columns))
		for _, c := range r.Columns {
			names = append(names, c.Name)
		}
		held = held.With(s.deps.Classifier.Classify(ctx, sensitivity.Origin{
			Kind: sensitivity.Rows, Source: r.Source, Statement: r.Statement, MRNs: r.Resources, Columns: names, Address: sensitivity.HoldsAddress(r.Rows),
		}))
		now, err := s.deps.Catalog.Said(ctx, r.Statement, names, r.Resources)
		if err != nil {
			log.Warn().Err(err).Str("page", p.ID).Msg("Could not read the catalog to check a page")
			held = held.With(sensitivity.Held{Class: sensitivity.Sensitive, Why: "Marmot could not read its catalog"})
			continue
		}
		// The page still shows a column by its old name, and what is said of it under the new one would go unseen
		if slices.ContainsFunc(r.Listed, func(c string) bool { return !slices.Contains(now.Listed, c) }) {
			held = held.With(sensitivity.Held{Class: sensitivity.UntracedText, Why: "Read a column that was renamed or is no longer in the catalog"})
		}
		labels = append(labels, now.Labels...)
		pickedBy = cmp.Or(pickedBy, now.PickedBy)
	}
	return held, labels, pickedBy
}

var (
	// internalLabel is a tag or a term that keeps data within the company, such as "Internal", "internal-only" or "classification:internal". "Internal audit" and "Internal rate of return" only have the word in their name.
	internalLabel = regexp.MustCompile(`^(?:.* )?internal(?: (?:use|only|staff|data|information|confidential|true|yes|\p{L}?\d))*$`)
	notInternal   = regexp.MustCompile(`\b(?:not|non|no longer) internal\b`)
	innerCapital  = regexp.MustCompile(`(\p{Ll})(\p{Lu})`)
	betweenWords  = regexp.MustCompile(`[^\p{L}\p{N}]+`)
)

func isInternal(label string) bool {
	l := strings.TrimSpace(betweenWords.ReplaceAllString(strings.ToLower(innerCapital.ReplaceAllString(label, "$1 $2")), " "))
	return internalLabel.MatchString(l) && !notInternal.MatchString(l)
}

// internal is why a page is for people inside only, or empty when no label says so. It stops a link and no share, since colleagues are inside.
func (s *Service) internal(ctx context.Context, labels []Label) (string, error) {
	var terms []string
	for _, l := range labels {
		switch {
		case isInternal(l.Name) && l.Term:
			return "Read " + l.On + ", marked " + l.Name, nil
		case isInternal(l.Name):
			return "Read " + l.On + ", tagged " + l.Name, nil
		case l.Term:
			terms = append(terms, l.Name)
		}
	}
	if len(terms) == 0 {
		return "", nil
	}
	tags, err := s.store.termTags(ctx, terms)
	if err != nil {
		return "", err
	}
	for _, l := range labels {
		if l.Term {
			if i := slices.IndexFunc(tags[l.Name], isInternal); i >= 0 {
				return "Read " + l.On + ", marked " + l.Name + ", which is tagged " + tags[l.Name][i], nil
			}
		}
	}
	return "", nil
}

// refusal is what stands against a link of a page, or nil when nothing does.
func (s *Service) refusal(ctx context.Context, owner auth.Principal, p *Page) (*Refusal, error) {
	if slices.ContainsFunc(p.Results, Result.Unread) {
		return &Refusal{For: "data", Why: neverRead.Why}, nil
	}
	// Stricter than for the owner, who keeps what they read from a source that was closed since
	may, err := s.mayQuery(ctx, owner, p.Results, false)
	if err != nil {
		return nil, err
	}
	if !may {
		return &Refusal{For: "source"}, nil
	}
	because := func(what string, held sensitivity.Held) *Refusal {
		return &Refusal{For: what, Why: cmp.Or(held.Why, "Marmot could not check everything on it")}
	}
	held, labels, pickedBy := s.said(ctx, p)
	if held.Class.Known() != sensitivity.Clean {
		return because("data", held), nil
	}
	if held := heldByText(p); held.Class.Known() != sensitivity.Clean {
		return because("text", held), nil
	}
	if p.held.Class.Known() != sensitivity.Clean {
		return because("read", p.held), nil
	}
	if pickedBy != "" {
		return &Refusal{For: "filter", Why: "A query picks its rows by " + pickedBy + ", which is sensitive"}, nil
	}
	why, err := s.internal(ctx, labels)
	if err != nil {
		return nil, err
	}
	if why != "" {
		return &Refusal{For: "internal", Why: why}, nil
	}
	return nil, nil //nolint:nilnil // nothing stands against it
}

// MakeLink makes the link of the owner's page and returns what it holds, which is kept nowhere. One the page has already ends.
func (s *Service) MakeLink(ctx context.Context, owner auth.Principal, id string, days int) (string, error) {
	if !slices.Contains(LinkDays, days) {
		return "", ErrLinkDays
	}
	p, err := s.own(ctx, owner, id)
	if err != nil {
		return "", err
	}
	if refused, err := s.refusal(ctx, owner, p); err != nil {
		return "", err
	} else if refused != nil {
		return "", refused
	}
	raw := make([]byte, linkBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("making a page's link: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	if err := s.store.link(ctx, owner.ID(), id, hashOf(token), now, now.AddDate(0, 0, days)); err != nil {
		return "", err
	}
	log.Info().Str("page", id).Str("user", owner.ID()).Int("days", days).Msg("A page got a link for people outside Marmot")
	return token, nil
}

// EndLink ends the link of the owner's page. It works also for an owner who may no longer query the data.
func (s *Service) EndLink(ctx context.Context, ownerID, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	return s.store.endLink(ctx, ownerID, id)
}

// OpenLink returns the page a link opens. Whoever is refused learns only that it opens none, and no query runs.
func (s *Service) OpenLink(ctx context.Context, token string, show func(*OutsideView)) error {
	if s.seal == nil || len(token) != base64.RawURLEncoding.EncodedLen(linkBytes) {
		return ErrNoLink
	}
	now := s.now()
	hash := hashOf(token)
	id, ownerID, name, err := s.store.linked(ctx, hash, now)
	if err != nil {
		return err
	}
	// Counted only for a link that is right, so a guess never takes anything from it
	if !s.openings.Allow(string(hash), now) {
		return ErrLinkBusy
	}
	leave, err := s.Room(ctx)
	if err != nil {
		return err
	}
	defer leave()
	refuse := func(why string, err error) error {
		log.Info().Err(err).Str("page", id).Str("reason", why).Msg("A page's link opened nothing")
		return ErrNoLink
	}
	owner, err := s.deps.Person(ctx, ownerID)
	if err != nil {
		return refuse("its owner could not be read", err)
	}
	p, err := s.own(ctx, owner, id)
	if err != nil {
		return refuse("its owner may not see it", err)
	}
	refused, err := s.refusal(ctx, owner, p)
	if err != nil {
		return refuse("it could not be checked", err)
	}
	if refused != nil {
		return refuse(refused.Error(), nil)
	}
	if err := s.store.opened(ctx, hash); err != nil {
		log.Warn().Err(err).Str("page", id).Msg("Could not count the opening of a page's link")
	}
	for i := range p.Results {
		// It stands in no row that was checked above
		if !p.Results[i].WasClean {
			p.Results[i].Was = nil
		}
	}
	show(&OutsideView{Page: p, Owner: name})
	return nil
}

// linkFor is what the owner is told of the page's link.
func (s *Service) linkFor(ctx context.Context, owner auth.Principal, p *Page) (*SharingLink, error) {
	allowed, err := s.LinksAllowed(ctx)
	if err != nil {
		return nil, err
	}
	out := &SharingLink{Allowed: allowed}
	if !allowed {
		return out, nil
	}
	if out.Refused, err = s.refusal(ctx, owner, p); err != nil {
		return nil, err
	}
	out.Current, err = s.store.linkOf(ctx, p.ID, s.now())
	return out, err
}

// LinksAllowed reports whether an administrator allows links for people outside Marmot.
func (s *Service) LinksAllowed(ctx context.Context) (bool, error) {
	var set linkSettings
	_, err := settings.NewPostgresStore(s.store.db).Get(ctx, linkSetting, &set)
	return set.Allowed, err
}

// AllowLinks sets whether pages may have links for people outside Marmot. Switched off, every link ends for good.
func (s *Service) AllowLinks(ctx context.Context, allowed bool, by string) error {
	err := pgx.BeginFunc(ctx, s.store.db, func(tx pgx.Tx) error {
		// Waits for links being made, which hold the setting while they are
		if err := settings.NewStore(tx).Set(ctx, linkSetting, linkSettings{Allowed: allowed}, by); err != nil || allowed {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM page_links`)
		return err
	})
	if err != nil {
		return fmt.Errorf("setting whether pages may have links: %w", err)
	}
	log.Info().Bool("allowed", allowed).Str("user", by).Msg("Links for people outside Marmot were switched")
	return nil
}

// OpenPage is a page that others may open, as an administrator sees it.
type OpenPage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Owner string `json:"owner"`
	// People and Teams are how many of them it is shared with.
	People int `json:"people"`
	Teams  int `json:"teams"`
	// Link is its link for people outside Marmot.
	Link *Link `json:"link,omitempty"`
} // @name DataPageOpen

// OpenPages are the pages someone beside their owner may open, those with a link first.
func (s *Service) OpenPages(ctx context.Context) ([]OpenPage, error) {
	return s.store.openPages(ctx, s.now())
}

// Close ends every share and the link of anyone's page, for an administrator.
func (s *Service) Close(ctx context.Context, id, by string) error {
	if !validID(id) {
		return ErrNotFound
	}
	if err := s.store.close(ctx, id); err != nil {
		return err
	}
	log.Info().Str("page", id).Str("user", by).Msg("An administrator stopped the sharing of a page")
	return nil
}

// link keeps a page's link in place of the one it had. The setting is held meanwhile, so none is made that switching links off would miss.
func (s *store) link(ctx context.Context, ownerID, id string, hash []byte, now, endsAt time.Time) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var allowed bool
		err := tx.QueryRow(ctx, `SELECT COALESCE((value->>'allowed')::boolean, false) FROM instance_settings WHERE key = $1 FOR SHARE`, linkSetting).Scan(&allowed)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !allowed) {
			return ErrLinksOff
		}
		if err != nil {
			return err
		}
		// Someone switched off since they asked must not leave a link behind, which would open again with their account
		var active bool
		if err := tx.QueryRow(ctx, `SELECT active FROM users WHERE id = $1 FOR SHARE`, ownerID).Scan(&active); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if !active {
			return ErrNotFound
		}
		if _, err := lockPage(ctx, tx, ownerID, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO page_links (page_id, token_hash, created_at, ends_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT (page_id) DO UPDATE SET token_hash = EXCLUDED.token_hash, created_at = EXCLUDED.created_at, ends_at = EXCLUDED.ends_at, openings = 0`, id, hash, now, endsAt)
		return err
	})
	return named(err, "making a page's link")
}

func (s *store) endLink(ctx context.Context, ownerID, id string) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := lockPage(ctx, tx, ownerID, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM page_links WHERE page_id = $1`, id)
		return err
	})
	return named(err, "ending a page's link")
}

// linked is the page a link opens now and who owns it, or ErrNoLink when it was never made, has ended or was ended, when links are off and when its owner is gone or switched off.
func (s *store) linked(ctx context.Context, hash []byte, now time.Time) (id, ownerID, owner string, err error) {
	err = s.db.QueryRow(ctx, `
		SELECT p.id::text, p.owner_id::text, COALESCE(NULLIF(o.name, ''), split_part(o.username, '@', 1))
		FROM page_links l JOIN pages p ON p.id = l.page_id JOIN users o ON o.id = p.owner_id AND o.active
		WHERE l.token_hash = $1 AND l.ends_at > $2
			AND EXISTS (SELECT 1 FROM instance_settings WHERE key = $3 AND (value->>'allowed')::boolean)`, hash, now, linkSetting).Scan(&id, &ownerID, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", ErrNoLink
	}
	if err != nil {
		return "", "", "", fmt.Errorf("reading a page's link: %w", err)
	}
	return id, ownerID, owner, nil
}

func (s *store) opened(ctx context.Context, hash []byte) error {
	_, err := s.db.Exec(ctx, `UPDATE page_links SET openings = openings + 1 WHERE token_hash = $1`, hash)
	return err
}

func (s *store) linkOf(ctx context.Context, id string, now time.Time) (*Link, error) {
	var l Link
	err := s.db.QueryRow(ctx, `SELECT ends_at, round(extract(epoch FROM ends_at - created_at) / 86400)::int, openings FROM page_links WHERE page_id = $1 AND ends_at > $2`, id, now).Scan(&l.EndsAt, &l.Days, &l.Openings)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil //nolint:nilnil // a page without a link is the usual one
	}
	if err != nil {
		return nil, fmt.Errorf("reading a page's link: %w", err)
	}
	l.EndsAt = l.EndsAt.UTC()
	return &l, nil
}

func (s *store) openPages(ctx context.Context, now time.Time) ([]OpenPage, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.id::text, v.title, COALESCE(NULLIF(o.name, ''), split_part(o.username, '@', 1)), h.people, h.teams, l.ends_at, round(extract(epoch FROM l.ends_at - l.created_at) / 86400)::int, l.openings
		FROM pages p
		JOIN users o ON o.id = p.owner_id AND o.active
		JOIN page_versions v ON v.page_id = p.id AND v.version = p.current_version
		CROSS JOIN LATERAL (SELECT count(user_id) AS people, count(team_id) AS teams FROM page_shares WHERE page_id = p.id) h
		LEFT JOIN page_links l ON l.page_id = p.id AND l.ends_at > $1
		WHERE h.people + h.teams > 0 OR l.page_id IS NOT NULL
		ORDER BY l.ends_at IS NULL, v.title, p.id`, now)
	if err != nil {
		return nil, fmt.Errorf("listing the pages that are shared: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OpenPage, error) {
		var p OpenPage
		var endsAt *time.Time
		var days *int
		var openings *int64
		err := row.Scan(&p.ID, &p.Title, &p.Owner, &p.People, &p.Teams, &endsAt, &days, &openings)
		p.Owner = sensitivity.NoAddress(p.Owner)
		if endsAt != nil {
			p.Link = &Link{EndsAt: endsAt.UTC(), Days: *days, Openings: *openings}
		}
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing the pages that are shared: %w", err)
	}
	return out, nil
}

func (s *store) close(ctx context.Context, id string) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if tag, err := tx.Exec(ctx, `SELECT 1 FROM pages WHERE id = $1 FOR UPDATE`, id); err != nil {
			return err
		} else if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `DELETE FROM page_links WHERE page_id = $1`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM page_shares WHERE page_id = $1`, id)
		return err
	})
	return named(err, "ending a page's sharing")
}

// endLinks forgets the links that are over, and those of owners who are gone. Those of an owner who is switched off end at that moment (page_links_end_with_owner).
func (s *store) endLinks(ctx context.Context, now time.Time) error {
	_, err := s.db.Exec(ctx, `
		DELETE FROM page_links l USING pages p
		WHERE p.id = l.page_id AND (l.ends_at <= $1 OR NOT EXISTS (SELECT 1 FROM users o WHERE o.id = p.owner_id))`, now)
	return named(err, "ending links of pages")
}

// termTags is the tags of glossary terms by their names. Terms that share a name share their tags, since a label gives no more than the name.
func (s *store) termTags(ctx context.Context, names []string) (map[string][]string, error) {
	rows, err := s.db.Query(ctx, `SELECT name, tags FROM glossary_terms WHERE name = ANY($1) AND deleted_at IS NULL AND tags IS NOT NULL ORDER BY name, id`, names)
	if err != nil {
		return nil, fmt.Errorf("reading the tags of glossary terms: %w", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var name string
		var tags []string
		if err := rows.Scan(&name, &tags); err != nil {
			return nil, fmt.Errorf("reading the tags of a glossary term: %w", err)
		}
		out[name] = append(out[name], tags...)
	}
	return out, rows.Err()
}
