// Package suggest offers the sources that what is connected already names: the databases among the containers of a connected Docker host, and what the files of connected repositories name. It calls nothing. A pipeline's run leaves clues, core plugins say in recognises.json which clues mean them, and what nobody has connected or ignored is offered.
package suggest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

// ErrNotFound is returned for a suggestion that is not offered, or no longer.
var ErrNotFound = errors.New("suggestion not found")

// Here is what the engine has to know of Marmot itself.
type Here struct {
	// Databases are the host:port of Marmot's own database, which is never offered, and of the pooler in front of it.
	Databases []string
	// Contained says that Marmot runs in a container.
	Contained bool
	// Names are the host name and addresses of the machine, as Marmot sees them.
	Names []string
	// Database is the name of Marmot's own database.
	Database string
}

type Service struct {
	db   *pgxpool.Pool
	here Here
	// answers is where Marmot's own database says that it answers.
	answers func(context.Context) (ownDatabase, error)
	known   recogniser
	// pointers tells what the catalog points at, and addresses are the forms of the web addresses that core plugins read.
	pointers  Pointers
	addresses map[string][]recognise.Address
}

func NewService(db *pgxpool.Pool, manifest *install.Manifest, here Here) *Service {
	declared := manifest.Declarations()
	return &Service{db: db, here: here, answers: func(ctx context.Context) (ownDatabase, error) { return whereItAnswers(ctx, db) }, known: recogniser{manifest: manifest, declarations: declared}, addresses: undoubted(declared)}
}

// whereItAnswers asks a database for the address and port its connection arrived at. In a container that is the container's own, whatever published port or name led there. Over a socket there is none.
func whereItAnswers(ctx context.Context, db *pgxpool.Pool) (ownDatabase, error) {
	var d ownDatabase
	err := db.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		if err := conn.QueryRow(ctx, `SELECT COALESCE(host(inet_server_addr()), ''), COALESCE(inet_server_port(), 0)`).Scan(&d.answers.host, &d.answers.port); err != nil {
			return err
		}
		if dialled, ok := conn.Conn().PgConn().Conn().RemoteAddr().(*net.TCPAddr); ok {
			d.direct = dialled.IP.Equal(net.ParseIP(d.answers.host))
			d.faraway = dialled.IP.IsGlobalUnicast() && !dialled.IP.IsPrivate() && !shared.Contains(dialled.IP)
		}
		return nil
	})
	if err != nil {
		return ownDatabase{}, fmt.Errorf("asking Marmot's database where it answers: %w", err)
	}
	return d, nil
}

// ownerOfSchedule starts the owner of a run that Marmot itself made for a pipeline. What a run on someone's laptop saw is near that laptop and not near Marmot.
const ownerOfSchedule = "schedule:"

// readers are the plugins whose assets hold clues, and what replaces those of a pipeline with what its writer has in the catalog now.
var readers = map[string]func(ctx context.Context, tx pgx.Tx, schedule, writer string) error{
	"docker": saveContainers,
	"github": readRepositories,
}

// clue is one thing a pipeline saw, with the asset it is in the catalog.
type clue struct {
	asset string
	container
}

const refreshTimeout = 30 * time.Second

// IngestionFinished reads the clues of a pipeline again once a run of it has succeeded. A run that failed says nothing about what is still there.
func (s *Service) IngestionFinished(ctx context.Context, run *plugin.Run) {
	if run.Status != plugin.StatusCompleted || readers[run.SourceName] == nil || !strings.HasPrefix(run.Owner, ownerOfSchedule) {
		return
	}
	go func() {
		defer fault.Caught(fault.About{"pipeline": run.PipelineName}, "Finding sources to suggest failed")
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
		defer cancel()
		if err := s.refresh(ctx, run); err != nil {
			log.Warn().Err(err).Str("pipeline", run.PipelineName).Msg("Sources to suggest are as they were before the run")
		}
	}()
}

// refresh replaces a pipeline's clues with what its assets hold now.
func (s *Service) refresh(ctx context.Context, run *plugin.Run) error {
	schedule := strings.TrimPrefix(run.Owner, ownerOfSchedule)
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Two runs that end at once take turns, and the second reads what the first left.
		var id, endpoint string
		err := tx.QueryRow(ctx, `SELECT id::text, COALESCE(config->>'host', '') FROM ingestion_schedules WHERE id::text = $1 AND plugin_id = $2 FOR NO KEY UPDATE`, schedule, run.SourceName).Scan(&id, &endpoint)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("locking the pipeline: %w", err)
		}
		// Pointed elsewhere while it ran, it saw nothing of where it points now, and older clues say themselves where they are from.
		var moved bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE run_id = $1 AND config->>'host' <> $2)`, run.RunID, endpoint).Scan(&moved); err != nil {
			return fmt.Errorf("reading what the run read: %w", err)
		}
		if moved {
			return nil
		}
		return readers[run.SourceName](ctx, tx, id, runs.WriterKey(run.PipelineName, run.SourceName, run.Owner))
	})
}

// saveContainers replaces a Docker pipeline's clues with the containers that run now.
func saveContainers(ctx context.Context, tx pgx.Tx, schedule, writer string) error {
	var endpoint string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(config->>'host', '') FROM ingestion_schedules WHERE id = $1`, schedule).Scan(&endpoint); err != nil {
		return fmt.Errorf("reading where the pipeline points: %w", err)
	}
	clues, err := readContainers(ctx, tx, writer)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM source_clues WHERE schedule_id = $1`, schedule); err != nil {
		return fmt.Errorf("removing old clues: %w", err)
	}
	batch := &pgx.Batch{}
	for _, c := range clues {
		c.From = idOf(endpoint)
		facts, err := json.Marshal(c.container)
		if err != nil {
			return fmt.Errorf("encoding a clue: %w", err)
		}
		batch.Queue(`INSERT INTO source_clues (schedule_id, asset_id, kind, thing, facts) VALUES ($1, $2, 'container', $3, $4) ON CONFLICT DO NOTHING`, schedule, c.asset, c.thing(), facts)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("saving clues: %w", err)
	}
	return nil
}

// testLabel is on every container that Testcontainers starts for the length of a test.
const testLabel = "org.testcontainers"

// jobVariable is in every container that a GitHub Actions runner starts for the length of a job.
const jobVariable = "GITHUB_ACTIONS"

// jobProject is a Compose project that is named after one numbered run of a build.
var jobProject = regexp.MustCompile(`(^|[-_])(ci|build|job|pr)[-_]?\d+([-_]|$)`)

// readContainers returns the running containers a Docker pipeline has in the catalog. It reads what the pipeline itself wrote, so nobody else's edit of an asset makes a clue.
func readContainers(ctx context.Context, tx pgx.Tx, writer string) ([]clue, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.asset_id, c.fields->>'type', COALESCE(c.fields->>'name', ''), COALESCE(c.fields->'metadata', '{}')
		FROM asset_contributions c
		JOIN assets a ON a.id = c.asset_id
		WHERE c.writer = $1 AND c.fields->>'type' IN ('Host', 'Container')`, writer)
	if err != nil {
		return nil, fmt.Errorf("reading containers: %w", err)
	}
	defer rows.Close()
	desktops := map[string]bool{}
	var out []clue
	for rows.Next() {
		var asset, kind, name string
		var data []byte
		if err := rows.Scan(&asset, &kind, &name, &data); err != nil {
			return nil, fmt.Errorf("reading a container: %w", err)
		}
		var m struct {
			Host             string   `json:"host"`
			Image            string   `json:"image"`
			State            string   `json:"state"`
			OS               string   `json:"os"`
			Ports            []string `json:"ports"`
			Networks         []string `json:"networks"`
			Addresses        []string `json:"addresses"`
			ComposeProject   string   `json:"compose_project"`
			ComposeService   string   `json:"compose_service"`
			EnvironmentNames []string `json:"environment_names"`
			LabelNames       []string `json:"label_names"`
		}
		// One asset in another shape is no reason to lose the rest.
		if err := json.Unmarshal(data, &m); err != nil {
			log.Debug().Err(err).Str("asset_id", asset).Msg("A container is not read for clues")
			continue
		}
		if kind == "Host" {
			desktops[name] = m.OS == "Docker Desktop"
			continue
		}
		if m.State != "running" || slices.Contains(m.LabelNames, testLabel) || slices.Contains(m.EnvironmentNames, jobVariable) || jobProject.MatchString(m.ComposeProject) {
			continue
		}
		out = append(out, clue{asset: asset, container: container{Name: name, Host: m.Host, Image: m.Image, Project: m.ComposeProject, Service: m.ComposeService, Environment: m.EnvironmentNames, Ports: m.Ports, Networks: m.Networks, Addresses: m.Addresses}})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading containers: %w", err)
	}
	for i := range out {
		out[i].Desktop = desktops[out[i].Host]
	}
	return out, nil
}

// keptFor is how long clues count. Each good run of a pipeline makes them anew, so older ones are of a pipeline that is paused or keeps failing, and what it saw may be long gone.
const keptFor = "30 days"

// List returns what to offer now, best first. It checks no rights and names containers and hosts, so the caller makes sure that the person may connect a source (ingestion:manage) and see assets (assets:view).
func (s *Service) List(ctx context.Context) ([]Suggestion, error) {
	in := input{ignored: map[string]bool{}, contained: s.here.Contained, names: s.here.Names}
	for _, own := range s.here.Databases {
		host, port, err := net.SplitHostPort(own)
		if n, bad := strconv.Atoi(port); err == nil && bad == nil {
			in.own = append(in.own, address{host, n})
		}
	}
	rows, err := s.db.Query(ctx, `SELECT kind, COALESCE(schedule_id::text, ''), thing, facts, created_at > pg_postmaster_start_time() FROM source_clues WHERE kind = 'ignored' OR created_at > NOW() - $1::interval`, keptFor)
	if err != nil {
		return nil, fmt.Errorf("reading clues: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, thing string
		var seen sighting
		var facts []byte
		if err := rows.Scan(&kind, &seen.schedule, &thing, &facts, &seen.current); err != nil {
			return nil, fmt.Errorf("reading a clue: %w", err)
		}
		if kind == "ignored" {
			in.ignored[thing] = true
			// One ignored before its plugin was kept says less, which is no reason to list nothing.
			var what ignoredFacts
			if json.Unmarshal(facts, &what) == nil && what.Plugin != "" {
				in.ignoredPlugins = append(in.ignoredPlugins, what.Plugin)
			}
			continue
		}
		if kind == "repository" {
			var r repository
			if err := json.Unmarshal(facts, &r); err != nil {
				return nil, fmt.Errorf("decoding a clue: %w", err)
			}
			in.repositories = append(in.repositories, r)
			continue
		}
		if err := json.Unmarshal(facts, &seen.container); err != nil {
			return nil, fmt.Errorf("decoding a clue: %w", err)
		}
		in.seen = append(in.seen, seen)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading clues: %w", err)
	}
	if len(in.seen)+len(in.repositories) == 0 {
		return []Suggestion{}, nil
	}
	if in.ownDatabase, err = s.answers(ctx); err != nil {
		return nil, err
	}
	in.name = s.here.Database
	if in.pipelines, err = s.pipelines(ctx); err != nil {
		return nil, err
	}
	return s.known.suggestions(in), nil
}

// recentRuns is how long a pipeline that Marmot does not run itself counts as connected after its last good run.
const recentRuns = "30 days"

// pipelines returns every source that is connected: the pipelines Marmot runs, and those that people run with the CLI. Secrets in their settings are encrypted in the first and masked in the second.
func (s *Service) pipelines(ctx context.Context) ([]pipeline, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id::text, plugin_id, config FROM ingestion_schedules
		UNION ALL
		SELECT '', source_name, config FROM (
			SELECT DISTINCT ON (pipeline_name, source_name, owner) source_name, config
			FROM runs
			WHERE status = 'completed' AND owner NOT LIKE 'schedule:%' AND completed_at > NOW() - $1::interval
			ORDER BY pipeline_name, source_name, owner, completed_at DESC
		) cli`, recentRuns)
	if err != nil {
		return nil, fmt.Errorf("reading pipelines: %w", err)
	}
	defer rows.Close()
	var out []pipeline
	for rows.Next() {
		var p pipeline
		var config []byte
		if err := rows.Scan(&p.schedule, &p.plugin, &config); err != nil {
			return nil, fmt.Errorf("reading a pipeline: %w", err)
		}
		if len(config) > 0 {
			if err := json.Unmarshal(config, &p.config); err != nil {
				return nil, fmt.Errorf("decoding a pipeline's settings: %w", err)
			}
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading pipelines: %w", err)
	}
	return out, nil
}

// Ignore stops offering a suggestion for good, for everyone. Only what is offered can be ignored, and of what would help only by somebody who is told of it: the ids can be guessed, so that anyone else would learn by the answer what the catalog points at.
func (s *Service) Ignore(ctx context.Context, id, by string, told bool) error {
	offered, err := s.List(ctx)
	if err != nil {
		return err
	}
	listed := len(offered)
	if told {
		if help, err := s.WouldHelp(ctx); err != nil {
			return err
		} else if help != nil {
			offered = append(offered, Suggestion{ID: help.ID, PluginID: help.PluginID, key: pluginKey(help.PluginID)})
		}
	}
	at := slices.IndexFunc(offered, func(o Suggestion) bool { return o.ID == id })
	if at < 0 {
		return ErrNotFound
	}
	facts, err := json.Marshal(ignoredFacts{By: by, Plugin: offered[at].PluginID, Pointed: at >= listed})
	if err != nil {
		return fmt.Errorf("encoding what was ignored: %w", err)
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO source_clues (kind, thing, facts) VALUES ('ignored', $1, $2) ON CONFLICT DO NOTHING`, offered[at].key, facts); err != nil {
		return fmt.Errorf("ignoring a suggestion: %w", err)
	}
	return nil
}

// ignoredFacts is who ignored a source and what it was, since the container itself may be gone by the time a file names one like it.
type ignoredFacts struct {
	By     string `json:"by"`
	Plugin string `json:"plugin,omitempty"`
	// Pointed says that it was offered for what the catalog points at.
	Pointed bool `json:"pointed,omitempty"`
}

// Restore offers an ignored thing again, by the rule of Ignore.
func (s *Service) Restore(ctx context.Context, id string, told bool) error {
	rows, err := s.db.Query(ctx, `SELECT thing FROM source_clues WHERE kind = 'ignored' AND ($1 OR facts->'pointed' IS NULL)`, told)
	if err != nil {
		return fmt.Errorf("reading what is ignored: %w", err)
	}
	things, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("reading what is ignored: %w", err)
	}
	at := slices.IndexFunc(things, func(thing string) bool { return idOf(thing) == id })
	if at < 0 {
		return ErrNotFound
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM source_clues WHERE kind = 'ignored' AND thing = $1`, things[at]); err != nil {
		return fmt.Errorf("offering an ignored source again: %w", err)
	}
	return nil
}
