package assetlinks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
)

const (
	// Shown is how many links of an asset are listed.
	Shown = 20
	// counted is how many links of an asset are looked at. One with more says so in place of a count.
	counted = 1000
	// maxDoubts and maxAnswers bound what somebody who manages pipelines is told of pointers with more than one answer.
	maxDoubts  = 5
	maxAnswers = 5
	maxPlaces  = 10
)

// Asset is the other end of a link.
type Asset struct {
	ID        string   `json:"id"`
	MRN       string   `json:"mrn"`
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Providers []string `json:"providers"`
} // @name LinkedAsset

// Link is one link of an asset to another, which one of the two names by an identifier and only the other answers to.
type Link struct {
	// Relation says how the asset that points relates to the one that answers, from a closed list, such as served_by.
	Relation string `json:"relation"`
	// Outgoing is set when the asset asked about is the one that points.
	Outgoing bool  `json:"outgoing"`
	Asset    Asset `json:"asset"`
	// Evidence says where the one that points names the other, from a closed list, such as address.
	Evidence string `json:"evidence"`
	// Identifier is what the one names and the other answers to. It is left out for visitors.
	Identifier string `json:"identifier,omitempty"`
	// Since is when the link was made, and SeenAt when both ends were last read.
	Since  time.Time `json:"since"`
	SeenAt time.Time `json:"seen_at"`
} // @name AssetLink

// Answer is one of several assets that answer to the same identifier, and the pipelines that say so.
type Answer struct {
	Asset     Asset    `json:"asset"`
	Pipelines []string `json:"pipelines"`
} // @name AssetLinkAnswer

// Doubt is an identifier the asset points at that more than one thing answers to, so there is no link.
type Doubt struct {
	Identifier string   `json:"identifier"`
	Answers    []Answer `json:"answers"`
	// SharedMRN is set when there is no link because the asset or one that answers stands for two things a source has under the same MRN.
	SharedMRN bool `json:"shared_mrn,omitempty"`
	// Unnamed are the pipelines that read different things under that MRN, when it was not one that found both. Each needs a name of its own for what it reads, such as its cluster's.
	Unnamed []string `json:"unnamed,omitempty"`
} // @name AssetLinkDoubt

// Place is somewhere the asset's source may run, named by the pipelines that read it.
type Place struct {
	Scope     string   `json:"scope"`
	Pipelines []string `json:"pipelines"`
	// Sent is set when this server read nothing there itself: what it knows of the place was sent to it.
	Sent bool `json:"sent,omitempty"`
	// SaidBy names who said that the source runs here, and SaidAt is when.
	SaidBy string     `json:"said_by,omitempty"`
	SaidAt *time.Time `json:"said_at,omitempty"`
} // @name AssetLinkPlace

// Links is what an asset is linked to, as one person may see it.
type Links struct {
	Links []Link `json:"links"`
	// Total counts the links this person may see, and More is set when there are more than it says.
	Total int  `json:"total"`
	More  bool `json:"more,omitempty"`
	// Doubts, Places and Said are only for whoever manages pipelines.
	Doubts []Doubt `json:"doubts,omitempty"`
	// Places are where something answers to what the asset points at, if its source runs there, those this server reads itself first. Nobody has said so yet, and nothing shows it.
	Places []Place `json:"places,omitempty"`
	// Said is where somebody said the source runs, for as long as nothing shows better.
	Said *Place `json:"said,omitempty"`
} // @name AssetLinks

// bestPointer is, in SQL, whether nobody of a better standing says what the asset of pointer p has that relation to, so that what somebody sent never stands beside it.
const bestPointer = `p.standing = (SELECT min(o.standing) FROM asset_identifiers o WHERE o.asset_id = p.asset_id AND o.relation = p.relation)`

func managesPipelines(p auth.Principal) bool {
	return !sight.IsVisitor(p) && p.HasPermission("ingestion", "manage")
}

// ErrNotFound is returned for an asset that isn't there or that whoever asks may not view.
var ErrNotFound = errors.New("asset not found")

// Of returns what an asset is linked to. It is the only way links are read, and leaves out every link whose other end the viewer may not see, without a trace of it.
func (s *Service) Of(ctx context.Context, viewer auth.Principal, assetID string) (*Links, error) {
	if seen, err := s.sees.Sees(ctx, viewer, []string{assetID}); err != nil {
		return nil, fmt.Errorf("reading who may view an asset: %w", err)
	} else if !seen[assetID] {
		return nil, ErrNotFound
	}
	var there bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM assets WHERE id = $1)`, assetID).Scan(&there); err != nil {
		return nil, fmt.Errorf("looking for an asset: %w", err)
	} else if !there {
		return nil, ErrNotFound
	}
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT ON (outgoing, relation, a.name, a.id) l.outgoing, l.relation, l.evidence, l.value, l.made_at, LEAST(pc.last_seen_at, ac.last_seen_at), a.id, a.mrn, a.name, a.type, a.providers
		FROM (
			(SELECT true AS outgoing, p.relation, p.evidence, p.value, l.made_at, p.asset_id AS pointing, p.writer AS pointer, i.asset_id AS answering, i.writer AS answerer
				FROM asset_identifiers p JOIN asset_links l ON l.pointer_id = p.id JOIN asset_identifiers i ON i.id = l.answer_id WHERE p.asset_id = $1 AND p.relation <> '' AND `+bestPointer+` ORDER BY p.id LIMIT $2)
			UNION ALL
			(SELECT false, p.relation, p.evidence, p.value, l.made_at, p.asset_id, p.writer, i.asset_id, i.writer
				FROM asset_identifiers i JOIN asset_links l ON l.answer_id = i.id JOIN asset_identifiers p ON p.id = l.pointer_id WHERE i.asset_id = $1 AND i.relation = '' AND `+bestPointer+` ORDER BY p.id LIMIT $2)
		) l
		JOIN assets a ON a.id = CASE WHEN l.outgoing THEN l.answering ELSE l.pointing END AND NOT a.is_stub
		JOIN asset_contributions pc ON pc.asset_id = l.pointing AND pc.writer = l.pointer
		JOIN asset_contributions ac ON ac.asset_id = l.answering AND ac.writer = l.answerer
		ORDER BY outgoing DESC, relation, a.name, a.id, l.made_at`, assetID, counted+1)
	if err != nil {
		return nil, fmt.Errorf("reading links: %w", err)
	}
	links, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Link, error) {
		var l Link
		err := r.Scan(&l.Outgoing, &l.Relation, &l.Evidence, &l.Identifier, &l.Since, &l.SeenAt, &l.Asset.ID, &l.Asset.MRN, &l.Asset.Name, &l.Asset.Type, &l.Asset.Providers)
		return l, err
	})
	if err != nil {
		return nil, fmt.Errorf("reading links: %w", err)
	}
	ids := make([]string, len(links))
	for i, l := range links {
		ids[i] = l.Asset.ID
	}
	seen, err := s.sees.Sees(ctx, viewer, ids)
	if err != nil {
		return nil, fmt.Errorf("reading who may view linked assets: %w", err)
	}
	links = slices.DeleteFunc(links, func(l Link) bool { return !seen[l.Asset.ID] })
	out := &Links{Total: min(len(links), counted), More: len(links) > counted}
	out.Links = append([]Link{}, links[:min(len(links), Shown)]...)
	if sight.IsVisitor(viewer) {
		for i := range out.Links {
			out.Links[i].Identifier = ""
		}
	}
	if managesPipelines(viewer) {
		if err := s.forManagers(ctx, viewer, assetID, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// candidate is an asset that would answer to a pointer, if the pointer's source ran in its scope.
type candidate struct {
	pointer              int64
	value, scope, writer string
	unplaced, settled    bool
	shared, sent         bool
	// clashes is set when another pipeline reads another thing under the MRN of the asset that points, or of the one that answers.
	pointerClashes, clashes bool
	asset                   Asset
}

// forManagers adds what only people who manage pipelines are told: which pointers have several answers, and where the source may run. A pointer one of whose answers they may not see is left out altogether. Where somebody said a source runs counts only while something there answers, so that a cluster made anew is asked about again.
func (s *Service) forManagers(ctx context.Context, viewer auth.Principal, assetID string, out *Links) error {
	rows, err := s.db.Query(ctx, `
		SELECT p.id, p.value, i.scope, i.writer, p.unplaced AND place = '' AS unplaced, l.pointer_id IS NOT NULL, p.shared OR i.shared, `+twoThings("p")+`, `+twoThings("i")+`, i.standing <> 1, a.id, a.mrn, a.name, a.type, a.providers
		FROM (
			SELECT p.*, `+placeOfPointer+` AS place
			FROM asset_identifiers p LEFT JOIN LATERAL (
				SELECT s.found_scope, s.found_standing, CASE WHEN EXISTS (SELECT 1 FROM asset_identifiers i WHERE i.relation = '' AND i.scope = s.said_scope) THEN s.said_scope ELSE '' END AS said_scope
				FROM source_places s WHERE s.writer = p.writer) pl ON true
			WHERE p.asset_id = $1 AND p.relation <> '' AND `+bestPointer+` ORDER BY p.id LIMIT $2) p
		LEFT JOIN asset_links l ON l.pointer_id = p.id
		CROSS JOIN LATERAL (
			SELECT i.*, min(i.standing) OVER (PARTITION BY CASE WHEN p.unplaced AND place = '' THEN i.scope ELSE '' END) AS best
			FROM asset_identifiers i WHERE i.value = p.value AND i.kind = p.kind AND i.relation = '' AND (i.scope IN ('', place) OR p.unplaced AND place = '')
			ORDER BY i.standing, i.id LIMIT 100) i
		JOIN assets a ON a.id = i.asset_id
		WHERE i.standing = i.best
		ORDER BY p.id, a.name, a.id, i.writer`, assetID, MaxPerAsset)
	if err != nil {
		return fmt.Errorf("reading who answers: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c candidate, err error) {
		err = r.Scan(&c.pointer, &c.value, &c.scope, &c.writer, &c.unplaced, &c.settled, &c.shared, &c.pointerClashes, &c.clashes, &c.sent, &c.asset.ID, &c.asset.MRN, &c.asset.Name, &c.asset.Type, &c.asset.Providers)
		return c, err
	})
	if err != nil {
		return fmt.Errorf("reading who answers: %w", err)
	}
	ids := make([]string, len(found))
	for i, c := range found {
		ids[i] = c.asset.ID
	}
	seen, err := s.sees.Sees(ctx, viewer, ids)
	if err != nil {
		return fmt.Errorf("reading who may view linked assets: %w", err)
	}
	for start := 0; start < len(found); {
		end := start
		for end < len(found) && found[end].pointer == found[start].pointer {
			end++
		}
		of := found[start:end]
		start = end
		if slices.ContainsFunc(of, func(c candidate) bool { return !seen[c.asset.ID] || c.asset.ID == assetID }) {
			continue
		}
		pipelineOf := func(c candidate) string { return asset.ParseWriter(c.writer).Pipeline }
		if of[0].unplaced {
			for _, c := range of {
				out.Places = addPlace(out.Places, c.scope, pipelineOf(c), c.sent)
			}
			continue
		}
		var answers []Answer
		for _, c := range of {
			if n := len(answers); n > 0 && answers[n-1].Asset.ID == c.asset.ID {
				answers[n-1].Pipelines = addOnce(answers[n-1].Pipelines, pipelineOf(c))
				continue
			}
			answers = append(answers, Answer{Asset: c.asset, Pipelines: []string{pipelineOf(c)}})
		}
		var clashing []string
		for _, c := range of {
			if c.pointerClashes {
				clashing = append(clashing, assetID)
			}
			if c.clashes {
				clashing = append(clashing, c.asset.ID)
			}
		}
		shared := len(clashing) > 0 || slices.ContainsFunc(of, func(c candidate) bool { return c.shared })
		if of[0].settled || len(answers) < 2 && !shared || len(out.Doubts) == maxDoubts {
			continue
		}
		unnamed, err := s.pipelinesOf(ctx, clashing)
		if err != nil {
			return err
		}
		out.Doubts = append(out.Doubts, Doubt{Identifier: of[0].value, Answers: answers[:min(len(answers), maxAnswers)], SharedMRN: shared, Unnamed: unnamed})
	}
	slices.SortStableFunc(out.Places, func(a, b Place) int {
		if a.Sent != b.Sent {
			if a.Sent {
				return 1
			}
			return -1
		}
		return slices.Compare(a.Pipelines, b.Pipelines)
	})
	out.Places = out.Places[:min(len(out.Places), maxPlaces)]
	return s.readSaid(ctx, assetID, out)
}

// pipelinesOf names the pipelines that say what some assets answer to or point at.
func (s *Service) pipelinesOf(ctx context.Context, assets []string) ([]string, error) {
	if len(assets) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `SELECT DISTINCT writer FROM asset_identifiers WHERE asset_id = ANY($1) ORDER BY writer LIMIT 20`, assets)
	if err != nil {
		return nil, fmt.Errorf("reading who shares an MRN: %w", err)
	}
	writers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading who shares an MRN: %w", err)
	}
	var names []string
	for _, w := range writers {
		names = addOnce(names, asset.ParseWriter(w).Pipeline)
	}
	return names, nil
}

// readSaid adds where somebody said the asset's source runs, unless this server's own reading shows where it does or nothing there answers any more.
func (s *Service) readSaid(ctx context.Context, assetID string, out *Links) error {
	var said Place
	var writers []string
	err := s.db.QueryRow(ctx, `
		SELECT pl.said_scope, pl.said_at, there.writers, there.sent,
			COALESCE((SELECT u.name FROM users u WHERE pl.said_by = 'user:' || u.id), (SELECT a.name FROM service_accounts a WHERE pl.said_by = 'service_account:' || a.id), '')
		FROM source_places pl CROSS JOIN LATERAL (
			SELECT array_agg(DISTINCT i.writer) AS writers, min(i.standing) <> 1 AS sent FROM asset_identifiers i WHERE i.relation = '' AND i.scope = pl.said_scope) there
		WHERE pl.said_scope <> '' AND (pl.found_scope = '' OR pl.found_standing <> 1) AND there.writers IS NOT NULL
			AND pl.writer IN (SELECT p.writer FROM asset_identifiers p WHERE p.asset_id = $1 AND p.unplaced AND `+bestPointer+`)
		ORDER BY pl.said_at DESC LIMIT 1`, assetID).Scan(&said.Scope, &said.SaidAt, &writers, &said.Sent, &said.SaidBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading where somebody said a source runs: %w", err)
	}
	for _, w := range writers {
		said.Pipelines = addOnce(said.Pipelines, asset.ParseWriter(w).Pipeline)
	}
	out.Said = &said
	return nil
}

func addOnce(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

func addPlace(places []Place, scope, pipeline string, sent bool) []Place {
	for i := range places {
		if places[i].Scope == scope {
			places[i].Pipelines = addOnce(places[i].Pipelines, pipeline)
			places[i].Sent = places[i].Sent && sent
			return places
		}
	}
	return append(places, Place{Scope: scope, Pipelines: []string{pipeline}, Sent: sent})
}

// ErrNoSuchPlace is returned when nothing the asset points at is in the place somebody says its source runs in.
var ErrNoSuchPlace = errors.New("nothing this asset points at is there")

// ErrNotAllowed is returned to whoever may not say where a source runs.
var ErrNotAllowed = errors.New("managing pipelines is needed to say where a source runs")

// SayPlace records that the source of an asset runs in a scope, or takes back what was said when scope is empty. It holds for everything the same pipeline found, and gives nobody a view of more than they have.
func (s *Service) SayPlace(ctx context.Context, by auth.Principal, assetID, scope string) error {
	if !managesPipelines(by) {
		return ErrNotAllowed
	}
	now, err := s.Of(ctx, by, assetID)
	if err != nil {
		return err
	}
	known := func(p Place) bool { return p.Scope == scope }
	if scope != "" && !slices.ContainsFunc(now.Places, known) && (now.Said == nil || !known(*now.Said)) {
		return ErrNoSuchPlace
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT DISTINCT p.writer FROM asset_identifiers p WHERE p.asset_id = $1 AND p.unplaced AND `+bestPointer+` ORDER BY p.writer`, assetID)
		if err != nil {
			return err
		}
		writers, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, w := range writers {
			if _, err := tx.Exec(ctx, `
				INSERT INTO source_places (writer, said_scope, said_by, said_at) VALUES ($1, $2, $3, NOW())
				ON CONFLICT (writer) DO UPDATE SET said_scope = EXCLUDED.said_scope, said_by = EXCLUDED.said_by, said_at = EXCLUDED.said_at`, w, scope, string(by.Type())+":"+by.ID()); err != nil {
				return err
			}
			if err := joinAgain(ctx, tx, w); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("storing where a source runs: %w", err)
	}
	// Whoever said it looks for the link next.
	if err := s.Join(ctx); err != nil {
		s.Wake()
	}
	return nil
}
