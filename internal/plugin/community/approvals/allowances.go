package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// Allowance is one private endpoint, Unix socket or local path a pipeline's owner allowed a community plugin to use, and who allowed it when.
type Allowance struct {
	Value       string    `json:"value"`
	ConfirmedBy string    `json:"confirmed_by"`
	ConfirmedAt time.Time `json:"confirmed_at"`
} // @name CommunityPluginAllowance

// Allowances are everything one pipeline's owner allowed one community plugin: the private, local and loopback endpoints and Unix sockets it may connect to, the local paths it may open, and limits that replace the operator's for this pipeline.
type Allowances struct {
	Pipeline string      `json:"pipeline"`
	PluginID string      `json:"plugin_id"`
	Hosts    []Allowance `json:"hosts"`
	Paths    []Allowance `json:"paths"`
	// MemoryBytes and Processes replace the plugin's limits for this pipeline when not zero, never above the operator's ceilings.
	MemoryBytes uint64    `json:"memory_bytes,omitempty"`
	Processes   uint64    `json:"processes,omitempty"`
	UpdatedBy   string    `json:"updated_by,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
} // @name CommunityPluginAllowances

// Run returns a sandbox run for one run of the pipeline, carrying these allowances.
func (a Allowances) Run() *sandbox.Run {
	run := sandbox.NewRun(a.Pipeline)
	for _, h := range a.Hosts {
		// An allowance saved before runtime sockets were refused counts for nothing.
		if socket, ok := strings.CutPrefix(h.Value, "unix:"); ok && RuntimeSocket(socket) {
			continue
		}
		run.AllowedPrivateHosts = append(run.AllowedPrivateHosts, h.Value)
	}
	for _, p := range a.Paths {
		run.AllowedPaths = append(run.AllowedPaths, p.Value)
	}
	run.MemoryBytes, run.Processes = a.MemoryBytes, a.Processes
	return run
}

// NormaliseHost checks and writes one endpoint allowance the way the broker compares it: host:port with the host in lower case and an IPv6 address in brackets, or unix: and an absolute socket path.
func NormaliseHost(value string) (string, error) {
	value = strings.TrimSpace(value)
	if socket, ok := strings.CutPrefix(value, "unix:"); ok {
		socket = strings.TrimPrefix(socket, "//")
		if !filepath.IsAbs(socket) || strings.ContainsRune(socket, 0) {
			return "", fmt.Errorf("%q is not a Unix socket; write it as unix:/path/to/socket", value)
		}
		socket = filepath.Clean(socket)
		if RuntimeSocket(socket) {
			return "", fmt.Errorf("%q is a container runtime's or the system's own socket, or a directory holding them, which no plugin may be allowed; allow the data source's own socket instead", value)
		}
		return "unix:" + socket, nil
	}
	host, portText, err := net.SplitHostPort(value)
	port, portErr := strconv.Atoi(portText)
	if err != nil || portErr != nil || port < 1 || port > 65535 || host == "" || strings.ContainsAny(host, "/@?# ") {
		return "", fmt.Errorf("%q is not an endpoint; write it as host:port, such as localhost:5432", value)
	}
	return net.JoinHostPort(strings.ToLower(strings.TrimSuffix(host, ".")), strconv.Itoa(port)), nil
}

// NormalisePath checks one path allowance: an absolute path, cleaned.
func NormalisePath(value string) (string, error) {
	value = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "file://"))
	if !filepath.IsAbs(value) || strings.ContainsRune(value, 0) {
		return "", fmt.Errorf("%q is not an absolute path; write the full path, such as /data/shop.duckdb", value)
	}
	return filepath.Clean(value), nil
}

// Allowances reads what pipeline's owner allowed plugin id.
func (m *Manager) Allowances(ctx context.Context, pipeline, id string) (Allowances, error) {
	a := Allowances{Pipeline: pipeline, PluginID: id, Hosts: []Allowance{}, Paths: []Allowance{}}
	var hosts, paths []byte
	err := m.store.db.QueryRow(ctx, `SELECT hosts, paths, memory_bytes, processes, updated_by, updated_at FROM community_plugin_allowances WHERE pipeline_name = $1 AND plugin_id = $2`, pipeline, id).
		Scan(&hosts, &paths, &a.MemoryBytes, &a.Processes, &a.UpdatedBy, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, nil
	}
	if err != nil {
		return a, fmt.Errorf("reading the allowances of pipeline %s: %w", pipeline, err)
	}
	if err := json.Unmarshal(hosts, &a.Hosts); err != nil {
		return a, err
	}
	if err := json.Unmarshal(paths, &a.Paths); err != nil {
		return a, err
	}
	return a, nil
}

// AllowanceChange is what to add to or take from a pipeline's allowances.
type AllowanceChange struct {
	Hosts []string `json:"hosts,omitempty"`
	Paths []string `json:"paths,omitempty"`
	// MemoryBytes and Processes, when set, replace the pipeline's limits; zero in a pointer clears one.
	MemoryBytes *uint64 `json:"memory_bytes,omitempty"`
	Processes   *uint64 `json:"processes,omitempty"`
} // @name CommunityPluginAllowanceChange

// normalise checks every value in the change.
func (c AllowanceChange) normalise() (AllowanceChange, error) {
	out := AllowanceChange{MemoryBytes: c.MemoryBytes, Processes: c.Processes}
	for _, h := range c.Hosts {
		n, err := NormaliseHost(h)
		if err != nil {
			return out, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		out.Hosts = append(out.Hosts, n)
	}
	for _, p := range c.Paths {
		n, err := NormalisePath(p)
		if err != nil {
			return out, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		out.Paths = append(out.Paths, n)
	}
	return out, nil
}

// ErrInvalid is returned, wrapped, for a request that is not well formed.
var ErrInvalid = errors.New("invalid request")

// Confirm adds allowances to what pipeline's owner allowed plugin id, recording actor as the one who allowed each new one.
func (m *Manager) Confirm(ctx context.Context, pipeline, id string, change AllowanceChange, actor string) (Allowances, error) {
	return m.changeAllowances(ctx, pipeline, id, change, actor, true)
}

// Revoke takes allowances away.
func (m *Manager) Revoke(ctx context.Context, pipeline, id string, change AllowanceChange, actor string) (Allowances, error) {
	return m.changeAllowances(ctx, pipeline, id, change, actor, false)
}

func (m *Manager) changeAllowances(ctx context.Context, pipeline, id string, change AllowanceChange, actor string, add bool) (Allowances, error) {
	if strings.TrimSpace(pipeline) == "" {
		return Allowances{}, fmt.Errorf("%w: a pipeline name is required", ErrInvalid)
	}
	if !plugin.IsCommunityID(id) || plugin.ValidateID(id) != nil {
		return Allowances{}, fmt.Errorf("%w: %q is not a community plugin ID", ErrInvalid, id)
	}
	change, err := change.normalise()
	if err != nil {
		return Allowances{}, err
	}
	if add && !m.cfg.Settings.AllowPrivateHosts && len(change.Hosts) > 0 {
		return Allowances{}, fmt.Errorf("%w: the operator of this Marmot lets no community plugin reach private, local or loopback endpoints (plugins.community.allow_private_hosts), so there is nothing to allow", ErrInvalid)
	}
	var out Allowances
	err = pgx.BeginFunc(ctx, m.store.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO community_plugin_allowances (pipeline_name, plugin_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, pipeline, id); err != nil {
			return err
		}
		var hostsJSON, pathsJSON []byte
		a := Allowances{Pipeline: pipeline, PluginID: id}
		if err := tx.QueryRow(ctx, `SELECT hosts, paths, memory_bytes, processes FROM community_plugin_allowances WHERE pipeline_name = $1 AND plugin_id = $2 FOR UPDATE`, pipeline, id).Scan(&hostsJSON, &pathsJSON, &a.MemoryBytes, &a.Processes); err != nil {
			return err
		}
		if err := json.Unmarshal(hostsJSON, &a.Hosts); err != nil {
			return err
		}
		if err := json.Unmarshal(pathsJSON, &a.Paths); err != nil {
			return err
		}
		now := time.Now().UTC()
		apply := func(list []Allowance, values []string) []Allowance {
			for _, v := range values {
				i := slices.IndexFunc(list, func(x Allowance) bool { return x.Value == v })
				switch {
				case add && i < 0:
					list = append(list, Allowance{Value: v, ConfirmedBy: actor, ConfirmedAt: now})
				case !add && i >= 0:
					list = slices.Delete(list, i, i+1)
				}
			}
			return list
		}
		a.Hosts = apply(a.Hosts, change.Hosts)
		a.Paths = apply(a.Paths, change.Paths)
		if change.MemoryBytes != nil {
			a.MemoryBytes = *change.MemoryBytes
		}
		if change.Processes != nil {
			a.Processes = *change.Processes
		}
		if a.Hosts == nil {
			a.Hosts = []Allowance{}
		}
		if a.Paths == nil {
			a.Paths = []Allowance{}
		}
		hostsJSON, _ = json.Marshal(a.Hosts)
		pathsJSON, _ = json.Marshal(a.Paths)
		if _, err := tx.Exec(ctx, `UPDATE community_plugin_allowances SET hosts = $3, paths = $4, memory_bytes = $5, processes = $6, updated_by = $7, updated_at = NOW() WHERE pipeline_name = $1 AND plugin_id = $2`, pipeline, id, hostsJSON, pathsJSON, a.MemoryBytes, a.Processes, actor); err != nil {
			return err
		}
		a.UpdatedBy, a.UpdatedAt = actor, now
		out = a
		return nil
	})
	if err != nil {
		return Allowances{}, fmt.Errorf("saving the allowances of pipeline %s: %w", pipeline, err)
	}
	return out, nil
}

// Forget drops every allowance of pipeline's that its config no longer names, so changing the host or path a pipeline points at needs a new confirmation, even if the setting is later changed back. named is everything the config names, whether or not it needs an allowance.
func (m *Manager) Forget(ctx context.Context, pipeline, id string, named []sandbox.Need) error {
	a, err := m.Allowances(ctx, pipeline, id)
	if err != nil {
		return err
	}
	var hosts, paths []string
	for _, h := range a.Hosts {
		if !slices.ContainsFunc(named, func(n sandbox.Need) bool { return n.Kind == sandbox.NeedHost && sameHost(n.Value, h.Value) }) {
			hosts = append(hosts, h.Value)
		}
	}
	for _, p := range a.Paths {
		if !slices.ContainsFunc(named, func(n sandbox.Need) bool { return n.Kind == sandbox.NeedPath && n.Value == p.Value }) {
			paths = append(paths, p.Value)
		}
	}
	if len(hosts) == 0 && len(paths) == 0 {
		return nil
	}
	_, err = m.changeAllowances(ctx, pipeline, id, AllowanceChange{Hosts: hosts, Paths: paths}, a.UpdatedBy, false)
	return err
}

// Within keeps only the allowances the config still names, which is what a runner with no database, such as marmot ingest, runs with; the server drops the rest at the pipeline's next scheduled run.
func (a Allowances) Within(named []sandbox.Need) Allowances {
	kept := a
	kept.Hosts, kept.Paths = []Allowance{}, []Allowance{}
	for _, h := range a.Hosts {
		if slices.ContainsFunc(named, func(n sandbox.Need) bool { return n.Kind == sandbox.NeedHost && sameHost(n.Value, h.Value) }) {
			kept.Hosts = append(kept.Hosts, h)
		}
	}
	for _, p := range a.Paths {
		if slices.ContainsFunc(named, func(n sandbox.Need) bool { return n.Kind == sandbox.NeedPath && n.Value == p.Value }) {
			kept.Paths = append(kept.Paths, p)
		}
	}
	return kept
}

func sameHost(a, b string) bool {
	na, errA := NormaliseHost(a)
	nb, errB := NormaliseHost(b)
	return errA == nil && errB == nil && na == nb
}

// Needs is what a pipeline's settings point a community plugin at that its owner has not allowed yet.
type Needs struct {
	Needs []sandbox.Need `json:"needs"`
	// PrivateHostsAllowed is false when the operator lets no pipeline reach a private endpoint (plugins.community.allow_private_hosts), so an endpoint need cannot be allowed.
	PrivateHostsAllowed bool `json:"private_hosts_allowed"`
} // @name CommunityPluginAllowanceNeeds

// Needs lists the private, local or loopback endpoints, Unix sockets and local paths config points approved plugin id at that pipeline's owner has not allowed, looking names up to tell a private endpoint from a public one. Allowances for values config no longer names do not count, as at the next run.
func (m *Manager) Needs(ctx context.Context, pipeline, id string, config map[string]any) (Needs, error) {
	rec, err := m.store.get(ctx, id)
	if err != nil {
		return Needs{}, err
	}
	if rec == nil || !rec.Enabled {
		return Needs{}, notApproved(id, rec)
	}
	a, err := m.Allowances(ctx, pipeline, id)
	if err != nil {
		return Needs{}, err
	}
	raw := pluginsdk.RawConfig(config)
	run := a.Within(sandbox.Named(rec.Permissions, raw)).Run()
	needs := sandbox.Unconfirmed(sandbox.Needs(ctx, rec.Permissions, raw, nil), run)
	if needs == nil {
		needs = []sandbox.Need{}
	}
	return Needs{Needs: needs, PrivateHostsAllowed: m.cfg.Settings.AllowPrivateHosts}, nil
}

// RunFor prepares one run of a pipeline of community plugin id with config: it drops allowances the config no longer names and returns a run that carries the rest, with the pipeline's limits.
func (m *Manager) RunFor(ctx context.Context, pipeline, id string, config map[string]any) (*sandbox.Run, error) {
	if err := m.usable(); err != nil {
		return nil, err
	}
	rec, err := m.store.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if rec == nil || !rec.Enabled {
		return nil, notApproved(id, rec)
	}
	if err := m.Forget(ctx, pipeline, id, sandbox.Named(rec.Permissions, pluginsdk.RawConfig(config))); err != nil {
		return nil, err
	}
	a, err := m.Allowances(ctx, pipeline, id)
	if err != nil {
		return nil, err
	}
	return a.Run(), nil
}
