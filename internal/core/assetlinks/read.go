package assetlinks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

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
	maxPlaces  = 50
	// pressWait is how long somebody who says where a source runs waits for its links, which are made after that all the same.
	pressWait = 5 * time.Second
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
	// Thing is what the two things are called, or empty where they are called as the asset itself is.
	Thing string `json:"thing,omitempty"`
	// Unnamed are the pipelines that read different things under that MRN, when it was not one that found both. Each needs a name of its own for what it reads, such as its cluster's.
	Unnamed []Pipeline `json:"unnamed,omitempty"`
} // @name AssetLinkDoubt

// Pipeline is a pipeline that says something of an asset. ID is empty when its runs are sent here, so that its settings are elsewhere.
type Pipeline struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
} // @name AssetLinkPipeline

// Place is somewhere the asset's source may run, named by the pipelines that read it.
type Place struct {
	Scope     string   `json:"scope"`
	Pipelines []string `json:"pipelines"`
	// Identifier is one the asset points at that something in this place answers to.
	Identifier string `json:"identifier,omitempty"`
	// Sent is set when this server read nothing there itself: what it knows of the place was sent to it.
	Sent bool `json:"sent,omitempty"`
	// SentBy names who sent it, since a pipeline is called what they like.
	SentBy []string `json:"sent_by,omitempty"`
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
	// Places are where something answers to what the asset points at, if its source runs there, those this server reads itself first and then the one each account sent first. Nobody has said so yet, and nothing shows it, or Found is set and these are the others.
	Places []Place `json:"places,omitempty"`
	// Said is where somebody said the source runs, for as long as nothing shows better.
	Said *Place `json:"said,omitempty"`
	// Found is where the address the source was reached at shows that it runs, when that decides.
	Found *Place `json:"found,omitempty"`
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
	links, err := s.of(ctx, viewer, assetID)
	if err != nil {
		return nil, err
	}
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

// of reads the links of an asset that viewer may see and that hold now, one more than are counted where there are that many each way. Their identifiers are not for visitors.
func (s *Service) of(ctx context.Context, viewer auth.Principal, assetID string) ([]Link, error) {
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
	// A link may wait long to be taken away while others send much, so each is only told while it holds now.
	rows, err := s.db.Query(ctx, `
		WITH stored AS MATERIALIZED (
			(SELECT p.id, true AS outgoing, p.kind, p.relation, p.evidence, p.value, l.made_at, p.asset_id AS pointing, p.writer AS pointer, i.asset_id AS answering, i.writer AS answerer
				FROM asset_identifiers p JOIN asset_links l ON l.pointer_id = p.id JOIN asset_identifiers i ON i.id = l.answer_id WHERE p.asset_id = $1 AND p.relation <> '' AND `+bestPointer+` ORDER BY p.id LIMIT $2)
			UNION ALL
			(SELECT p.id, false, p.kind, p.relation, p.evidence, p.value, p.made_at, p.asset_id, p.writer, i.asset_id, i.writer
				FROM asset_identifiers i CROSS JOIN LATERAL (
					SELECT p.*, l.made_at FROM (SELECT * FROM asset_links WHERE answer_id = i.id ORDER BY pointer_id OFFSET 0) l JOIN asset_identifiers p ON p.id = l.pointer_id WHERE `+bestPointer+` ORDER BY l.pointer_id LIMIT $2) p
				WHERE i.asset_id = $1 AND i.relation = '' ORDER BY p.id LIMIT $2)),
		changed AS (SELECT DISTINCT kind, value FROM stored),`+headsOfChanged+`,
		these AS MATERIALIZED (SELECT * FROM asset_identifiers WHERE id IN (SELECT id FROM stored)),
		`+pointersIn("these")+`,
		`+singleAnswer+`
		SELECT DISTINCT ON (outgoing, relation, a.name, a.id) l.outgoing, l.relation, l.evidence, l.value, l.made_at, LEAST(pc.last_seen_at, ac.last_seen_at), a.id, a.mrn, a.name, a.type, a.providers
		FROM stored l JOIN single ON single.id = l.id AND single.answering = l.answering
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
	return slices.DeleteFunc(links, func(l Link) bool { return !seen[l.Asset.ID] }), nil
}

// candidate is an asset that would answer to a pointer, if the pointer's source ran in its scope.
type candidate struct {
	pointer, answer int64
	// nth is how many of its sender's answers to the pointer come before this one.
	nth                  int64
	value, scope, writer string
	unplaced, settled    bool
	// elsewhere is set on an answer in another place than the one found.
	elsewhere bool
	sent      bool
	// shared is set when one pipeline found two things under the MRN of the one that points, and answersTwice when it did under that of the one that answers.
	shared, answersTwice bool
	// clashes is set when another pipeline reads another thing under the MRN of the asset that points, or of the one that answers.
	pointerClashes, clashes bool
	asset                   Asset
}

// twofold reports whether the asset that points or the one that answers stands for two things.
func (c candidate) twofold() bool { return c.shared || c.answersTwice || c.pointerClashes || c.clashes }

// forManagers adds what only people who manage pipelines are told: which pointers have several answers, and where the source may run. A pointer one of whose answers they may not see is left out altogether. Where somebody said a source runs counts only while something there answers, so that a cluster made anew is asked about again.
func (s *Service) forManagers(ctx context.Context, viewer auth.Principal, assetID string, out *Links) error {
	rows, err := s.db.Query(ctx, `
		WITH pointing AS MATERIALIZED (
			SELECT p.*, `+placeOfPointer+` AS place, `+besideOf+` AS beside, p.unplaced AND `+placeOfPointer+` <> '' AND `+findDecides+` AS found
			FROM asset_identifiers p LEFT JOIN LATERAL (
				SELECT s.found_scope, s.found_standing, s.said_over, CASE WHEN EXISTS (SELECT 1 FROM asset_identifiers i WHERE i.relation = '' AND i.scope = s.said_scope) THEN s.said_scope ELSE '' END AS said_scope
				FROM source_places s WHERE s.writer = p.writer) pl ON true
			WHERE p.asset_id = $1 AND p.relation <> '' AND `+bestPointer+` ORDER BY p.id LIMIT $2),
		answering AS MATERIALIZED (
			SELECT p.id AS pointer, i.* FROM pointing p CROSS JOIN LATERAL (
				SELECT i.*, min(i.standing) OVER (PARTITION BY CASE WHEN i.scope NOT IN ('', p.place) THEN i.scope ELSE '' END) AS best, row_number() OVER (PARTITION BY i.standing, `+sentBy+` ORDER BY i.id) AS nth
				FROM asset_identifiers i WHERE i.value = p.value AND i.kind = p.kind AND i.relation = '' AND (i.scope IN ('', p.place) OR p.unplaced AND p.place = '' OR p.found)
					AND (p.beside = '' OR EXISTS (SELECT 1 FROM asset_identifiers b WHERE b.value = p.beside AND b.kind = 'host' AND b.relation = '' AND b.scope = i.scope))
				ORDER BY i.standing, nth, i.id LIMIT 100) i
			WHERE i.standing = i.best),
		`+clashing("clashing_pointers", "pointing")+`,
		`+clashing("clashing_answers", "answering")+`
		SELECT p.id, i.id, i.nth, p.value, i.scope, i.writer, p.unplaced AND p.place = '' AS unplaced, i.scope NOT IN ('', p.place) AS elsewhere, l.pointer_id IS NOT NULL, p.shared, i.shared, `+clashes("p", "clashing_pointers")+`, `+clashes("i", "clashing_answers")+`, i.standing <> 1, a.id, a.mrn, a.name, a.type, a.providers
		FROM pointing p JOIN answering i ON i.pointer = p.id LEFT JOIN asset_links l ON l.pointer_id = p.id
		JOIN assets a ON a.id = i.asset_id
		ORDER BY p.id, a.name, a.id, i.writer`, assetID, MaxPerAsset)
	if err != nil {
		return fmt.Errorf("reading who answers: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c candidate, err error) {
		err = r.Scan(&c.pointer, &c.answer, &c.nth, &c.value, &c.scope, &c.writer, &c.unplaced, &c.elsewhere, &c.settled, &c.shared, &c.answersTwice, &c.pointerClashes, &c.clashes, &c.sent, &c.asset.ID, &c.asset.MRN, &c.asset.Name, &c.asset.Type, &c.asset.Providers)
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
	// Whoever sends very many places pushes nobody else's out of sight.
	rank := map[string][2]int64{}
	offer := func(c candidate) {
		out.Places = addPlace(out.Places, c)
		at := [2]int64{c.nth, c.answer}
		if was, ok := rank[c.scope]; !ok || slices.Compare(at[:], was[:]) < 0 {
			rank[c.scope] = at
		}
	}
	doubt := func(of []candidate) error {
		var answers []Answer
		for _, c := range of {
			if n := len(answers); n > 0 && answers[n-1].Asset.ID == c.asset.ID {
				answers[n-1].Pipelines = addOnce(answers[n-1].Pipelines, pipelineOf(c.writer))
				continue
			}
			answers = append(answers, Answer{Asset: c.asset, Pipelines: []string{pipelineOf(c.writer)}})
		}
		d := Doubt{Identifier: of[0].value, Answers: answers[:min(len(answers), maxAnswers)]}
		var clashing []string
		for _, c := range of {
			d.SharedMRN = d.SharedMRN || c.twofold()
			if c.pointerClashes {
				clashing = append(clashing, assetID)
			}
			if c.clashes {
				clashing = append(clashing, c.asset.ID)
			}
			if c.clashes || c.answersTwice {
				d.Thing = c.asset.Name
			}
		}
		if of[0].settled || len(answers) < 2 && !d.SharedMRN || len(out.Doubts) == maxDoubts {
			return nil
		}
		// Two pipelines that read one asset point at the same.
		if slices.ContainsFunc(out.Doubts, func(told Doubt) bool { return told.Identifier == d.Identifier }) {
			return nil
		}
		d.Unnamed, err = s.pipelinesOf(ctx, clashing)
		out.Doubts = append(out.Doubts, d)
		return err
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
		if of[0].unplaced {
			// A place where what answers stands for two things links nothing, so what they lack is asked for first. What only somebody else sent is not worth asking about beside a place to choose.
			twofold := slices.DeleteFunc(slices.Clone(of), func(c candidate) bool { return !c.twofold() })
			for _, c := range of {
				if !c.twofold() {
					offer(c)
				}
			}
			if len(twofold) < len(of) {
				twofold = slices.DeleteFunc(twofold, func(c candidate) bool { return c.sent })
			}
			if len(twofold) > 0 {
				if err := doubt(twofold); err != nil {
					return err
				}
			}
			continue
		}
		for _, c := range of {
			if c.elsewhere && !c.twofold() {
				offer(c)
			}
		}
		if of = slices.DeleteFunc(of, func(c candidate) bool { return c.elsewhere }); len(of) == 0 {
			continue
		}
		if err := doubt(of); err != nil {
			return err
		}
	}
	slices.SortStableFunc(out.Places, func(a, b Place) int {
		if a.Sent != b.Sent {
			if a.Sent {
				return 1
			}
			return -1
		}
		if a.Sent {
			x, y := rank[a.Scope], rank[b.Scope]
			return slices.Compare(x[:], y[:])
		}
		return slices.Compare(a.Pipelines, b.Pipelines)
	})
	out.Places = out.Places[:min(len(out.Places), maxPlaces)]
	if err := s.readPlace(ctx, assetID, out); err != nil {
		return err
	}
	return s.nameSenders(ctx, out)
}

// pipelinesOf names the pipelines that say what some assets answer to or point at.
func (s *Service) pipelinesOf(ctx context.Context, assets []string) ([]Pipeline, error) {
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
	var pipelines []Pipeline
	for _, w := range writers {
		p := Pipeline{Name: pipelineOf(w)}
		if _, owner := splitWriter(w); strings.HasPrefix(owner, "schedule:") {
			p.ID = strings.TrimPrefix(owner, "schedule:")
		}
		if !slices.Contains(pipelines, p) {
			pipelines = append(pipelines, p)
		}
	}
	return pipelines, nil
}

// findDecides is, in SQL, whether what was found of source place pl decides where it runs, and not what somebody said.
const findDecides = `(pl.found_standing = 1 AND pl.found_scope <> pl.said_over OR pl.said_scope = '')`

// readPlace adds where the asset's source runs, as somebody said or as the address it was reached at shows. What somebody said is left out when nothing there answers any more.
func (s *Service) readPlace(ctx context.Context, assetID string, out *Links) error {
	var at Place
	var found bool
	var writers []string
	err := s.db.QueryRow(ctx, `
		SELECT pl.scope, pl.found, CASE WHEN NOT pl.found THEN pl.said_at END, there.writers, there.sent,
			CASE WHEN pl.found THEN '' ELSE COALESCE((SELECT u.name FROM users u WHERE pl.said_by = 'user:' || u.id), (SELECT a.name FROM service_accounts a WHERE pl.said_by = 'service_account:' || a.id), '') END
		FROM (
			SELECT pl.said_by, pl.said_at, `+findDecides+` AS found, CASE WHEN `+findDecides+` THEN pl.found_scope ELSE pl.said_scope END AS scope
			FROM source_places pl WHERE pl.writer IN (SELECT p.writer FROM asset_identifiers p WHERE p.asset_id = $1 AND p.unplaced AND `+bestPointer+`)) pl
		CROSS JOIN LATERAL (
			SELECT array_agg(DISTINCT i.writer) FILTER (WHERE i.standing = i.best) AS writers, min(i.best) <> 1 AS sent
			FROM (SELECT i.writer, i.standing, min(i.standing) OVER () AS best FROM asset_identifiers i WHERE i.relation = '' AND i.scope = pl.scope) i) there
		WHERE pl.scope <> '' AND there.writers IS NOT NULL
		ORDER BY pl.found, pl.said_at DESC LIMIT 1`, assetID).Scan(&at.Scope, &found, &at.SaidAt, &writers, &at.Sent, &at.SaidBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading where a source runs: %w", err)
	}
	for _, w := range writers {
		at.add(w)
	}
	if found {
		out.Found = &at
	} else {
		out.Said = &at
	}
	return nil
}

// nameSenders puts the names of accounts in the places that were sent, and leaves out who is gone.
func (s *Service) nameSenders(ctx context.Context, out *Links) error {
	var sent []*Place
	for i := range out.Places {
		sent = append(sent, &out.Places[i])
	}
	sent = append(sent, out.Said, out.Found)
	var accounts []string
	for _, p := range sent {
		if p != nil {
			accounts = append(accounts, p.SentBy...)
		}
	}
	if len(accounts) == 0 {
		return nil
	}
	rows, err := s.db.Query(ctx, `SELECT 'user:' || id, name FROM users WHERE 'user:' || id = ANY($1) UNION ALL SELECT 'service_account:' || id, name FROM service_accounts WHERE 'service_account:' || id = ANY($1)`, accounts)
	if err != nil {
		return fmt.Errorf("reading who sent a place: %w", err)
	}
	names := map[string]string{}
	var id, name string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error { names[id] = name; return nil }); err != nil {
		return fmt.Errorf("reading who sent a place: %w", err)
	}
	for _, p := range sent {
		if p == nil {
			continue
		}
		var by []string
		for _, account := range p.SentBy {
			if n := names[account]; n != "" {
				by = addOnce(by, n)
			}
		}
		p.SentBy = by
	}
	return nil
}

func addOnce(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// add names a writer that says what is at a place, and who sent that where this server didn't read it.
func (p *Place) add(writer string) {
	p.Pipelines = addOnce(p.Pipelines, pipelineOf(writer))
	if by := accountOf(writer); p.Sent && by != "" {
		p.SentBy = addOnce(p.SentBy, by)
	}
}

func addPlace(places []Place, c candidate) []Place {
	i := slices.IndexFunc(places, func(p Place) bool { return p.Scope == c.scope })
	if i < 0 {
		i, places = len(places), append(places, Place{Scope: c.scope, Identifier: c.value, Sent: c.sent})
	}
	if places[i].Sent = places[i].Sent && c.sent; !places[i].Sent {
		places[i].SentBy = nil
	}
	places[i].add(c.writer)
	return places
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
	if scope != "" && !slices.ContainsFunc(now.Places, known) && (now.Said == nil || !known(*now.Said)) && (now.Found == nil || !known(*now.Found)) {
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
				INSERT INTO source_places AS p (writer, said_scope, said_by, said_at) VALUES ($1, $2, $3, NOW())
				ON CONFLICT (writer) DO UPDATE SET said_scope = EXCLUDED.said_scope, said_over = CASE WHEN EXCLUDED.said_scope <> '' AND p.found_standing = 1 THEN p.found_scope ELSE '' END, said_by = EXCLUDED.said_by, said_at = EXCLUDED.said_at`, w, scope, string(by.Type())+":"+by.ID()); err != nil {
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
	// Taking it back leaves no trace on the page.
	log.Info().Str("asset", assetID).Str("by", string(by.Type())+":"+by.ID()).Str("scope", scope).Msg("Somebody said where a source runs")
	// Whoever said it looks for the link next.
	soon, cancel := context.WithTimeout(ctx, pressWait)
	defer cancel()
	if err := s.Join(soon); err != nil {
		s.Wake()
	}
	return nil
}
