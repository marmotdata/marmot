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

// linkSendersQuery finds who still sends the links with the keys $1, by what each one's last completed run sent and what its runs since then did, however they ended or whether they still go. A pipeline that Marmot runs is one sender whatever it was called before. Of the run $2 only that run itself counts, and nothing of the destroyed pipeline $3.
const linkSendersQuery = `
	WITH held AS (
		SELECT c.entity_mrn, r.id, r.pipeline_name, r.source_name, r.owner, r.status, r.started_at
		FROM run_checkpoints c JOIN runs r ON r.id = c.run_id
		WHERE c.entity_type = 'lineage' AND c.entity_mrn = ANY($1) AND c.operation NOT IN ('deleted', 'failed') AND r.pipeline_name <> $3
	), senders AS (
		SELECT w.*, last.id AS last_id, last.started_at AS last_started
		FROM (SELECT DISTINCT pipeline_name, source_name, owner FROM held) w
		LEFT JOIN ingestion_schedules s ON w.owner = 'schedule:' || s.id::text
		LEFT JOIN LATERAL (
			SELECT l.id, l.started_at FROM (VALUES (w.pipeline_name, w.source_name), (s.name, s.plugin_id)) AS called(pipeline, source)
			CROSS JOIN LATERAL (
				SELECT r.id, r.started_at, r.completed_at FROM runs r
				WHERE r.pipeline_name = called.pipeline AND r.source_name = called.source AND r.owner = w.owner AND r.status = 'completed'
				  AND EXISTS (SELECT 1 FROM run_checkpoints c WHERE c.run_id = r.id)
				ORDER BY r.completed_at DESC LIMIT 1) l
			ORDER BY l.completed_at DESC LIMIT 1) last ON true
	)
	SELECT h.entity_mrn, h.pipeline_name, h.owner
	FROM held h JOIN senders s USING (pipeline_name, source_name, owner)
	LEFT JOIN runs mine ON mine.id = NULLIF($2, '')::uuid
	WHERE CASE WHEN mine.owner = h.owner AND (starts_with(h.owner, 'schedule:') OR mine.pipeline_name = h.pipeline_name AND mine.source_name = h.source_name)
		THEN h.id = mine.id
		ELSE h.id = s.last_id OR h.status <> 'completed' AND h.started_at > COALESCE(s.last_started, '-infinity') END
	GROUP BY 1, 2, 3
	ORDER BY starts_with(h.owner, 'schedule:') DESC, MAX(h.started_at) DESC, 2, 3`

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
	of, err := linkKeys(ctx, tx, source, target, links)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(of))
	for key := range of {
		keys = append(keys, key)
	}
	mine, destroyed := "", by.pipeline
	if by.run != nil {
		mine, destroyed = by.run.ID, ""
	}
	senders, noted := make([][]linkSender, len(links)), make([]bool, len(links))
	rows, err := tx.Query(ctx, linkSendersQuery, keys, mine, destroyed)
	if err != nil {
		return fmt.Errorf("reading who sends a link: %w", err)
	}
	var (
		key string
		who linkSender
	)
	if _, err := pgx.ForEachRow(rows, []any{&key, &who.pipeline, &who.owner}, func() error {
		senders[of[key]] = append(senders[of[key]], who)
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
		l, sends := &links[i], senders[i]
		if by.sent[lineageCheckpointKey(l.Type, source, target)] {
			continue
		}
		// A run of the last who sent it may be about to note that it did.
		var pipelines, running bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE pipeline_name = $1), EXISTS (SELECT 1 FROM runs WHERE pipeline_name = $1 AND status = 'running' AND pipeline_name <> $2 AND id IS DISTINCT FROM NULLIF($3, '')::uuid)`, l.DeclaredBy, destroyed, mine).Scan(&pipelines, &running); err != nil {
			return fmt.Errorf("reading whose a link is: %w", err)
		}
		scheduled := strings.HasPrefix(l.SentBy, lineage.SentBySchedule)
		if len(sends) == 0 {
			switch {
			case running:
			case pipelines && noted[i]:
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
		if !known && !running && (scheduled || l.SentBy == "" || l.SentBy == by.owner) || !scheduled && strings.HasPrefix(sends[0].owner, lineage.SentBySchedule) {
			l.SentBy = sends[0].owner
		}
	}
	return nil
}

// linkKeys are the keys under which runs may have noted the links between two assets, by the place of each: under every MRN the two had, and in the spellings earlier releases wrote.
func linkKeys(ctx context.Context, tx pgx.Tx, source, target string, links []lineage.Said) (map[string]int, error) {
	names := func(m string) ([]string, error) {
		rows, err := tx.Query(ctx, `SELECT $1::text UNION SELECT mrn FROM assets WHERE id = (SELECT entity_id FROM mrn_aliases WHERE kind = 'asset' AND alias = $1)
			UNION SELECT alias FROM mrn_aliases WHERE kind = 'asset' AND entity_id IN (SELECT id FROM assets WHERE mrn = $1 UNION SELECT entity_id FROM mrn_aliases WHERE kind = 'asset' AND alias = $1)`, m)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	sources, err := names(source)
	if err != nil {
		return nil, fmt.Errorf("reading the names of an asset: %w", err)
	}
	targets, err := names(target)
	if err != nil {
		return nil, fmt.Errorf("reading the names of an asset: %w", err)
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
					of["lineage:"+t+":"+from+" -> "+to] = i
				}
			}
		}
	}
	return of, nil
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
		for _, l := range left {
			key := lineageCheckpointKey(l.Type, l.Source, l.Target)
			if p.sent[key] {
				continue
			}
			if err := p.settle(ctx, key); err != nil {
				log.Warn().Err(err).Str("entity_mrn", key).Msg("Failed to settle a link left behind")
			}
		}
	}
}
