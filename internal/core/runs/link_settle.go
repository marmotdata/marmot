package runs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
)

// leaving is who stops saying something of two assets: a run that no longer sends it, or a whole pipeline that is destroyed, without a run.
type leaving struct {
	run             *plugin.Run
	pipeline, owner string
	// sent has the keys of what the run sent.
	sent map[string]bool
}

// linkSender is somebody whose runs still send a link.
type linkSender struct{ pipeline, owner string }

// linkSendersQuery finds who still sends the links with the keys $1, each of the link in $4, by the last word of each on it: of what its last completed run noted and what its runs since then did, however they ended or whether they still go. A pipeline that Marmot runs is one sender whatever it was called before, and one made anew under a deleted one's name speaks for that once it has completed a run. Of the run $2 only that run itself counts, and nothing of the destroyed pipeline $3.
const linkSendersQuery = `
	WITH held AS (
		SELECT k.link, c.operation, c.created_at, r.id, r.pipeline_name, r.source_name, r.owner, r.status, r.started_at,
			CASE WHEN starts_with(r.owner, 'schedule:') THEN r.owner ELSE concat_ws(chr(10), r.pipeline_name, r.source_name, r.owner) END AS who
		FROM unnest($1::text[], $4::int[]) AS k(key, link) JOIN run_checkpoints c ON c.entity_mrn = k.key JOIN runs r ON r.id = c.run_id
		WHERE c.entity_type = 'lineage' AND c.operation <> 'failed' AND r.pipeline_name <> $3
	), called AS (
		SELECT who, owner, pipeline_name, source_name FROM held
		UNION SELECT h.who, h.owner, s.name, s.plugin_id FROM held h JOIN ingestion_schedules s ON h.owner = 'schedule:' || s.id::text
	), last AS (
		SELECT DISTINCT ON (c.who) c.who, l.id, l.started_at FROM called c CROSS JOIN LATERAL (
			SELECT r.id, r.started_at, r.completed_at FROM runs r
			WHERE r.pipeline_name = c.pipeline_name AND r.source_name = c.source_name AND r.owner = c.owner AND r.status = 'completed'
			  AND EXISTS (SELECT 1 FROM run_checkpoints k WHERE k.run_id = r.id)
			ORDER BY r.completed_at DESC LIMIT 1) l
		ORDER BY c.who, l.completed_at DESC
	), word AS (
		SELECT DISTINCT ON (h.link, h.who) h.link, h.operation, h.pipeline_name, h.owner, h.started_at
		FROM held h LEFT JOIN last l USING (who) LEFT JOIN runs mine ON mine.id = NULLIF($2, '')::uuid
		WHERE CASE WHEN mine.owner = h.owner AND (starts_with(h.owner, 'schedule:') OR mine.pipeline_name = h.pipeline_name AND mine.source_name = h.source_name)
			THEN h.id = mine.id
			ELSE h.id = l.id OR h.status <> 'completed' AND h.started_at > COALESCE(l.started_at, '-infinity') END
		ORDER BY h.link, h.who, h.created_at DESC
	)
	SELECT w.link, w.pipeline_name, w.owner FROM word w
	WHERE w.operation <> 'deleted' AND NOT (starts_with(w.owner, 'schedule:') AND NOT EXISTS (SELECT 1 FROM ingestion_schedules s WHERE w.owner = 'schedule:' || s.id::text)
		AND EXISTS (SELECT 1 FROM ingestion_schedules s JOIN runs r ON r.pipeline_name = s.name AND r.source_name = s.plugin_id AND r.owner = 'schedule:' || s.id::text AND r.status = 'completed' WHERE s.name = w.pipeline_name))
	ORDER BY starts_with(w.owner, 'schedule:') DESC, w.started_at DESC, 2, 3`

// lastWriterQuery is, of a link with the declarer $1 and the sender $4, whether runs have the declarer's name, whether whoever wrote the link last may be about to note that it did, and whether its sender may. Anybody can leave a run open under any name, so one only counts as the writer's with the sender's own key, or where a pipeline of Marmot's kept its key while somebody under another name wrote the link after it. $2 is a pipeline that is destroyed, $3 the run and $5 the pipeline that stops sending the link.
const lastWriterQuery = `
	WITH going AS (SELECT pipeline_name, owner FROM runs WHERE status = 'running' AND pipeline_name <> $2 AND id IS DISTINCT FROM NULLIF($3, '')::uuid)
	SELECT EXISTS (SELECT 1 FROM runs WHERE pipeline_name = $1),
		EXISTS (SELECT 1 FROM going WHERE pipeline_name = $1 AND (owner = $4 OR ($4 = '' OR starts_with($4, 'schedule:')) AND $1 <> $5)),
		$4 <> '' AND EXISTS (SELECT 1 FROM going WHERE owner = $4 AND (pipeline_name = $1 OR EXISTS (SELECT 1 FROM ingestion_schedules s WHERE $4 = 'schedule:' || s.id::text AND s.name = pipeline_name)))`

// settleLink has the links between two assets be those that somebody still says, after someone may have stopped saying the one that key names. A link is handed to another who sends it, and goes when it was only ever a pipeline's and no run sends it any more. One that a person or an API call declared stays. It returns the keys of those that went.
func (s *service) settleLink(ctx context.Context, key string, by *leaving) ([]string, error) {
	_, source, target, ok := parseLineageCheckpointKey(key)
	if !ok || s.lineageService == nil {
		return nil, nil
	}
	gone, err := s.lineageService.SettleLinks(ctx, source, target, func(tx pgx.Tx, links []lineage.Said) error {
		return settle(ctx, tx, source, target, links, by)
	})
	if err != nil {
		return nil, fmt.Errorf("settling links: %w", err)
	}
	keys := make([]string, 0, len(gone))
	for _, l := range gone {
		keys = append(keys, lineageCheckpointKey(l.Type, source, target))
	}
	return keys, nil
}

func settle(ctx context.Context, tx pgx.Tx, source, target string, links []lineage.Said, by *leaving) error {
	of, more, err := linkKeys(ctx, tx, source, target, links)
	if err != nil {
		return err
	}
	keys, at := make([]string, 0, len(of)), make([]int, 0, len(of))
	for key, link := range of {
		keys, at = append(keys, key), append(at, link)
	}
	mine, destroyed := "", by.pipeline
	if by.run != nil {
		mine, destroyed = by.run.ID, ""
	}
	senders, noted := make([][]linkSender, len(links)), make([]bool, len(links))
	rows, err := tx.Query(ctx, linkSendersQuery, keys, mine, destroyed, at)
	if err != nil {
		return fmt.Errorf("reading who sends a link: %w", err)
	}
	var (
		key  string
		link int
		who  linkSender
	)
	if _, err := pgx.ForEachRow(rows, []any{&link, &who.pipeline, &who.owner}, func() error {
		senders[link] = append(senders[link], who)
		return nil
	}); err != nil {
		return fmt.Errorf("reading who sends a link: %w", err)
	}
	rows, err = tx.Query(ctx, `SELECT k FROM unnest($1::text[]) k WHERE EXISTS (SELECT 1 FROM run_checkpoints WHERE entity_type = 'lineage' AND entity_mrn = k AND operation <> 'failed')`, keys)
	if err != nil {
		return fmt.Errorf("reading whether a run ever sent a link: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&key}, func() error { noted[of[key]] = true; return nil }); err != nil {
		return fmt.Errorf("reading whether a run ever sent a link: %w", err)
	}

	for i := range links {
		l := &links[i]
		said := sameRelation(links, i)
		sends := senders[said]
		// What was noted under names that weren't looked up may be of anybody but whoever stops.
		if by.sent[lineageCheckpointKey(l.Type, source, target)] || more && l.SentBy != by.owner {
			continue
		}
		var pipelines, writing, sending bool
		if err := tx.QueryRow(ctx, lastWriterQuery, l.DeclaredBy, destroyed, mine, l.SentBy, by.pipeline).Scan(&pipelines, &writing, &sending); err != nil {
			return fmt.Errorf("reading whose a link is: %w", err)
		}
		scheduled := strings.HasPrefix(l.SentBy, lineage.SentBySchedule)
		if len(sends) == 0 {
			switch {
			case writing || scheduled && sending:
				if scheduled && !sending {
					l.SentBy = ""
				}
			case pipelines && noted[said]:
				l.Gone = true
			case scheduled || l.SentBy == by.owner:
				l.SentBy = ""
			}
			continue
		}
		if pipelines && !slices.ContainsFunc(sends, func(s linkSender) bool { return s.pipeline == l.DeclaredBy }) {
			l.DeclaredBy = sends[0].pipeline
		}
		// An account may have sent it outside a run, which nothing else notes.
		known := slices.ContainsFunc(sends, func(s linkSender) bool { return s.owner == l.SentBy })
		if !known && !sending && (scheduled || l.SentBy == "" || l.SentBy == by.owner) || !scheduled && strings.HasPrefix(sends[0].owner, lineage.SentBySchedule) {
			l.SentBy = sends[0].owner
		}
	}
	return nil
}

// sameRelation is the place of the first link that says the same as the one at i. Two assets that were merged can have two.
func sameRelation(links []lineage.Said, i int) int {
	return slices.IndexFunc(links, func(l lineage.Said) bool { return lineage.Relation(l.Type) == lineage.Relation(links[i].Type) })
}

// maxNames is how many names of an asset are looked up, the latest first. A push can give an asset a new one each time, and the names of two assets multiply.
const maxNames = 20

// linkKeys are the keys under which runs may have noted the links between two assets, by the place of the first that says the same: under the MRNs the two had, and in the spellings earlier releases wrote. It reports whether an asset had more names than are looked up.
func linkKeys(ctx context.Context, tx pgx.Tx, source, target string, links []lineage.Said) (map[string]int, bool, error) {
	more := false
	names := func(m string) ([]string, error) {
		rows, err := tx.Query(ctx, `
			WITH found AS (SELECT id, mrn FROM assets WHERE mrn = $1 UNION SELECT a.id, a.mrn FROM mrn_aliases m JOIN assets a ON a.id = m.entity_id WHERE m.kind = 'asset' AND m.alias = $1)
			SELECT name FROM (SELECT $1::text AS name, 'infinity'::timestamptz AS since UNION ALL SELECT mrn, 'infinity' FROM found
				UNION ALL SELECT alias, created_at FROM mrn_aliases WHERE kind = 'asset' AND entity_id IN (SELECT id FROM found)) named
			GROUP BY name ORDER BY max(since) DESC, name LIMIT $2`, m, maxNames+1)
		if err != nil {
			return nil, err
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if len(found) > maxNames {
			found, more = found[:maxNames], true
		}
		return found, err
	}
	sources, err := names(source)
	if err != nil {
		return nil, false, fmt.Errorf("reading the names of an asset: %w", err)
	}
	targets, err := names(target)
	if err != nil {
		return nil, false, fmt.Errorf("reading the names of an asset: %w", err)
	}
	of := map[string]int{}
	for i, l := range links {
		types := []string{strings.ToLower(lineage.Relation(l.Type)), strings.ToLower(l.Type)}
		if types[0] == strings.ToLower(lineage.Relation("")) {
			types = append(types, "")
		}
		for _, t := range types {
			for _, from := range sources {
				for _, to := range targets {
					of["lineage:"+t+":"+from+" -> "+to] = sameRelation(links, i)
				}
			}
		}
	}
	return of, more, nil
}

// settledPairs settles the links a run no longer sends, all those between two assets at once and once.
type settledPairs struct {
	service  *service
	run      *plugin.Run
	sent     map[string]bool
	response *ProcessAssetsResponse
	done     map[string]error
}

func (p *settledPairs) settle(ctx context.Context, key string) error {
	_, source, target, _ := parseLineageCheckpointKey(key)
	pair := source + " -> " + target
	if err, done := p.done[pair]; done {
		return err
	}
	gone, err := p.service.settleLink(ctx, key, &leaving{run: p.run, pipeline: p.run.PipelineName, owner: p.run.Owner, sent: p.sent})
	p.done[pair] = err
	for _, key := range gone {
		p.response.LineageDeleted++
		p.service.recordDeleted(ctx, p.run, "lineage", key)
	}
	return err
}

// settleRenamed settles the links that a pipeline of Marmot's read under another name and doesn't send with its first run under this one, whose baseline has nothing of them. Only between assets that the run found: one that finds nothing, as when its source can't be reached, doesn't tell that a link is gone.
func (p *settledPairs) settleRenamed(ctx context.Context) {
	if p.service.lineageService == nil || !strings.HasPrefix(p.run.Owner, lineage.SentBySchedule) {
		return
	}
	read, err := p.service.lineageService.LinksSentBy(ctx, p.run.Owner)
	if err != nil {
		log.Warn().Err(err).Str("run_id", p.run.RunID).Msg("Failed to look for links read under an earlier name")
		return
	}
	found := map[string]bool{}
	for _, a := range p.response.Assets {
		if a.MRN != "" && a.Status != StatusFailed && a.Status != StatusSkipped && !a.isClosed() {
			found[a.MRN] = true
		}
	}
	p.settleUnsent(ctx, slices.DeleteFunc(read, func(l lineage.Declared) bool { return !found[l.Source] || !found[l.Target] }))
}

// settleUnsent settles those of links that the run didn't send.
func (p *settledPairs) settleUnsent(ctx context.Context, links []lineage.Declared) {
	for _, l := range links {
		key := lineageCheckpointKey(l.Type, l.Source, l.Target)
		if p.sent[key] {
			continue
		}
		if err := p.settle(ctx, key); err != nil {
			log.Warn().Err(err).Str("entity_mrn", key).Msg("Failed to settle a link left behind")
		}
	}
}

// settleLeft settles the links that bear this pipeline's name, lie between assets it sent links between and say what it didn't send. An earlier release kept one link for two assets, with the type of the first who sent it and the name of the last, so the first may have stopped long ago. That needs a run that still sends something between the two: a link that somebody stopped sending through v0.16.3 stays when no later run does, and one sender doing so is enough.
func (p *settledPairs) settleLeft(ctx context.Context) {
	if p.service.lineageService == nil {
		return
	}
	for links := range slices.Chunk(p.response.Lineage, linksAtOnce) {
		declared := make([]lineage.Declared, 0, len(links))
		for _, l := range links {
			declared = append(declared, lineage.Declared{Source: l.Source, Target: l.Target, Type: l.Type})
		}
		left, err := p.service.lineageService.LinksLeft(ctx, declared, p.run.PipelineName)
		if err != nil {
			log.Warn().Err(err).Str("run_id", p.run.RunID).Msg("Failed to look for links left behind")
			return
		}
		p.settleUnsent(ctx, left)
	}
}
