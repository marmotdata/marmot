package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/sample"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/rs/zerolog/log"
)

// Payload is the anonymous telemetry payload sent to the ingest endpoint.
type Payload struct {
	InstallID       string           `json:"install_id"`
	Version         string           `json:"version"`
	GoVersion       string           `json:"go_version"`
	OS              string           `json:"os"`
	Arch            string           `json:"arch"`
	DeploymentMode  string           `json:"deployment_mode"`
	UptimeSeconds   int64            `json:"uptime_seconds"`
	Timestamp       time.Time        `json:"timestamp"`
	AssetCount      int              `json:"asset_count"`
	UserCount       int              `json:"user_count"`
	LineageEdges    int              `json:"lineage_edges"`
	ConnectorCounts map[string]int   `json:"connector_counts"`
	Lookups         lookups.Snapshot `json:"lookups,omitempty"`
	// CommunityPlugins are the community plugins this install runs that the public plugin registry lists, so the registry can show how widely each is used; any other community plugin is never named.
	CommunityPlugins []CommunityPlugin `json:"community_plugins,omitempty"`
}

// CommunityPlugin names one community plugin from the public registry's listing.
type CommunityPlugin struct {
	ID      string `json:"id"`
	Version string `json:"version,omitempty"`
}

// CollectorConfig holds configuration for the telemetry collector.
type CollectorConfig struct {
	Enabled  bool
	Endpoint string
	Interval time.Duration
	Version  string
	// CommunityPlugins returns the community plugins to report: only those the public registry lists. Nil reports none.
	CommunityPlugins func(ctx context.Context) []CommunityPlugin
}

// Collector gathers anonymous usage data and sends it periodically.
type Collector struct {
	db           *pgxpool.Pool
	config       CollectorConfig
	startedAt    time.Time
	lookupsStore lookups.Store
}

// NewCollector creates a new telemetry collector. lookupsStore is optional;
// when nil, the payload's Lookups field stays empty.
func NewCollector(db *pgxpool.Pool, cfg CollectorConfig, lookupsStore lookups.Store) *Collector {
	return &Collector{
		db:           db,
		config:       cfg,
		startedAt:    time.Now(),
		lookupsStore: lookupsStore,
	}
}

// Run starts the telemetry collection loop. Returns immediately if disabled.
func (c *Collector) Run(ctx context.Context) {
	if !c.config.Enabled {
		return
	}

	installID, err := c.getOrCreateInstallID(ctx)
	if err != nil {
		log.Trace().Err(err).Msg("telemetry: failed to get install ID")
		return
	}

	c.sendOnce(ctx, installID)

	ticker := time.NewTicker(c.config.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.sendOnce(ctx, installID)
		}
	}
}

// sendOnce builds a payload (including a snapshot of unreported lookups) and
// sends it. On a successful send, the included lookup deltas are marked as
// reported so subsequent sends carry only new counts.
func (c *Collector) sendOnce(ctx context.Context, installID string) {
	payload, lookupDeltas := c.buildPayload(ctx, installID)
	if err := c.send(ctx, payload); err != nil {
		log.Trace().Err(err).Msg("telemetry: failed to send payload")
		return
	}
	if c.lookupsStore != nil && len(lookupDeltas) > 0 {
		if err := c.lookupsStore.MarkReported(ctx, installID, lookupDeltas); err != nil {
			log.Warn().Err(err).Msg("telemetry: failed to mark lookup counters reported")
		}
	}
}

func (c *Collector) getOrCreateInstallID(ctx context.Context) (string, error) {
	return GetOrCreateInstallID(ctx, c.db)
}

// GetOrCreateInstallID returns the install ID, creating a row if none exists.
// Exposed so the lookups flusher can attribute deltas to the same install
// without needing a full Collector.
func GetOrCreateInstallID(ctx context.Context, db *pgxpool.Pool) (string, error) {
	var id string
	err := db.QueryRow(ctx, "SELECT id FROM telemetry_install LIMIT 1").Scan(&id)
	if err == nil {
		return id, nil
	}

	err = db.QueryRow(ctx,
		"INSERT INTO telemetry_install DEFAULT VALUES RETURNING id",
	).Scan(&id)
	if err != nil {
		err2 := db.QueryRow(ctx, "SELECT id FROM telemetry_install LIMIT 1").Scan(&id)
		if err2 != nil {
			return "", err2
		}
	}
	return id, nil
}

// The sample company says nothing about how Marmot is used, so its own things are not counted.
const (
	sampleAssets = "SELECT jsonb_array_elements_text(value -> 'assets') FROM instance_settings WHERE key = '" + sample.SettingKey + "'"
	sampleRuns   = "SELECT j.plugin_run_id FROM ingestion_job_runs j JOIN ingestion_schedules p ON p.id = j.schedule_id JOIN instance_settings s ON s.value ->> 'pipeline' = p.id::text AND s.value ->> 'host' = p.config ->> 'host' WHERE s.key = '" + sample.SettingKey + "' AND j.plugin_run_id IS NOT NULL"
	sampleMRNs   = "SELECT mrn FROM assets WHERE id IN (" + sampleAssets + ")"
)

// communityOther is the one name every community plugin's runs are counted under, since the name of a plugin someone published may say who uses it or what they run.
const communityOther = "community_other"

// otherConnector is the one name the runs of every other source are counted under: a plugin built locally or a source name a client sent may say who uses it or what they run.
const otherConnector = "other"

// builtinSources are the run sources Marmot itself writes that are not plugins.
var builtinSources = []string{"destroy"}

// reportedConnectors returns the source names reported by name: the core plugins this release ships and Marmot's own sources.
var reportedConnectors = sync.OnceValue(func() map[string]bool {
	names := make(map[string]bool)
	if core, err := install.CoreManifest(); err == nil {
		for name := range core.Plugins {
			names[name] = true
		}
	}
	for _, name := range builtinSources {
		names[name] = true
	}
	return names
})

// countConnector adds the runs of one source to the counts. Only a core plugin or one of Marmot's own sources is reported by name; a community plugin's ID holds a slash and is counted as community_other, and anything else as other.
func countConnector(counts map[string]int, name string, count int) {
	switch {
	case strings.Contains(name, "/"):
		name = communityOther
	case !reportedConnectors()[name]:
		name = otherConnector
	}
	counts[name] += count
}

func (c *Collector) buildPayload(ctx context.Context, installID string) (Payload, lookups.Snapshot) {
	p := Payload{
		InstallID:      installID,
		Version:        c.config.Version,
		GoVersion:      runtime.Version(),
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		DeploymentMode: detectDeploymentMode(),
		UptimeSeconds:  int64(time.Since(c.startedAt).Seconds()),
		Timestamp:      time.Now().UTC(),
	}

	_ = c.db.QueryRow(ctx, "SELECT COUNT(*) FROM assets WHERE id NOT IN ("+sampleAssets+")").Scan(&p.AssetCount)
	_ = c.db.QueryRow(ctx, "SELECT COUNT(*) FROM users").Scan(&p.UserCount)
	_ = c.db.QueryRow(ctx, "SELECT COUNT(*) FROM lineage_edges WHERE NOT (source_mrn IN ("+sampleMRNs+") AND target_mrn IN ("+sampleMRNs+"))").Scan(&p.LineageEdges)

	rows, err := c.db.Query(ctx, "SELECT source_name, COUNT(*) FROM runs WHERE id NOT IN ("+sampleRuns+") GROUP BY source_name")
	if err == nil {
		defer rows.Close()
		p.ConnectorCounts = make(map[string]int)
		for rows.Next() {
			var name string
			var count int
			if rows.Scan(&name, &count) == nil {
				countConnector(p.ConnectorCounts, name, count)
			}
		}
	}

	if c.config.CommunityPlugins != nil {
		p.CommunityPlugins = c.config.CommunityPlugins(ctx)
	}

	var lookupDeltas lookups.Snapshot
	if c.lookupsStore != nil {
		if snap, err := c.lookupsStore.UnreportedDeltas(ctx, installID); err != nil {
			log.Trace().Err(err).Msg("telemetry: failed to snapshot lookup deltas")
		} else {
			lookupDeltas = snap
			p.Lookups = snap
		}
	}

	return p, lookupDeltas
}

func (c *Collector) send(ctx context.Context, payload Payload) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}

func detectDeploymentMode() string {
	if _, err := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount/token"); err == nil {
		return "kubernetes"
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "docker"
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return "docker"
	}
	return "binary"
}
