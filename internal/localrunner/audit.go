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
	fault     string
	faultedAt *time.Time
	updatedAt time.Time
}

// nextAudit decides the file the next child writes. It is the one the last child wrote while this replica has had the lock, as long as it is exactly what the database recorded or goes on from there, and otherwise a new file that names the last one.
//
// The database is what counts. An earlier file that does not match its record is marked as harmed and kept, with its record, as evidence: nothing is written to either again. It can no longer show which approvals were used, so every approval given before that was found is refused. So is one given before the last line of a file that another machine wrote and this one cannot read.
func (r *Runner) nextAudit(ctx context.Context) (*auditFrame, error) {
	if err := r.saves.flush(ctx); err != nil {
		return nil, fmt.Errorf("recording the audit log: %w", err)
	}
	records, err := r.recentAudit(ctx)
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
	listed := map[string]bool{}
	for _, rec := range records {
		listed[rec.File] = true
		if rec.fault != "" {
			refuseBefore(*rec.faultedAt)
			continue
		}
		path := filepath.Join(r.auditDir(), rec.File)
		lines, head, err := pluginserve.CheckAuditFile(path, rec.AuditFile)
		if err == nil {
			err = checkOwn(path)
		}
		switch {
		case errors.Is(err, fs.ErrNotExist) && rec.Head == "":
			// The child it was for ended before it wrote anything.
			if rec.File == current {
				r.auditFile, a.PrevFile, a.PrevHead = rec.File, rec.PrevFile, rec.PrevHead
			}
		case errors.Is(err, fs.ErrNotExist) && rec.Replica != r.opts.Replica:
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
			if rec.File == current {
				r.auditFile, r.auditLines, a.PrevFile, a.PrevHead = rec.File, lines, rec.PrevFile, rec.PrevHead
			} else {
				a.SpentIn = append(a.SpentIn, path)
			}
		}
	}
	if err := r.unlistedAudit(ctx, listed, a, refuseBefore); err != nil {
		return nil, err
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

// recentAudit reads the records of the files that may hold an approval still in force, of the last file anyone wrote to and of the one this replica is writing.
func (r *Runner) recentAudit(ctx context.Context) ([]auditRecord, error) {
	rows, err := r.opts.DB.Query(ctx, `
		SELECT file, replica_id, prev_file, prev_head, head, lines, fault, faulted_at, updated_at FROM local_runner_audit
		WHERE file = $1 OR GREATEST(updated_at, faulted_at) > NOW() - make_interval(secs => $2)
		   OR id = (SELECT max(id) FROM local_runner_audit WHERE head <> '')
		ORDER BY id`, r.auditFile, spentWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("reading the audit files' records: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (rec auditRecord, err error) {
		err = row.Scan(&rec.File, &rec.Replica, &rec.PrevFile, &rec.PrevHead, &rec.Head, &rec.Lines, &rec.fault, &rec.faultedAt, &rec.updatedAt)
		return rec, err
	})
}

// markHarmed records what was found, once.
func (r *Runner) markHarmed(ctx context.Context, file, fault string) error {
	log.Error().Str("file", filepath.Join(r.auditDir(), file)).Str("fault", fault).Msg("A local runner's audit file does not match what was recorded of it; keeping it as evidence, starting a new one and refusing approvals given before now")
	if _, err := r.opts.DB.Exec(ctx, `UPDATE local_runner_audit SET fault = $2, faulted_at = NOW() WHERE file = $1 AND fault = ''`, file, fault); err != nil {
		return fmt.Errorf("recording a harmed audit file: %w", err)
	}
	return nil
}

// unlistedAudit takes in recent files here that the database does not know, as after it was restored from a backup. A sound one still shows which approvals were used, and one that is not refuses what came before.
func (r *Runner) unlistedAudit(ctx context.Context, listed map[string]bool, a *auditFrame, refuseBefore func(time.Time)) error {
	entries, err := os.ReadDir(r.auditDir())
	if err != nil {
		return fmt.Errorf("listing audit files: %w", err)
	}
	for _, e := range entries {
		if ok, _ := filepath.Match(pluginserve.LocalAuditPattern, e.Name()); !ok || listed[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) > spentWindow {
			continue
		}
		var known bool
		if err := r.opts.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM local_runner_audit WHERE file = $1)`, e.Name()).Scan(&known); err != nil {
			return fmt.Errorf("looking up an audit file: %w", err)
		}
		if known {
			// Its last recorded line is too old for any approval in it to be in force.
			continue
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
