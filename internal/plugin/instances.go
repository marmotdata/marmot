package plugin

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
)

// InstanceStatus describes one long-running plugin instance for status
// endpoints and the admin UI.
type InstanceStatus struct {
	PluginID      string    `json:"plugin_id"`
	StartedAt     time.Time `json:"started_at"`
	LastUsedAt    time.Time `json:"last_used_at"`
	ActiveQueries int       `json:"active_queries"`
	Restarts      int       `json:"restarts"`
} // @name PluginInstanceStatus

// InstanceManager keeps query-capable plugin processes alive between data
// queries, unlike the discovery path which spawns a process per call. Instances are
// keyed by plugin id, started lazily, health-checked with a ping before
// reuse, restarted when dead and reaped after sitting idle; connection
// pooling per target config is the plugin's own concern.
type InstanceManager struct {
	mu        sync.Mutex
	instances map[string]*instance
	restarts  map[string]int
	// starting serialises the health check and start of each plugin's process, so a slow start blocks only queries to that plugin.
	starting map[string]*sync.Mutex
	// retired holds instances of a plugin version that has since been replaced, kept alive only until their in-flight queries finish.
	retired  map[*pluginsdk.PluginProcess]*instance
	idleTTL  time.Duration
	stop     chan struct{}
	stopOnce sync.Once
}

type instance struct {
	// pluginID is the plugin the instance runs, which is also its key except for a community plugin, kept per config.
	pluginID  string
	process   *pluginsdk.PluginProcess
	sha256    []byte
	startedAt time.Time
	lastUsed  time.Time
	active    int
	// cleanup, when set, undoes what starting a confined process set up, after the process is killed.
	cleanup func()
	// pins are the tool and trigger manifests a community plugin was approved with.
	pins *manifestPins
}

// manifestPins are the digests of the tool and trigger manifests an administrator approved for a community plugin.
type manifestPins struct {
	pluginID string
	tools    string
	triggers string
}

// kill stops the instance's process and undoes its setup.
func (inst *instance) kill() {
	inst.process.Kill()
	if inst.cleanup != nil {
		inst.cleanup()
	}
}

func NewInstanceManager(idleTTL time.Duration) *InstanceManager {
	m := &InstanceManager{
		instances: make(map[string]*instance),
		restarts:  make(map[string]int),
		starting:  make(map[string]*sync.Mutex),
		retired:   make(map[*pluginsdk.PluginProcess]*instance),
		idleTTL:   idleTTL,
		stop:      make(chan struct{}),
	}
	go m.reapLoop()
	return m
}

// Stop kills every instance and stops the reaper.
func (m *InstanceManager) Stop() {
	m.stopOnce.Do(func() { close(m.stop) })

	m.mu.Lock()
	defer m.mu.Unlock()
	for id, inst := range m.instances {
		inst.kill()
		delete(m.instances, id)
	}
	for process, inst := range m.retired {
		inst.kill()
		delete(m.retired, process)
	}
}

func (m *InstanceManager) reapLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-ticker.C:
			m.reapIdle()
		}
	}
}

func (m *InstanceManager) reapIdle() {
	defer fault.Caught(nil, "Stopping idle plugin processes failed")
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, inst := range m.instances {
		if inst.active == 0 && time.Since(inst.lastUsed) > m.idleTTL {
			log.Debug().Str("plugin", id).Msg("Reaping idle plugin instance")
			inst.kill()
			delete(m.instances, id)
		}
	}
}

// acquire returns a live process for the plugin, starting or restarting one
// as needed, and marks it busy until release is called. The slow parts, the
// ping and the process start, run outside the manager's lock.
// registeredSource returns the registered source of a plugin, which the unkeyed query calls run on.
func registeredSource(pluginID string) (Source, error) {
	entry, err := GetRegistry().Get(pluginID)
	if err != nil {
		return nil, err
	}
	return entry.Source, nil
}

// acquire returns a live instance of source, kept under key, and the key to release it with. Key is the plugin id for registered plugins, and whatever the caller chose for a source it resolved itself. use is what the instance is for: a community plugin's process is started only for a use it was approved for, confined, and kept per config, so the key it is released with differs from the one asked for.
func (m *InstanceManager) acquire(key string, source Source, config map[string]any, use pluginsdk.Capability) (*pluginsdk.PluginProcess, string, error) {
	instanceID := key
	var sum []byte
	var start func() (*pluginsdk.PluginProcess, func(), error)
	var pins *manifestPins
	switch src := source.(type) {
	case *CommunitySource:
		if err := src.allows(use); err != nil {
			return nil, "", err
		}
		key = src.instanceKey(key, config)
		sum = src.binary.SHA256
		start = func() (*pluginsdk.PluginProcess, func(), error) { return src.startInstance(config, use) }
		pins = &manifestPins{pluginID: src.meta.ID, tools: src.opts.ToolsDigest, triggers: src.opts.TriggersDigest}
	default:
		external, ok := source.(interface{ Binary() Binary })
		if !ok {
			return nil, "", fmt.Errorf("plugin %s is not an external plugin", key)
		}
		sum = external.Binary().SHA256
		start = func() (*pluginsdk.PluginProcess, func(), error) {
			process, err := external.Binary().open(context.Background(), instanceID)
			return process, nil, err
		}
	}
	process, err := m.acquireStarted(key, instanceID, sum, start, pins)
	return process, key, err
}

// acquireStarted is acquire once the source has been resolved to a checksum and a way to start it.
func (m *InstanceManager) acquireStarted(pluginID, displayID string, sum []byte, start func() (*pluginsdk.PluginProcess, func(), error), pins *manifestPins) (*pluginsdk.PluginProcess, error) {

	starting := m.startLock(pluginID)
	starting.Lock()
	defer starting.Unlock()

	if inst := m.busy(pluginID, sum); inst != nil {
		if !inst.process.Exited() && inst.process.Ping() == nil {
			m.mu.Lock()
			inst.lastUsed = time.Now()
			m.mu.Unlock()
			return inst.process, nil
		}
		log.Warn().Str("plugin", pluginID).Msg("Plugin instance died, restarting")
		m.died(pluginID, inst)
	}

	process, cleanup, err := start()
	if err != nil {
		return nil, fmt.Errorf("starting plugin instance %s: %w", displayID, err)
	}
	m.mu.Lock()
	m.instances[pluginID] = &instance{
		pluginID:  displayID,
		cleanup:   cleanup,
		pins:      pins,
		process:   process,
		sha256:    sum,
		startedAt: time.Now(),
		lastUsed:  time.Now(),
		active:    1,
	}
	m.mu.Unlock()
	log.Info().Str("plugin", pluginID).Msg("Started long-running plugin instance")
	return process, nil
}

// busy marks the running instance of a plugin as in use, before it is pinged, so that the reaper does not kill it in between. It returns nil when none runs at the version sum stands for.
func (m *InstanceManager) busy(pluginID string, sum []byte) *instance {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, ok := m.instances[pluginID]
	if !ok {
		return nil
	}
	if !bytes.Equal(inst.sha256, sum) {
		// The plugin moved to another version: new queries start the new binary and the old process goes once its last query finishes.
		log.Info().Str("plugin", pluginID).Msg("Plugin version changed, retiring instance")
		delete(m.instances, pluginID)
		m.retire(inst)
		return nil
	}
	inst.active++
	return inst
}

// died takes an instance that no longer answers out of use.
func (m *InstanceManager) died(pluginID string, inst *instance) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst.active--
	if m.instances[pluginID] == inst {
		delete(m.instances, pluginID)
		m.restarts[pluginID]++
	}
	// Another query may still be streaming from this process after a ping that merely timed out
	m.retire(inst)
}

// retire kills an instance once nobody uses it. The caller holds the lock.
func (m *InstanceManager) retire(inst *instance) {
	if inst.active > 0 {
		m.retired[inst.process] = inst
		return
	}
	inst.kill()
}

func (m *InstanceManager) startLock(pluginID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lock, ok := m.starting[pluginID]
	if !ok {
		lock = &sync.Mutex{}
		m.starting[pluginID] = lock
	}
	return lock
}

func (m *InstanceManager) release(pluginID string, process *pluginsdk.PluginProcess) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst, ok := m.instances[pluginID]; ok && inst.process == process && inst.active > 0 {
		inst.active--
		inst.lastUsed = time.Now()
		return
	}
	if inst, ok := m.retired[process]; ok {
		inst.active--
		if inst.active <= 0 {
			inst.kill()
			delete(m.retired, process)
		}
	}
}

// PlanQuery asks the plugin what a statement would touch.
func (m *InstanceManager) PlanQuery(ctx context.Context, pluginID string, config map[string]any, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	source, err := registeredSource(pluginID)
	if err != nil {
		return nil, err
	}
	return m.PlanQueryOn(ctx, pluginID, source, config, req)
}

// PlanQueryOn is PlanQuery against a source the caller resolved, such as one plugin version among several, keeping its instance under key.
func (m *InstanceManager) PlanQueryOn(ctx context.Context, key string, source Source, config map[string]any, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	config, err := settle(sourceMeta(source), config)
	if err != nil {
		return nil, err
	}
	process, key, err := m.acquire(key, source, config, pluginsdk.CapabilityQuery)
	if err != nil {
		return nil, err
	}
	defer m.release(key, process)
	return process.Source.PlanQuery(ctx, pluginsdk.RawConfig(config), req)
}

// ExecuteQuery runs a statement on the plugin's engine. The instance stays
// busy until the returned stream is closed, which keeps the reaper away
// while rows are still flowing.
func (m *InstanceManager) ExecuteQuery(ctx context.Context, pluginID string, config map[string]any, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	source, err := registeredSource(pluginID)
	if err != nil {
		return nil, err
	}
	return m.ExecuteQueryOn(ctx, pluginID, source, config, req)
}

// ExecuteQueryOn is ExecuteQuery against a source the caller resolved, keeping its instance under key.
func (m *InstanceManager) ExecuteQueryOn(ctx context.Context, key string, source Source, config map[string]any, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	config, err := settle(sourceMeta(source), config)
	if err != nil {
		return nil, err
	}
	process, key, err := m.acquire(key, source, config, pluginsdk.CapabilityQuery)
	if err != nil {
		return nil, err
	}

	streaming := false
	defer func() {
		if !streaming {
			m.release(key, process)
		}
	}()
	stream, err := process.Source.ExecuteQuery(ctx, pluginsdk.RawConfig(config), req)
	if err != nil {
		return nil, err
	}
	if src, ok := source.(*CommunitySource); ok {
		stream = src.limitQuery(stream)
	}
	streaming = true
	return &managedStream{
		QueryStream: stream,
		release:     func() { m.release(key, process) },
	}, nil
}

// Status reports every live instance.
func (m *InstanceManager) Status() []InstanceStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	statuses := make([]InstanceStatus, 0, len(m.instances))
	for id, inst := range m.instances {
		statuses = append(statuses, InstanceStatus{
			PluginID:      inst.pluginID,
			StartedAt:     inst.startedAt,
			LastUsedAt:    inst.lastUsed,
			ActiveQueries: inst.active,
			Restarts:      m.restarts[id],
		})
	}
	return statuses
}

// managedStream releases the instance's busy mark exactly once when the
// stream is closed.
type managedStream struct {
	pluginsdk.QueryStream
	release     func()
	releaseOnce sync.Once
}

func (s *managedStream) Close() error {
	defer s.releaseOnce.Do(s.release)
	return s.QueryStream.Close()
}

// pinsOf returns the approved manifest digests of the community plugin a live process runs, or nil for any other process.
func (m *InstanceManager) pinsOf(process *pluginsdk.PluginProcess) *manifestPins {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, inst := range m.instances {
		if inst.process == process {
			return inst.pins
		}
	}
	if inst, ok := m.retired[process]; ok {
		return inst.pins
	}
	return nil
}
