package land

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// jobs are the types that read and write data. One that no other rule places lies where all that it writes lies, or all that it reads where it writes nothing.
var jobs = []string{"dag", "dataflow", "flow", "job", "pipeline", "process", "sync", "task", "workflow"}

func isJob(kind string) bool { return slices.Contains(jobs, strings.ToLower(kind)) }

// Data flows from the source of a link to its target, so what a job writes is at the target of these and what it reads at the source of those.
var (
	writing = []string{"DIRECT", "DLQ", "FEEDS", "PRODUCES"}
	reading = []string{"CONSUMES", "DIRECT", "FEEDS"}
)

// placeJobs is jobsByData in the database, once every other thing is placed and saved: for jobs, and those they contain, with one place among what they write. A container that is a place itself needs none.
var placeJobs = `
	WITH loose AS MATERIALIZED (
		SELECT a.id, a.mrn, m.rule = '` + ruleHolds + `' AS holds FROM land_members m JOIN assets a ON a.id = m.asset_id
		WHERE m.place_id IS NULL AND lower(a.type) IN (` + quote(jobs) + `)
			AND NOT (m.rule = '` + ruleHolds + `' AND EXISTS (SELECT 1 FROM land_places p WHERE p.rung = '` + rungContainer + `' AND p.key = m.lies AND p.state IN ('` + live + `', '` + divided + `')))
	), doers AS (
		SELECT id, mrn FROM loose
		UNION SELECT l.id, c.mrn FROM loose l JOIN lineage_edges e ON e.source_mrn = l.mrn AND e.type = '` + contains + `' AND e.origin <> 'observed' JOIN assets c ON c.mrn = e.target_mrn AND lower(c.type) IN (` + quote(jobs) + `)
	), data AS (
		SELECT d.id, TRUE AS written, e.target_mrn AS mrn FROM doers d JOIN lineage_edges e ON e.source_mrn = d.mrn AND e.type IN (` + quote(writing) + `) AND e.origin <> 'observed'
		UNION SELECT d.id, FALSE, e.source_mrn FROM doers d JOIN lineage_edges e ON e.target_mrn = d.mrn AND e.type IN (` + quote(reading) + `) AND e.origin <> 'observed'
	), lying AS (
		SELECT d.id, d.written, bool_or(d.written) OVER (PARTITION BY d.id) AS writes, t.id AS thing, t.mrn COLLATE "C" AS mrn, m.place_id, m.inner_id
		FROM data d JOIN assets t ON t.mrn = d.mrn AND lower(t.type) NOT IN (` + quote(jobs) + `) LEFT JOIN land_members m ON m.asset_id = t.id
	), one AS (
		SELECT id, writes, (array_agg(place_id))[1] AS place, (array_agg(thing ORDER BY mrn))[1] AS through,
			count(DISTINCT inner_id) = 1 AS inside, (array_agg(inner_id) FILTER (WHERE inner_id IS NOT NULL))[1] AS inner_place, (array_agg(thing ORDER BY mrn) FILTER (WHERE inner_id IS NOT NULL))[1] AS inner_through
		FROM lying WHERE written = writes AND place_id IS NOT NULL GROUP BY id, writes HAVING count(DISTINCT place_id) = 1
	)
	UPDATE land_members m SET place_id = o.place, rule = r.rule, through_id = o.through, waits = NULL,
		inner_id = CASE WHEN o.inside THEN o.inner_place END, inner_rule = CASE WHEN o.inside THEN r.rule ELSE '' END, inner_through_id = CASE WHEN o.inside THEN o.inner_through END
	FROM one o JOIN loose l USING (id), LATERAL (SELECT CASE WHEN o.writes THEN '` + ruleWrites + `' ELSE '` + ruleReads + `' END AS rule) r
	WHERE m.asset_id = o.id RETURNING m.place_id::text, COALESCE(m.inner_id::text, ''), l.holds`

// placeJobs places the jobs that nothing else did, also where only a link came since, and says whether there were any.
func (p *pass) placeJobs(ctx context.Context) (bool, error) {
	rows, err := p.tx.Query(ctx, placeJobs)
	if err != nil {
		return false, fmt.Errorf("placing jobs with their data: %w", err)
	}
	places, inners := map[string]int{}, map[string]int{}
	var in, inner string
	var holds bool
	if _, err := pgx.ForEachRow(rows, []any{&in, &inner, &holds}, func() error {
		places[in]++
		if inner != "" {
			inners[inner]++
		}
		if holds {
			p.land.things++
			p.land.touched = true
		}
		return nil
	}); err != nil {
		return false, fmt.Errorf("placing jobs with their data: %w", err)
	}
	if len(places) == 0 {
		return false, nil
	}
	var at []*place
	for _, k := range p.land.kids {
		if n := places[k.id]; n > 0 && k.state == live {
			k.things, k.touched = k.things+n, true
			at = append(at, k)
		}
	}
	if err := p.readKids(ctx, at); err != nil {
		return false, err
	}
	for _, k := range at {
		for _, i := range k.kids {
			if n := inners[i.id]; n > 0 && i.state == live {
				i.things, i.touched = i.things+n, true
			}
		}
		k.show()
	}
	p.land.show()
	return true, p.savePlaces(ctx)
}

// jobsByData puts the jobs among things that lie nowhere where their data lies, for somebody who sees only byMRN.
func (l *ladder) jobsByData(ctx context.Context, db querier, land *place, things []*item, byMRN map[string]*item) error {
	doers, mrns := map[string][]*item{}, []string{}
	var loose []*item
	for _, t := range things {
		if !isJob(t.kind) || t.seat.in != nil || t.lies.holds && land.isPlace(t.lies.deepest()) {
			continue
		}
		loose = append(loose, t)
		for _, d := range append([]*item{t}, t.children...) {
			if isJob(d.kind) {
				doers[d.mrn], mrns = append(doers[d.mrn], t), append(mrns, d.mrn)
			}
		}
	}
	if len(loose) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		SELECT source_mrn, target_mrn, TRUE FROM lineage_edges WHERE source_mrn = ANY($1) AND type IN (`+quote(writing)+`) AND origin <> 'observed'
		UNION ALL SELECT target_mrn, source_mrn, FALSE FROM lineage_edges WHERE target_mrn = ANY($1) AND type IN (`+quote(reading)+`) AND origin <> 'observed'`, mrns)
	if err != nil {
		return fmt.Errorf("reading the data of jobs: %w", err)
	}
	written, read := map[*item][]*item{}, map[*item][]*item{}
	var doer, data string
	var writes bool
	if _, err := pgx.ForEachRow(rows, []any{&doer, &data, &writes}, func() error {
		d := byMRN[data]
		if d == nil || isJob(d.kind) {
			return nil
		}
		for _, t := range doers[doer] {
			if writes {
				written[t] = append(written[t], d)
			} else {
				read[t] = append(read[t], d)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("reading the data of jobs: %w", err)
	}
	for _, t := range loose {
		of, rule := written[t], ruleWrites
		if len(of) == 0 {
			of, rule = read[t], ruleReads
		}
		at, inner := onlyPlace(of, func(d *item) *place { return d.seat.in }), onlyPlace(of, func(d *item) *place { return d.inner.in })
		if at == nil {
			continue
		}
		counted := t.counts()
		t.seat = seat{in: at.seat.in, rule: rule, through: at.id}
		at.seat.in.things++
		if !counted {
			land.things++
		}
		t.inner = seat{}
		if inner != nil {
			t.inner = seat{in: inner.inner.in, rule: rule, through: inner.id}
			inner.inner.in.things++
		}
	}
	for _, k := range land.kids {
		k.show()
	}
	land.show()
	return nil
}

// onlyPlace returns the first of the things in the one place that they lie in, or nil where that is none or several.
func onlyPlace(things []*item, in func(*item) *place) *item {
	things = slices.DeleteFunc(slices.Clone(things), func(t *item) bool { return in(t) == nil })
	if len(things) == 0 || slices.ContainsFunc(things, func(t *item) bool { return in(t) != in(things[0]) }) {
		return nil
	}
	return slices.MinFunc(things, func(a, b *item) int { return cmp.Compare(a.mrn, b.mrn) })
}

// isPlace says whether a container is one of p's own.
func (p *place) isPlace(key string) bool {
	k := p.kid(rungContainer, key)
	return k != nil && (k.state == live || k.state == divided)
}

// Placing is, in SQL, whether things are being placed at this moment, by any server of the instance: one holds the lock and there is something to place.
var Placing = fmt.Sprintf(`EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1 AND database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND (classid::bigint << 32) | objid::bigint = %d)
	AND EXISTS (SELECT 1 FROM land_changed)`, passLock)
