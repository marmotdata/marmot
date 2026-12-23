package actions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// Who approves: the people and teams a rule names or, when it names nobody, the pipeline's owner and the admins. Teams are resolved to their members when it matters, so joining or leaving one takes effect at once.

// maxApprovers bounds the people and teams one rule may name.
const maxApprovers = 20

// reservedUsernames are accounts no person signs in to.
var reservedUsernames = []string{"anonymous", "operator", "scheduler", "system"}

// Queryer is a pool or a transaction.
type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Member is a person who may approve on a pipeline, or could if their account were active.
type Member struct {
	ID       string
	Username string
	// Name is what the person is called, empty where an implementation does not say and then Username stands in.
	Name string
	// Admin may approve a destructive change alone when nobody else may approve it.
	Admin bool
	// Named is set for the people a rule names, themselves or through a team.
	Named bool
	// counts is set by electorate for the people a change waits on.
	counts bool
	// Active is false for a deactivated account, which never counts and is only recorded.
	Active    bool
	CreatedAt time.Time
	ChangedAt time.Time
}

func (m Member) account() Account {
	a := Account{ID: m.ID, Username: m.Username, CreatedAt: m.CreatedAt.UTC()}
	if !m.Active {
		at := m.ChangedAt.UTC()
		a.ChangedAt = &at
	}
	return a
}

// People answers who may approve what. The service does the counting: an implementation says who is there and never how many are needed.
type People interface {
	// Lock keeps everything Members reads from changing until tx ends, and first waits for changes already under way. The count that decides whether one approval is enough is taken in tx right after it, so an implementation that leaves out something Members reads lets that count be raced. ErrBusy asks the person to try again.
	Lock(ctx context.Context, tx pgx.Tx) error
	// Members lists everyone who may approve a change to the pipeline with an id: those who may anyway and those named, each once. It leaves out service accounts and anyone who cannot sign in, and marks deactivated accounts. It reads through q, which is the transaction Lock was called in when the answer decides something.
	Members(ctx context.Context, q Queryer, pipelineID string, named []ApproverRef) ([]Member, error)
	// Holds reports whether an account, a user or a service account by kind, is active and holds a permission now. A request's own principal is a copy that can be older than a change to its roles.
	Holds(ctx context.Context, q Queryer, kind, id, resource, action string) (bool, error)
	// SeesAll reports whether by sees every change, whoever asked for it.
	SeesAll(by auth.Principal) bool
	// Approvable returns one SQL condition, which the caller brackets, that matches the rows of task_action_proposals, as p, userID is one of the people for when nobody is named. Those that name someone are asked of Members. arg adds a value to the query and returns its placeholder. It decides what is listed and never what may be approved.
	Approvable(ctx context.Context, userID string, arg func(any) string) (string, error)
}

// RolePeople is People over the instance's own roles, teams and pipeline owners. Members with nobody named is who may approve for a pipeline anyway: its owner and the admins.
type RolePeople struct{}

func (RolePeople) SeesAll(by auth.Principal) bool { return by.IsAdmin() }

func (RolePeople) Holds(ctx context.Context, q Queryer, kind, id, resource, action string) (bool, error) {
	var from string
	switch kind {
	case string(auth.PrincipalTypeUser):
		from = `users a JOIN user_roles ar ON ar.user_id = a.id WHERE NOT EXISTS (SELECT 1 FROM user_invites ui WHERE ui.user_id = a.id)`
	case string(auth.PrincipalTypeServiceAccount):
		from = `service_accounts a JOIN service_account_roles ar ON ar.service_account_id = a.id WHERE a.deleted_at IS NULL`
	default:
		return false, nil
	}
	var ok bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM `+from+` AND a.id::text = $1 AND a.active AND EXISTS (SELECT 1 FROM roles r
			WHERE r.id = ar.role_id AND r.deleted_at IS NULL AND (r.name = $2 OR EXISTS (SELECT 1 FROM role_permissions rp JOIN permissions p ON p.id = rp.permission_id
				WHERE rp.role_id = r.id AND p.resource_type = $3 AND p.action = $4))))`, id, auth.AdminRoleName, resource, action).Scan(&ok); err != nil {
		return false, fmt.Errorf("reading an account's permissions: %w", err)
	}
	return ok, nil
}

// Approvable is what Members works out with nobody named, read from the change's side.
func (RolePeople) Approvable(_ context.Context, userID string, arg func(any) string) (string, error) {
	return fmt.Sprintf(`(EXISTS (SELECT 1 FROM ingestion_schedules sc WHERE sc.id = p.pipeline_id AND (sc.owner_user_id::text = %[1]s
				OR EXISTS (SELECT 1 FROM team_members tm WHERE tm.team_id = sc.owner_team_id AND tm.user_id::text = %[1]s)))
			OR EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id WHERE ur.user_id::text = %[1]s AND r.deleted_at IS NULL AND r.name = %[2]s))`, arg(userID), arg(auth.AdminRoleName)), nil
}

// Members lists the pipeline's owner, the admins and those named, who hold tool:approve. Service accounts are not users and invited people have no way to sign in yet, so neither is ever here. Deactivated ones are, marked, for the record only.
func (RolePeople) Members(ctx context.Context, q Queryer, pipelineID string, named []ApproverRef) ([]Member, error) {
	users, teams := splitRefs(named)
	rows, err := q.Query(ctx, `
		WITH src AS (SELECT owner_user_id, owner_team_id FROM ingestion_schedules WHERE id::text = $1)
		SELECT u.id::text, u.username, COALESCE(NULLIF(u.name, ''), u.username), f.admin, f.named, u.active, u.created_at, u.updated_at
		FROM users u CROSS JOIN LATERAL (SELECT
			EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
				WHERE ur.user_id = u.id AND r.deleted_at IS NULL AND r.name = $4) AS admin,
			EXISTS (SELECT 1 FROM src WHERE src.owner_user_id = u.id
				OR EXISTS (SELECT 1 FROM team_members tm WHERE tm.team_id = src.owner_team_id AND tm.user_id = u.id)) AS owner,
			(u.id::text = ANY($2) OR EXISTS (SELECT 1 FROM team_members tm WHERE tm.user_id = u.id AND tm.team_id::text = ANY($3))) AS named,
			EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id JOIN role_permissions rp ON rp.role_id = r.id JOIN permissions p ON p.id = rp.permission_id
				WHERE ur.user_id = u.id AND r.deleted_at IS NULL AND p.resource_type = 'tool' AND p.action = 'approve') AS approves) f
		WHERE (f.admin OR f.owner OR f.named) AND (f.admin OR f.approves) AND u.username <> ALL($5)
			AND NOT EXISTS (SELECT 1 FROM user_invites ui WHERE ui.user_id = u.id)
		ORDER BY u.username`, pipelineID, users, teams, auth.AdminRoleName, reservedUsernames)
	if err != nil {
		return nil, fmt.Errorf("reading who may approve: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Member, error) {
		var m Member
		err := r.Scan(&m.ID, &m.Username, &m.Name, &m.Admin, &m.Named, &m.Active, &m.CreatedAt, &m.ChangedAt)
		return m, err
	})
}

// Lock takes the tables Members reads. Without it someone being added or deactivated at the same moment could be missed by a count that decides whether one approval is enough.
func (RolePeople) Lock(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `LOCK TABLE users, user_roles, roles, role_permissions, permissions, team_members, user_invites, ingestion_schedules IN SHARE MODE`)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "40P01") {
		return ErrBusy
	}
	if err != nil {
		return fmt.Errorf("locking people's access: %w", err)
	}
	// Only this wait is cut short: the log's own lock is worth waiting for.
	_, err = tx.Exec(ctx, `SET LOCAL lock_timeout TO DEFAULT`)
	return err
}

// maxOthers bounds the people an ApproverRecord lists who may not approve.
const maxOthers = 50

// approverRecord sets who could approve p when it was first planned against everyone who may now, which all lists with deactivated accounts marked.
func approverRecord(ctx context.Context, q Queryer, p *Proposal, all []Member) (*ApproverRecord, error) {
	o, err := readOthers(ctx, q, activeIDs(all))
	if err != nil {
		return nil, err
	}
	return recordOf(p, all, o), nil
}

// approverRecord is approverRecord for one change of a list.
func (f *facts) approverRecord(ctx context.Context, p *Proposal, all []Member) (*ApproverRecord, error) {
	ids := activeIDs(all)
	key := strings.Join(ids, ",")
	o, ok := f.list.others[key]
	if !ok {
		var err error
		if o, err = readOthers(ctx, f.s.db, ids); err != nil {
			return nil, err
		}
		f.list.others[key] = o
	}
	return recordOf(p, all, o), nil
}

func activeIDs(all []Member) []string {
	ids := make([]string, 0, len(all))
	for _, m := range active(all) {
		ids = append(ids, m.ID)
	}
	return ids
}

func recordOf(p *Proposal, all []Member, o otherAccounts) *ApproverRecord {
	pool := active(all)
	rec := &ApproverRecord{WhenPlanned: append([]Account{}, p.planned...), Now: accounts(pool), Joined: []Account{}, Left: []Account{}, Deactivated: []Account{}, Others: append([]Account{}, o.list...), OtherCount: o.count}
	for _, a := range rec.Now {
		if !slices.ContainsFunc(p.planned, func(b Account) bool { return b.ID == a.ID }) {
			rec.Joined = append(rec.Joined, a)
		}
	}
	for _, a := range p.planned {
		if _, ok := find(pool, a.ID); !ok {
			rec.Left = append(rec.Left, a)
		}
	}
	for _, m := range all {
		if !m.Active {
			rec.Deactivated = append(rec.Deactivated, m.account())
		}
	}
	return rec
}

// otherAccounts are the newest of the people who may not approve, and how many there are.
type otherAccounts struct {
	list  []Account
	count int
}

func readOthers(ctx context.Context, q Queryer, approvers []string) (otherAccounts, error) {
	var out otherAccounts
	rows, err := q.Query(ctx, `
		SELECT u.id::text, u.username, u.created_at, COUNT(*) OVER () FROM users u WHERE u.active AND u.username <> ALL($1) AND NOT (u.id::text = ANY($2))
			AND NOT EXISTS (SELECT 1 FROM user_invites ui WHERE ui.user_id = u.id)
		ORDER BY u.created_at DESC, u.id LIMIT $3`, reservedUsernames, approvers, maxOthers)
	if err != nil {
		return out, fmt.Errorf("reading who may not approve: %w", err)
	}
	var a Account
	if _, err := pgx.ForEachRow(rows, []any{&a.ID, &a.Username, &a.CreatedAt, &out.count}, func() error {
		got := a
		got.CreatedAt = got.CreatedAt.UTC()
		out.list = append(out.list, got)
		return nil
	}); err != nil {
		return out, fmt.Errorf("reading who may not approve: %w", err)
	}
	return out, nil
}

func accounts(ms []Member) []Account {
	out := make([]Account, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.account())
	}
	return out
}

func splitRefs(refs []ApproverRef) (users, teams []string) {
	users, teams = []string{}, []string{}
	for _, a := range refs {
		switch a.Type {
		case ApproverUser:
			users = append(users, a.ID)
		case ApproverTeam:
			teams = append(teams, a.ID)
		}
	}
	return users, teams
}

func active(ms []Member) []Member {
	out := make([]Member, 0, len(ms))
	for _, m := range ms {
		if m.Active {
			out = append(out, m)
		}
	}
	return out
}

func find(ms []Member, userID string) (Member, bool) {
	i := slices.IndexFunc(ms, func(m Member) bool { return m.ID == userID })
	if i < 0 {
		return Member{}, false
	}
	return ms[i], true
}

func usernames(ms []Member) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Username)
	}
	return out
}

// checkApprovers checks the shape of a rule's approvers and drops repeats.
func checkApprovers(in []ApproverRef) ([]ApproverRef, error) {
	if len(in) > maxApprovers {
		return nil, fmt.Errorf("at most %d approvers can be named", maxApprovers)
	}
	out := make([]ApproverRef, 0, len(in))
	for _, a := range in {
		if a.Type != ApproverUser && a.Type != ApproverTeam {
			return nil, errors.New("an approver must be a user or a team")
		}
		id, err := uuid.Parse(a.ID)
		if err != nil {
			return nil, errors.New("an approver's id is not a user or team id")
		}
		if ref := (ApproverRef{Type: a.Type, ID: id.String()}); !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out, nil
}

// nameApprovers fills in the names of the people and teams each proposal waits on. One that is gone keeps its id.
func nameApprovers(ctx context.Context, q Queryer, ps []*Proposal) error {
	var all []ApproverRef
	for _, p := range ps {
		all = append(all, p.Approvers...)
	}
	if len(all) == 0 {
		return nil
	}
	users, teams := splitRefs(all)
	rows, err := q.Query(ctx, `
		SELECT 'user', id::text, COALESCE(NULLIF(name, ''), username) FROM users WHERE id::text = ANY($1) AND active
		UNION ALL SELECT 'team', id::text, name FROM teams WHERE id::text = ANY($2)`, users, teams)
	if err != nil {
		return fmt.Errorf("reading approvers: %w", err)
	}
	refs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ApproverRef, error) {
		var a ApproverRef
		err := r.Scan(&a.Type, &a.ID, &a.Name)
		return a, err
	})
	if err != nil {
		return fmt.Errorf("reading approvers: %w", err)
	}
	for _, p := range ps {
		for i, a := range p.Approvers {
			if j := slices.IndexFunc(refs, func(r ApproverRef) bool { return r.Type == a.Type && r.ID == a.ID }); j >= 0 {
				p.Approvers[i].Name = refs[j].Name
			}
		}
	}
	return nil
}

// userSubject is a user's audit subject, as auth.Principal writes it.
func userSubject(username string) string {
	return "user:" + strings.ReplaceAll(username, ":", "%3A")
}
