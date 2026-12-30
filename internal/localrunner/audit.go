package localrunner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Querier is what reading the audit files' records needs: a pool or a single connection.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// AuditFiles returns what the database knows of every audit file the local runners wrote, in the order they were started.
func AuditFiles(ctx context.Context, db Querier) ([]pluginserve.AuditFile, error) {
	rows, err := db.Query(ctx, `SELECT file, replica_id, prev_file, prev_head, head, lines FROM local_runner_audit ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing audit files: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[pluginserve.AuditFile])
}

// newAuditFile records a new file that follows from the last one anybody wrote anything to.
func (r *Runner) newAuditFile(ctx context.Context, name string) (prevFile, prevHead string, err error) {
	err = r.opts.DB.QueryRow(ctx, `SELECT file, head FROM local_runner_audit WHERE head <> '' ORDER BY id DESC LIMIT 1`).Scan(&prevFile, &prevHead)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", "", fmt.Errorf("finding the last audit file: %w", err)
	}
	if _, err := r.opts.DB.Exec(ctx, `INSERT INTO local_runner_audit (file, replica_id, prev_file, prev_head) VALUES ($1, $2, $3, $4)`, name, r.opts.Replica, prevFile, prevHead); err != nil {
		return "", "", fmt.Errorf("recording the audit file: %w", err)
	}
	return prevFile, prevHead, nil
}

// saveAuditHead records a file's last hash. It only moves forward, so a report that arrives late changes nothing, and never on a file found harmed, whose record is the evidence.
func (r *Runner) saveAuditHead(ctx context.Context, name, head string, lines int64) error {
	_, err := r.opts.DB.Exec(ctx, `UPDATE local_runner_audit SET head = $2, lines = $3, updated_at = NOW() WHERE file = $1 AND lines < $3 AND fault = ''`, name, head, lines)
	return err
}

// auditFaults lists the files found harmed.
func auditFaults(ctx context.Context, db Querier) ([]AuditFault, error) {
	rows, err := db.Query(ctx, `SELECT file, fault, faulted_at FROM local_runner_audit WHERE fault <> '' ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing harmed audit files: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[AuditFault])
}

// clockSlack is allowed between the clocks of the servers that record approvals and files. After a file is found harmed, an approval given within that time has to be given again.
const clockSlack = 10 * time.Second

// auditRecord is a row of local_runner_audit that matters to the next start.
type auditRecord struct {
	pluginserve.AuditFile
	fault string
	// faultedAt without a fault is when another server first found that it could not read the file.
	faultedAt *time.Time
	updatedAt time.Time
	// recent is set for the file this replica is writing, for the last one anyone wrote to and for one that the database says was written to within missedWindow.
	recent bool
}

// nextAudit decides the file the next child writes. It is the one the last child wrote while this replica has had the lock, as long as it is exactly what the database recorded or goes on from there, and otherwise a new file that names the last one.
//
// The database is what counts. An earlier file that does not match its record is marked as harmed and kept, with its record, as evidence: nothing is written to either again. It can no longer show which approvals were used, so every approval given before that was found is refused. So is one given before a file that another machine wrote was first found to be out of reach here.
//
// Every file that is still here is read back, except those oldAudit names, however long it takes: only the database has a time limit.
func (r *Runner) nextAudit(ctx context.Context) (*auditFrame, error) {
	firstCtx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	if err := r.saves.flush(firstCtx); err != nil {
		return nil, fmt.Errorf("recording the audit log: %w", err)
	}
	records, err := r.auditRecords(firstCtx)
	if err != nil {
		return nil, err
	}
	old, err := r.oldAudit()
	if err != nil {
		return nil, err
	}
	a := &auditFrame{}
	refuseBefore := func(t time.Time) {
		if t = t.Add(clockSlack); t.After(a.ApprovedAfter) {
			a.ApprovedAfter = t
		}
	}
	current := r.auditFile
	r.auditFile, r.auditLines = "", 0
	listed, checks := map[string]bool{}, map[string]auditCheck{}
	for _, rec := range records {
		listed[rec.File] = true
		if rec.fault != "" || rec.File != current && rec.Head != "" && old[rec.File] == rec.Head {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		path := filepath.Join(r.auditDir(), rec.File)
		c := auditCheck{}
		if c.lines, c.head, c.err = pluginserve.CheckAuditFile(path, rec.AuditFile); c.err == nil {
			c.err = checkOwn(path)
		}
		checks[rec.File] = c
	}
	if err := r.unlistedAudit(ctx, listed, old, a, refuseBefore); err != nil {
		return nil, err
	}

	ctx, cancel = context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	for _, rec := range records {
		if rec.fault != "" {
			refuseBefore(*rec.faultedAt)
			continue
		}
		c, checked := checks[rec.File]
		if !checked {
			continue
		}
		lines, head, err := c.lines, c.head, c.err
		switch {
		case errors.Is(err, fs.ErrNotExist) && rec.Head == "":
			// The child it was for ended before it wrote anything.
			if rec.File == current {
				r.auditFile, a.PrevFile, a.PrevHead = rec.File, rec.PrevFile, rec.PrevHead
			}
		case errors.Is(err, fs.ErrNotExist) && rec.Replica != r.opts.Replica:
			missed, err := r.markMissed(ctx, rec.File)
			if err != nil {
				return nil, err
			}
			refuseBefore(missed)
		case errors.Is(err, fs.ErrNotExist) && !rec.recent:
			refuseBefore(rec.updatedAt)
		case err != nil:
			if errors.Is(err, fs.ErrNotExist) {
				err = fmt.Errorf("it is gone, and %d lines were recorded", rec.Lines)
			}
			if err := r.markHarmed(ctx, rec.File, err.Error()); err != nil {
				return nil, err
			}
			refuseBefore(time.Now())
		default:
			if lines > rec.Lines {
				if err := r.saveAuditHead(ctx, rec.File, head, lines); err != nil {
					return nil, fmt.Errorf("recording the audit log: %w", err)
				}
			}
			// A long file is not written to again, so that it grows old and is no longer read at every start.
			if rec.File == current && lines < maxAuditLines {
				r.auditFile, r.auditLines, a.PrevFile, a.PrevHead = rec.File, lines, rec.PrevFile, rec.PrevHead
			} else {
				a.SpentIn = append(a.SpentIn, filepath.Join(r.auditDir(), rec.File))
			}
		}
	}

	if r.auditFile == "" {
		name := fmt.Sprintf("local-runner-%s-%s.jsonl", fileSafe.ReplaceAllString(r.opts.Replica, "_"), time.Now().UTC().Format("20060102T150405.000"))
		if a.PrevFile, a.PrevHead, err = r.newAuditFile(ctx, name); err != nil {
			return nil, err
		}
		r.auditFile = name
	}
	a.Path = filepath.Join(r.auditDir(), r.auditFile)
	return a, nil
}

// auditRecords reads the record of every audit file, in the order they were started.
func (r *Runner) auditRecords(ctx context.Context) ([]auditRecord, error) {
	rows, err := r.opts.DB.Query(ctx, `
		SELECT file, replica_id, prev_file, prev_head, head, lines, fault, faulted_at, updated_at,
		       file = $2 OR updated_at > NOW() - make_interval(secs => $1) OR COALESCE(id = (SELECT max(id) FROM local_runner_audit WHERE head <> ''), false)
		FROM local_runner_audit ORDER BY id`, missedWindow.Seconds(), r.auditFile)
	if err != nil {
		return nil, fmt.Errorf("reading the audit files' records: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (rec auditRecord, err error) {
		err = row.Scan(&rec.File, &rec.Replica, &rec.PrevFile, &rec.PrevHead, &rec.Head, &rec.Lines, &rec.fault, &rec.faultedAt, &rec.updatedAt, &rec.recent)
		return rec, err
	})
}

// markHarmed records what was found, once.
func (r *Runner) markHarmed(ctx context.Context, file, fault string) error {
	log.Error().Str("file", filepath.Join(r.auditDir(), file)).Str("fault", fault).Msg("A local runner's audit file does not match what was recorded of it; keeping it as evidence, starting a new one and refusing approvals given before now")
	if _, err := r.opts.DB.Exec(ctx, `UPDATE local_runner_audit SET fault = $2, faulted_at = NOW() WHERE file = $1 AND fault = ''`, file, fault); err != nil {
		return fmt.Errorf("recording a harmed audit file: %w", err)
	}
	return r.readFaults(ctx)
}

// readFaults has State tell what is on record as harmed now.
func (r *Runner) readFaults(ctx context.Context) error {
	faults, err := auditFaults(ctx, r.opts.DB)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.faults = faults
	r.mu.Unlock()
	return nil
}

// markMissed returns the time before which approvals are refused for another machine's file that is out of reach. When that was first found is noted once, so that later starts do not refuse what was approved since. The latest of the clocks at hand counts.
func (r *Runner) markMissed(ctx context.Context, file string) (before time.Time, err error) {
	err = r.opts.DB.QueryRow(ctx, `
		UPDATE local_runner_audit SET faulted_at = COALESCE(faulted_at, GREATEST($2::timestamptz, NOW()))
		WHERE file = $1 AND fault = '' RETURNING GREATEST(faulted_at, updated_at)`, file, time.Now()).Scan(&before)
	if err != nil {
		return time.Time{}, fmt.Errorf("recording an audit file that is out of reach: %w", err)
	}
	return before, nil
}

// unlistedAudit takes in files here that the database does not know, as after it was restored from a backup. A sound one still shows which approvals were used, and one that is not refuses what came before.
func (r *Runner) unlistedAudit(ctx context.Context, listed map[string]bool, old map[string]string, a *auditFrame, refuseBefore func(time.Time)) error {
	entries, err := os.ReadDir(r.auditDir())
	if err != nil {
		return fmt.Errorf("listing audit files: %w", err)
	}
	for _, e := range entries {
		if ok, _ := filepath.Match(pluginserve.LocalAuditPattern, e.Name()); !ok || listed[e.Name()] || old[e.Name()] != "" {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		path := filepath.Join(r.auditDir(), e.Name())
		if _, _, err := pluginserve.CheckAuditFile(path, pluginserve.AuditFile{}); err != nil || checkOwn(path) != nil {
			log.Warn().Str("file", path).Msg("An audit file the database does not list cannot be read; refusing approvals given before now")
			refuseBefore(time.Now())
			continue
		}
		a.SpentIn = append(a.SpentIn, path)
	}
	return nil
}

// auditCheck is what CheckAuditFile and checkOwn said of a file.
type auditCheck struct {
	lines int64
	head  string
	err   error
}

// oldAudit returns the files here that are not read back, each with the hash of its last line: those whose last line is more than auditKeptFor older than the newest last line of any file here. No approval lives nearly that long. A line dated later than now does not count as the newest.
func (r *Runner) oldAudit() (map[string]string, error) {
	entries, err := os.ReadDir(r.auditDir())
	if err != nil {
		return nil, fmt.Errorf("listing audit files: %w", err)
	}
	var newest time.Time
	now := time.Now()
	times, old := map[string]time.Time{}, map[string]string{}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(r.auditDir(), name)
		if ok, _ := filepath.Match(pluginserve.LocalAuditPattern, name); !ok || checkOwn(path) != nil {
			continue
		}
		at, hash, err := pluginserve.LastAuditLine(path)
		if err != nil || hash == "" {
			// Reading the whole file says what is wrong with it.
			continue
		}
		times[name], old[name] = at, hash
		if at.After(newest) && !at.After(now) {
			newest = at
		}
	}
	for name, at := range times {
		if newest.Sub(at) <= auditKeptFor {
			delete(old, name)
		}
	}
	return old, nil
}

// checkOwn fails when a file is a link, or when someone other than this user and root could have written it.
func checkOwn(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is a link or not a file; put the file itself there", path)
	}
	return plugin.CheckOwnership(path)
}
