package plugin

import (
	"fmt"
	"slices"
	"sync"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/crypto"
)

type Registry struct {
	mu      sync.RWMutex
	plugins map[string]*RegistryEntry
	sources map[string]Source
	// unsettled holds, for each plugin replaced while Marmot runs, the sensitive fields its versions since startup added, which stored configs may still hold in plaintext until Settle is called
	unsettled map[string][]string
	observers []*replaceObserver
	// refused holds why a plugin that is on disk was not registered, by ID.
	refused map[string]error
}

type replaceObserver struct {
	observe func(*RegistryEntry)
}

// RegistryEntry pairs a plugin's metadata with the runtime source that
// dispatches Validate/Discover calls to the plugin binary.
type RegistryEntry struct {
	Meta   pluginsdk.Meta
	Source Source
}

var globalRegistry = &Registry{
	plugins: make(map[string]*RegistryEntry),
	sources: make(map[string]Source),
}

// NewRegistry returns an empty registry, for tests that must not share the global one.
func NewRegistry() *Registry {
	return &Registry{plugins: make(map[string]*RegistryEntry), sources: make(map[string]Source)}
}

func GetRegistry() *Registry {
	return globalRegistry
}

// Register adds a plugin under its ID. The ID must be a plugin ID, and one with a namespace is registered only for a community source, the kind that runs confined: nothing else may take a community plugin's name, and no community plugin can take a core one's, which never holds a slash.
func (r *Registry) Register(meta pluginsdk.Meta, source Source) error {
	if err := ValidateID(meta.ID); err != nil {
		return err
	}
	if _, confined := source.(*CommunitySource); confined != IsCommunityID(meta.ID) {
		if confined {
			return fmt.Errorf("plugin %s runs sandboxed, so it is registered under a community ID, <owner>/<name>", meta.ID)
		}
		return fmt.Errorf("plugin %s has a community ID, which only a sandboxed plugin may be registered under", meta.ID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.plugins[meta.ID]; exists {
		return fmt.Errorf("plugin %s already registered", meta.ID)
	}

	r.plugins[meta.ID] = &RegistryEntry{
		Meta:   meta,
		Source: source,
	}
	r.sources[meta.ID] = source
	delete(r.refused, meta.ID)

	return nil
}

// Replace registers a plugin, swapping out whatever was registered under its ID. It is how a plugin moves to another version while Marmot runs: callers that already hold the old source finish on the old binary, and every later lookup gets the new one. A field the new version marks sensitive that the old one did not is read as plaintext where it is not yet ciphertext until Settle is called for the new entry, and every observer added with OnReplace is told about the new entry once it is in place.
func (r *Registry) Replace(meta pluginsdk.Meta, source Source) {
	entry, observers := r.put(meta, source)
	for _, o := range observers {
		o.observe(entry)
	}
}

// put is Replace before anyone is told.
func (r *Registry) put(meta pluginsdk.Meta, source Source) (*RegistryEntry, []*replaceObserver) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := &RegistryEntry{
		Meta:   meta,
		Source: source,
	}
	sensitive := extractSensitiveFieldsFromSpec(meta.ConfigSpec, "")
	var unsettled []string
	if old, ok := r.plugins[meta.ID]; ok {
		wasSensitive := extractSensitiveFieldsFromSpec(old.Meta.ConfigSpec, "")
		for _, path := range sensitive {
			if !slices.Contains(wasSensitive, path) || slices.Contains(r.unsettled[meta.ID], path) {
				unsettled = append(unsettled, path)
			}
		}
	}
	if r.unsettled == nil {
		r.unsettled = make(map[string][]string)
	}
	if len(unsettled) > 0 {
		r.unsettled[meta.ID] = unsettled
	} else {
		delete(r.unsettled, meta.ID)
	}
	r.plugins[meta.ID] = entry
	r.sources[meta.ID] = source
	delete(r.refused, meta.ID)
	return entry, slices.Clone(r.observers)
}

// RemoveCommunity takes a community plugin out of the registry, as when an administrator removes or disables it. Calls already holding its source finish; every later lookup fails. A core plugin is never removed this way.
func (r *Registry) RemoveCommunity(id string) {
	if !IsCommunityID(id) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.plugins, id)
	delete(r.sources, id)
	delete(r.unsettled, id)
}

// RemoveCore takes a core plugin out of the registry, as when an administrator removes it. Calls already holding its source finish; every later lookup fails. A community plugin is never removed this way.
func (r *Registry) RemoveCore(id string) {
	if IsCommunityID(id) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.refused, id)
	delete(r.plugins, id)
	delete(r.sources, id)
	delete(r.unsettled, id)
}

// OnReplace adds a function Replace calls with each entry it puts in place, after the swap, so stored configs can be brought in line with the new version, and returns a function that removes it again.
func (r *Registry) OnReplace(observe func(*RegistryEntry)) func() {
	o := &replaceObserver{observe: observe}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observers = append(r.observers, o)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.observers = slices.DeleteFunc(r.observers, func(x *replaceObserver) bool { return x == o })
	}
}

// Current reports whether entry is still what is registered under its plugin's ID.
func (r *Registry) Current(entry *RegistryEntry) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.plugins[entry.Meta.ID] == entry
}

// Settle records that every stored config of entry's plugin has its sensitive fields encrypted, so plaintext in them fails closed again; it does nothing once entry has itself been replaced, since the newer version may have added fields of its own.
func (r *Registry) Settle(entry *RegistryEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.plugins[entry.Meta.ID] == entry {
		delete(r.unsettled, entry.Meta.ID)
	}
}

// DecryptConfig decrypts the sensitive fields of a config for the plugin with this ID, passing through plaintext only in fields a version replaced while Marmot runs has just made sensitive.
func (r *Registry) DecryptConfig(id string, config map[string]interface{}, encryptor *crypto.Encryptor) error {
	r.mu.RLock()
	entry, exists := r.plugins[id]
	unsettled := slices.Clone(r.unsettled[id])
	r.mu.RUnlock()
	if !exists {
		return fmt.Errorf("getting plugin: plugin %s not found", id)
	}
	return decryptConfig(config, entry.Meta.ConfigSpec, encryptor, unsettled)
}

// Refused returns why a plugin that is on disk could not be registered, such as files others can write to, or nil when none was refused under that ID. The text holds whole paths: see FileNames.
func (r *Registry) Refused(id string) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.refused[id]
}

func (r *Registry) refuse(id string, why error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refused == nil {
		r.refused = map[string]error{}
	}
	r.refused[id] = why
}

func (r *Registry) Get(id string) (*RegistryEntry, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	entry, exists := r.plugins[id]
	if !exists {
		return nil, fmt.Errorf("plugin %s not found", id)
	}

	return entry, nil
}

func (r *Registry) GetSource(id string) (Source, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	source, exists := r.sources[id]
	if !exists {
		return nil, fmt.Errorf("plugin %s not found", id)
	}

	return source, nil
}

func (r *Registry) List() []pluginsdk.Meta {
	r.mu.RLock()
	defer r.mu.RUnlock()

	metas := make([]pluginsdk.Meta, 0, len(r.plugins))
	for _, entry := range r.plugins {
		metas = append(metas, entry.Meta)
	}

	return metas
}
