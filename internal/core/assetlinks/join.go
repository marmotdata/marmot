package assetlinks

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/fault"
)

const (
	// joinLock is held by the one server that makes links.
	joinLock = 0x6c696e6b73
	// changesAtOnce is how many changed identifiers are joined in one transaction, which takes at most joinTime.
	changesAtOnce = 2000
	joinTime      = "20s"
	// pointersEach is how many pointers at one identifier are joined in one go for each change that goes with them, and pointersLeast how many at least. The rest wait for their turn behind the other changes.
	pointersEach  = 5
	pointersLeast = 100
	// lockTime is how long the one who links waits for a pipeline that is storing. It is shorter than the second after which Postgres ends one of two that wait for each other, so that this is seldom the pipeline, which then stores anew.
	lockTime = "500ms"
	// putOff is how long an identifier waits that could not be joined by itself in joinTime, and putOffLocked one that somebody was changing.
	putOff       = "1 hour"
	putOffLocked = "5 seconds"
	// lookEvery is how often changes are looked for that no run told of, such as an asset somebody deleted.
	lookEvery = time.Minute
	// tidyEvery is how often places are forgotten whose source is gone.
	tidyEvery = time.Hour
)

// deadlock is what Postgres says to the one it ends of two that wait for each other.
const deadlock = "40P01"

// meanwhile are what Postgres says when a pipeline was changing what was to be linked: a lock it holds, an identifier that is gone, or that each waited for the other.
var meanwhile = []string{"55P03", "23503", deadlock}

// Service keeps what assets answer to and point at, makes the links and reads them.
type Service struct {
	db   *pgxpool.Pool
	sees sight.Sight
	wake chan struct{}
}

// New returns a service. sees says which assets somebody may view, or is nil where whoever may view assets may view them all and there are no visitors.
func New(db *pgxpool.Pool, sees sight.Sight) *Service {
	if sees == nil {
		sees = sight.ByPermission(nil)
	}
	return &Service{db: db, sees: sees, wake: make(chan struct{}, 1)}
}

// Start makes links from now on, until ctx ends. Every server of an instance runs it, and one works at a time.
func (s *Service) Start(ctx context.Context) {
	go func() {
		look, tidy := time.NewTicker(lookEvery), time.NewTicker(tidyEvery)
		defer look.Stop()
		defer tidy.Stop()
		for {
			if err := fault.Try(nil, "Linking assets failed", func() error { return s.Join(ctx) }); err != nil && ctx.Err() == nil {
				log.Warn().Err(err).Msg("Could not link assets, trying again")
			}
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-look.C:
			case <-tidy.C:
				if err := fault.Try(nil, "Forgetting where sources ran failed", func() error {
					_, err := s.db.Exec(ctx, `DELETE FROM source_places p WHERE NOT EXISTS (SELECT 1 FROM asset_contributions c WHERE c.writer = p.writer)`)
					return err
				}); err != nil && ctx.Err() == nil {
					log.Warn().Err(err).Msg("Could not forget where sources ran that are gone")
				}
			}
		}
	}()
}

// Wake has links made soon.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Join makes the links of every identifier that changed. One that very many point at is joined in steps, a part of them at a time. A batch that fails is tried in smaller parts, and an identifier that fails alone waits, so that one named by very many holds nothing else up.
func (s *Service) Join(ctx context.Context) error {
	limit := changesAtOnce
	for {
		taken, last, err := s.joinSome(ctx, limit)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil && taken == 0:
			return err
		case err != nil && limit > 1:
			limit = max(1, limit/10)
		case err != nil:
			wait := putOff
			var refused *pgconn.PgError
			if errors.As(err, &refused) && slices.Contains(meanwhile, refused.Code) {
				wait = putOffLocked
			} else {
				log.Warn().Err(err).Msg("Could not link what one identifier names, trying it again later")
			}
			// Another that waits goes only where this one covers it: one that begins earlier has pointers to join that this one is past
			if _, err := s.db.Exec(ctx, `
				WITH put AS (UPDATE asset_identifier_changes SET not_before = NOW() + $1::interval WHERE id = $2 RETURNING id, kind, value, after_pointer)
				DELETE FROM asset_identifier_changes q USING put WHERE q.kind = put.kind AND q.value = put.value AND q.id <> put.id AND q.not_before > NOW() AND q.after_pointer >= put.after_pointer`, wait, last); err != nil {
				return fmt.Errorf("putting off an identifier: %w", err)
			}
		case taken == 0:
			return nil
		default:
			limit = min(changesAtOnce, limit*2)
		}
	}
}

// joinSome joins up to limit changes, and returns how many it took and the last of them, also where it failed after that.
func (s *Service) joinSome(ctx context.Context, limit int) (taken int, last int64, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		for _, setting := range []string{
			// Before there is a limit, since another server may be at it for as long as it takes
			fmt.Sprintf(`SELECT pg_advisory_xact_lock(%d)`, joinLock),
			`SET LOCAL lock_timeout = '` + lockTime + `'`,
			`SET LOCAL statement_timeout = '` + joinTime + `'`,
		} {
			if _, err := tx.Exec(ctx, setting); err != nil {
				return err
			}
		}
		// What a transaction that isn't over noted as well can't be taken yet, and whoever notes it from now on does so anew, or many of them in turn would hold it for ever.
		rows, err := tx.Query(ctx, `DELETE FROM asset_identifier_changes WHERE id IN (SELECT id FROM asset_identifier_changes WHERE not_before <= NOW() ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED) RETURNING id, kind, value, after_pointer`, limit)
		if err != nil {
			return err
		}
		at := map[[2]string]int{}
		var kinds, values []string
		// firsts are where those begin that came while an identifier was being joined in steps.
		var afters, firsts []int64
		var kind, value string
		var id, after int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &kind, &value, &after}, func() error {
			taken++
			last = max(last, id)
			k := [2]string{kind, value}
			if i, ok := at[k]; ok {
				firsts[i], afters[i] = min(firsts[i], after), max(afters[i], after)
				return nil
			}
			at[k] = len(kinds)
			kinds, values, afters, firsts = append(kinds, kind), append(values, value), append(afters, after), append(firsts, after)
			return nil
		}); err != nil {
			return err
		}
		before := last
		if taken < limit {
			before = math.MaxInt64
		}
		if _, err := tx.Exec(ctx, `UPDATE asset_identifier_changes SET wanted = true WHERE id IN (SELECT id FROM asset_identifier_changes WHERE id < $1 AND NOT wanted AND not_before <= NOW() FOR NO KEY UPDATE SKIP LOCKED)`, before); err != nil {
			return err
		}
		if taken == 0 {
			return nil
		}
		if err := findPlaces(ctx, tx, kinds, values); err != nil {
			return fmt.Errorf("working out where sources run: %w", err)
		}
		if err := joinBeside(ctx, tx, kinds, values, firsts); err != nil {
			return fmt.Errorf("looking for what is only true beside an address: %w", err)
		}
		// Steps go on to the last pointer before they begin again, or whoever names an identifier every few seconds would keep the rest from ever being joined.
		if _, err := tx.Exec(ctx, `INSERT INTO asset_identifier_changes (kind, value, after_pointer) SELECT kind, value, first FROM unnest($1::text[], $2::text[], $3::bigint[], $4::bigint[]) c(kind, value, first, after) WHERE first < after`, kinds, values, firsts, afters); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, unlink, kinds, values); err != nil {
			return fmt.Errorf("taking away links: %w", err)
		}
		if _, err := tx.Exec(ctx, join, kinds, values, afters, max(pointersLeast, pointersEach*limit)); err != nil {
			return fmt.Errorf("linking: %w", err)
		}
		return nil
	})
	return taken, last, err
}

// twoThings is, in SQL, whether another pipeline reads the same source under the MRN of the asset of identifier r and says nothing the same of it, so that the two mean different things. Two clusters without a name have such MRNs, as have a-b/c and a/b-c. A pipeline of a lower standing says nothing about one of a higher. The value is not looked up by its index, as very many assets may name the same one.
func twoThings(r string) string {
	return strings.NewReplacer("{r}", r, "{one}", fmt.Sprintf(placeOf, "one", "onep"), "{two}", fmt.Sprintf(placeOf, "two", "twop"), "{its}", "marmot_writer_source("+r+".writer)", "{others}", "marmot_writer_source(o.writer)").Replace(`EXISTS (
		SELECT 1 FROM (SELECT DISTINCT o.writer FROM asset_identifiers o WHERE o.asset_id = {r}.asset_id AND o.relation = {r}.relation AND o.kind = {r}.kind AND o.standing <= {r}.standing AND o.writer <> {r}.writer
			AND {others} = {its}) other
		WHERE NOT EXISTS (
			SELECT 1 FROM asset_identifiers one JOIN asset_identifiers two ON two.asset_id = one.asset_id AND two.writer = other.writer AND two.relation = one.relation AND two.kind = one.kind AND two.value || '' = one.value
			LEFT JOIN source_places onep ON one.unplaced AND onep.writer = one.writer LEFT JOIN source_places twop ON two.unplaced AND twop.writer = two.writer
			WHERE one.asset_id = {r}.asset_id AND one.writer = {r}.writer AND one.relation = {r}.relation AND one.kind = {r}.kind AND ({one} = {two} OR '' IN ({one}, {two}))))`)
}

// speaking are the columns that decide whether two things are meant, whichever identifier it is about.
const speaking = `asset_id, writer, relation, kind, standing`

// clashing is a part of a query called name that has whichever of the rows in from mean one of two things. Each asset and writer is looked at once, as very many of their identifiers may have changed.
func clashing(name, from string) string {
	return name + ` AS MATERIALIZED (SELECT ` + speaking + ` FROM (SELECT DISTINCT ` + speaking + ` FROM ` + from + `) r WHERE ` + twoThings("r") + `)`
}

// clashes is, in SQL, whether row r is in what clashing found.
func clashes(r, name string) string {
	return `(` + r + `.asset_id, ` + r + `.writer, ` + r + `.relation, ` + r + `.kind, ` + r + `.standing) IN (SELECT ` + speaking + ` FROM ` + name + `)`
}

// heads are, for each changed identifier in each scope, the assets of the best standing that answer to it: the first and the last by id, which are the same one when there is only one. An asset that stands for two things counts as two, which is only looked at where it is the only one. It is worked out once, since a table that just grew can make the planner do so for every pointer.
var heads = `
	changed AS (SELECT kind, value FROM unnest($1::text[], $2::text[]) c(kind, value)),` + headsOfChanged

var headsOfChanged = `
	bests AS MATERIALIZED (
		SELECT * FROM (SELECT i.*, min(i.standing) OVER (PARTITION BY i.kind, i.value, i.scope) AS best FROM asset_identifiers i JOIN changed USING (kind, value) WHERE i.relation = '') a
		WHERE standing = best),
	single_heads AS MATERIALIZED (
		SELECT kind, value, scope, standing, min(asset_id) AS first, max(asset_id) AS last, min(id) AS answer FROM bests GROUP BY kind, value, scope, standing),
	sole AS MATERIALIZED (
		SELECT b.* FROM bests b JOIN single_heads h USING (kind, value, scope) WHERE h.first = h.last),
	` + clashing("clashing_answers", "sole") + `,
	twofold AS MATERIALIZED (
		SELECT DISTINCT kind, value, scope FROM sole b WHERE b.shared OR ` + clashes("b", "clashing_answers") + `),
	heads AS MATERIALIZED (
		SELECT h.kind, h.value, h.scope, h.standing, h.first, h.last || CASE WHEN (h.kind, h.value, h.scope) IN (SELECT kind, value, scope FROM twofold) THEN '+' ELSE '' END AS last, h.answer FROM single_heads h)`

// placeOf is, in SQL, the scope of a pointer %[1]s of a source at place %[2]s, or nothing where that isn't known. What a cluster read by this server shows goes before what somebody said, unless they said it of just that, and both before what a cluster that was sent here shows.
const placeOf = `COALESCE(CASE WHEN NOT %[1]s.unplaced THEN NULLIF(%[1]s.scope, '') END, CASE WHEN %[2]s.found_standing = 1 AND %[2]s.found_scope <> %[2]s.said_over THEN NULLIF(%[2]s.found_scope, '') END, NULLIF(%[2]s.said_scope, ''), %[2]s.found_scope, '')`

var placeOfPointer = fmt.Sprintf(placeOf, "p", "pl")

// besideOf is, in SQL, the address that pointer p is only true beside, or nothing.
const besideOf = `CASE WHEN p.unplaced AND p.scope <> '' THEN replace(substr(p.scope, length('` + besideScope + `') + 1), '/', ':') ELSE '' END`

// unlink takes away every link to an asset that is no longer the only one to answer, before any step, so that none is told while it waits for its turn. One that holds in some places and not in others waits for the step of its pointer.
// It reads the same of each identifier as heads does, in one pass, since a join with heads takes a look at all of them for each.
var unlink = `
	WITH changed AS (SELECT kind, value FROM unnest($1::text[], $2::text[]) c(kind, value)),
	answering AS (SELECT i.*, min(i.standing) OVER (PARTITION BY i.kind, i.value, i.scope) AS best FROM asset_identifiers i JOIN changed USING (kind, value) WHERE i.relation = ''),
	scoped AS MATERIALIZED (
		SELECT a.*, min(asset_id) FILTER (WHERE standing = best) OVER (PARTITION BY kind, value, scope) AS first, max(asset_id) FILTER (WHERE standing = best) OVER (PARTITION BY kind, value, scope) AS last FROM answering a),
	` + clashing("clashing_answers", "scoped WHERE first = last AND standing = best") + `,
	doubted AS (
		SELECT s.*, first <> last OR bool_or(first = last AND standing = best AND (s.shared OR ` + clashes("s", "clashing_answers") + `)) OVER (PARTITION BY kind, value, scope) AS several FROM scoped s),
	everywhere AS (
		SELECT d.*, min(best) FILTER (WHERE scope = '') OVER (PARTITION BY kind, value) AS its_best, min(first) FILTER (WHERE scope = '') OVER (PARTITION BY kind, value) AS its_first, bool_or(several) FILTER (WHERE scope = '') OVER (PARTITION BY kind, value) AS its_several FROM doubted d),
	wrong AS MATERIALIZED (
		SELECT id FROM everywhere WHERE several OR first <> asset_id OR COALESCE(its_best <= standing AND (its_several OR its_first <> asset_id), false))
	DELETE FROM asset_links l USING wrong WHERE l.answer_id = wrong.id`

// singleAnswer is, for each of the pointers, the one asset of the best standing that answers to it, everywhere or in its place. One that names an address it is only true beside needs that to be answered in the same place and by nobody of a lower standing, or a sent cluster could vouch for what this server read.
const singleAnswer = `
	beside AS MATERIALIZED (
		SELECT b.beside, b.place, v.standing FROM (SELECT DISTINCT beside, place FROM pointers WHERE beside <> '' AND place <> '') b
		CROSS JOIN LATERAL (
			SELECT i.standing, bool_and(i.scope = b.place) AS there FROM asset_identifiers i
			WHERE i.value = b.beside AND i.kind = 'host' AND i.relation = '' AND i.scope IN ('', b.place) GROUP BY i.standing ORDER BY i.standing LIMIT 1) v
		WHERE v.there),
	answers AS (
		SELECT p.id, p.asset_id, h.first, h.last, h.answer, h.standing, min(h.standing) OVER (PARTITION BY p.id) AS best, p.beside = '' OR COALESCE(b.standing <= h.standing, false) AS there
		FROM pointers p JOIN heads h ON h.kind = p.kind AND h.value = p.value AND h.scope IN ('', p.place) LEFT JOIN beside b ON b.beside = p.beside AND b.place = p.place WHERE NOT p.shared),
	single AS (
		SELECT id, min(answer) AS answer, min(first) AS answering FROM answers WHERE standing = best AND there
		GROUP BY id, asset_id HAVING min(first) = max(last) AND min(first) <> asset_id)`

// pointersIn is the part of a query that has the pointers in from with where each of them runs, and whether it means one of two things.
func pointersIn(from string) string {
	return clashing("clashing_pointers", from) + `,
	pointers AS MATERIALIZED (
		SELECT p.id, p.asset_id, p.kind, p.value, p.shared OR ` + clashes("p", "clashing_pointers") + ` AS shared, ` + placeOfPointer + ` AS place, ` + besideOf + ` AS beside
		FROM ` + from + ` p LEFT JOIN source_places pl ON pl.writer = p.writer)`
}

// join links the next pointers at a changed identifier, up to $4 after the one $3 names, to the one asset of the best standing that answers to it, everywhere or in the pointer's place, takes away the links that no longer hold, and leaves a change behind for the pointers that are left.
var join = `
	WITH ` + heads + `,
	these AS MATERIALIZED (
		SELECT p.* FROM unnest($1::text[], $2::text[], $3::bigint[]) c(kind, value, after)
		CROSS JOIN LATERAL (SELECT * FROM asset_identifiers i WHERE i.kind = c.kind AND i.value = c.value AND i.relation <> '' AND i.id > c.after ORDER BY i.id LIMIT $4) p),
	` + pointersIn("these") + `,
	left_over AS (
		INSERT INTO asset_identifier_changes (kind, value, after_pointer) SELECT kind, value, max(id) FROM pointers GROUP BY kind, value HAVING count(*) = $4),
	` + singleAnswer + `,
	gone AS (
		DELETE FROM asset_links l USING pointers p WHERE l.pointer_id = p.id AND NOT EXISTS (SELECT 1 FROM single s WHERE s.id = p.id))
	INSERT INTO asset_links AS l (pointer_id, answer_id) SELECT id, answer FROM single
	ON CONFLICT (pointer_id) DO UPDATE SET answer_id = EXCLUDED.answer_id,
		made_at = CASE WHEN (SELECT asset_id FROM asset_identifiers WHERE id = l.answer_id) = (SELECT asset_id FROM asset_identifiers WHERE id = EXCLUDED.answer_id) THEN l.made_at ELSE NOW() END
	WHERE l.answer_id <> EXCLUDED.answer_id`

// findPlaces works out anew where the sources run that were reached at a changed address, and has their pointers joined anew where that changed.
func findPlaces(ctx context.Context, tx pgx.Tx, kinds, values []string) error {
	hosts := []string{}
	for i, kind := range kinds {
		if kind == string(pluginsdk.IdentifierHost) {
			hosts = append(hosts, values[i])
		}
	}
	rows, err := tx.Query(ctx, `SELECT writer, reached_at, found_scope, found_standing FROM source_places WHERE reached_at && $1::text[] ORDER BY writer FOR UPDATE`, hosts)
	if err != nil {
		return err
	}
	type source struct {
		Writer   string
		Reached  []string
		Scope    string
		Standing Standing
	}
	sources, err := pgx.CollectRows(rows, pgx.RowToStructByPos[source])
	if err != nil {
		return err
	}
	for _, src := range sources {
		hosts := make([]string, len(src.Reached))
		for i := range hosts {
			hosts[i] = string(pluginsdk.IdentifierHost)
		}
		rows, err := tx.Query(ctx, `WITH `+heads+` SELECT value, scope, standing, first, last,
			ARRAY(SELECT DISTINCT i.writer FROM asset_identifiers i WHERE i.asset_id = h.first AND i.relation = '' AND i.kind = h.kind AND i.value = h.value AND i.scope = h.scope AND i.standing = h.standing) FROM heads h WHERE scope <> ''`, hosts, src.Reached)
		if err != nil {
			return err
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[head])
		if err != nil {
			return err
		}
		// What somebody sent shows where a source runs only to themselves, who could have said so in the run. To others it is a place to choose.
		found = slices.DeleteFunc(found, func(h head) bool {
			return Standing(h.Standing) != RanHere && slices.ContainsFunc(h.Writers, func(w string) bool { return !sameAccount(w, src.Writer) })
		})
		scope, standing := placeFrom(src.Reached, found)
		if scope == src.Scope && standing == src.Standing {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE source_places SET found_scope = $2, found_standing = $3 WHERE writer = $1`, src.Writer, scope, standing); err != nil {
			return err
		}
		if err := joinAgain(ctx, tx, src.Writer); err != nil {
			return err
		}
	}
	return nil
}

// joinBeside has the pointers joined anew that are only true beside an address that changed. An address that is joined in steps has them joined at its first. Only sources that have a place are looked at, since they are few and the others have nothing joined.
func joinBeside(ctx context.Context, tx pgx.Tx, kinds, values []string, firsts []int64) error {
	var scopes []string
	for i, kind := range kinds {
		if kind == string(pluginsdk.IdentifierHost) && firsts[i] == 0 {
			scopes = append(scopes, besideScope+strings.ReplaceAll(values[i], ":", "/"))
		}
	}
	if len(scopes) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT marmot_look_again(array_agg(kind), array_agg(value)) FROM (
		SELECT DISTINCT i.kind, i.value FROM source_places s JOIN asset_identifiers i ON i.writer = s.writer
		WHERE (s.found_scope <> '' OR s.said_scope <> '') AND i.unplaced AND i.scope = ANY($1)) p`, scopes)
	return err
}

// joinAgain has the pointers of a source joined anew that depend on where it runs.
func joinAgain(ctx context.Context, tx pgx.Tx, writer string) error {
	_, err := tx.Exec(ctx, `SELECT marmot_look_again(array_agg(kind), array_agg(value)) FROM asset_identifiers WHERE writer = $1 AND relation <> '' AND (scope = '' OR unplaced)`, writer)
	return err
}

// head is one row of heads.
type head struct {
	Value, Scope string
	Standing     int
	First, Last  string
	// Writers are who says so of the first.
	Writers []string
}

// sentBy is, in SQL, who sent the run that says i, or its schedule.
const sentBy = `substring(i.writer FROM '#([^#/]*)(?:/[^#]*)?$')`

// splitWriter splits a writer of runs into what it reads and who owns it. The name of a pipeline may hold a #, and a zone may not.
func splitWriter(writer string) (reads, owner string) {
	at := strings.LastIndex(writer, "#")
	if at < 0 || !strings.Contains(writer[at:], ":") {
		return writer, ""
	}
	return writer[:at], writer[at+1:]
}

func pipelineOf(writer string) string {
	reads, _ := splitWriter(writer)
	reads = strings.TrimPrefix(reads, "run:")
	return reads[:max(0, strings.LastIndex(reads, "/"))]
}

// accountOf is who sent a run, such as user:1, or empty for a schedule's. Where a name in it could make the writer read as another's it is nobody's.
func accountOf(writer string) string {
	if strings.Count(writer, "#") != 1 {
		return ""
	}
	_, owner := splitWriter(writer)
	owner, _, _ = strings.Cut(owner, "/")
	if strings.HasPrefix(owner, "schedule:") {
		return ""
	}
	return owner
}

// sameAccount reports whether one account sent both runs.
func sameAccount(a, b string) bool { return accountOf(a) != "" && accountOf(a) == accountOf(b) }

// placeFrom says in which scope a source runs that was reached at these addresses, and of which standing that is: the only one, of the best standing, where one thing answers to every IP address and to every name that means another thing elsewhere. It takes one of each: the same name is in every cluster, and the same private address on every other network.
func placeFrom(reached []string, found []head) (string, Standing) {
	var needed []string
	addressed, named := false, false
	for _, value := range reached {
		switch {
		case isAddress(value):
			addressed = true
		case (pluginsdk.Identifier{Kind: pluginsdk.IdentifierHost, Value: value}).NeedsScope():
			named = true
		default:
			continue
		}
		needed = append(needed, value)
	}
	if !addressed || !named {
		return "", 0
	}
	byScope := map[string]map[string]head{}
	for _, h := range found {
		if h.First != h.Last {
			continue
		}
		if byScope[h.Scope] == nil {
			byScope[h.Scope] = map[string]head{}
		}
		byScope[h.Scope][h.Value] = h
	}
	place, best, tied := "", Community+1, false
	for scope, answers := range byScope {
		standing := RanHere
		same := !slices.ContainsFunc(needed, func(v string) bool {
			h, ok := answers[v]
			standing = max(standing, Standing(h.Standing))
			return !ok || h.First != answers[needed[0]].First
		})
		switch {
		case !same || standing > best:
		case standing == best:
			tied = true
		default:
			place, best, tied = scope, standing, false
		}
	}
	if tied || place == "" {
		return "", 0
	}
	return place, best
}

func isAddress(value string) bool {
	if a, err := netip.ParseAddrPort(value); err == nil {
		return a.IsValid()
	}
	_, err := netip.ParseAddr(strings.Trim(value, "[]"))
	return err == nil
}
