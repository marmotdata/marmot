package weaviate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the credentials may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Collections   []string `json:"collections,omitempty" label:"Collections" description:"Collections whose backups, shards and tenants tools may change. Empty allows none."`
	Aliases       []string `json:"aliases,omitempty" label:"Aliases" description:"Aliases that tools may point at another collection. Empty allows none."`
	BackupBackend string   `json:"backup_backend,omitempty" label:"Backup backend" description:"Backup module the backup tool writes to, such as filesystem, s3, gcs or azure. Needed only when the instance enables more than one."`
}

// namePattern is the shape of a collection, alias or property name in Weaviate, so a parameter that passes it can only ever be one path segment or one GraphQL name.
const namePattern = `[_A-Za-z][_0-9A-Za-z]*`

// tenantPattern is the shape of a tenant or shard name.
const tenantPattern = `[A-Za-z0-9_-]+`

var (
	nameRegexp    = regexp.MustCompile(`^` + namePattern + `$`)
	backendRegexp = regexp.MustCompile(`^[a-z0-9-]+$`)
)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, n := range c.Collections {
		if !nameRegexp.MatchString(n) {
			return fmt.Errorf("tools.collections: %q is not a collection name", n)
		}
	}
	for _, n := range c.Aliases {
		if !nameRegexp.MatchString(n) {
			return fmt.Errorf("tools.aliases: %q is not an alias name", n)
		}
	}
	if c.BackupBackend != "" && !backendRegexp.MatchString(c.BackupBackend) {
		return fmt.Errorf("tools.backup_backend: %q is not a backup backend such as filesystem or s3", c.BackupBackend)
	}
	return nil
}

func (c *ToolsConfig) allowsCollection(name string) bool {
	return slices.ContainsFunc(c.Collections, func(n string) bool { return strings.EqualFold(n, name) })
}

func (c *ToolsConfig) allowsAlias(name string) bool {
	return slices.ContainsFunc(c.Aliases, func(n string) bool { return strings.EqualFold(n, name) })
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindCollection pluginsdk.TargetKind = "weaviate/collection"
	kindShard      pluginsdk.TargetKind = "weaviate/shard"
	kindTenant     pluginsdk.TargetKind = "weaviate/tenant"
	kindAlias      pluginsdk.TargetKind = "weaviate/alias"
	kindNode       pluginsdk.TargetKind = "weaviate/node"
)

// Tool names.
const (
	toolCollectionStatus = "get_collection_status"
	toolCountObjects     = "count_objects"
	toolCreateBackup     = "create_backup"
	toolShardReadOnly    = "set_shard_readonly"
	toolShardReady       = "set_shard_ready"
	toolDeactivateTenant = "deactivate_tenant"
	toolActivateTenant   = "activate_tenant"
	toolSwitchAlias      = "switch_alias"
)

// Filter operators count_objects accepts.
var filterOperators = []string{"Equal", "NotEqual", "GreaterThan", "GreaterThanEqual", "LessThan", "LessThanEqual", "Like", "IsNull"}

const (
	// maxStatusShards bounds the shards a status read lists, since a multi-tenant collection has one per tenant.
	maxStatusShards = 500
	// backupWait is how long create_backup waits for the backup to finish before returning it as still running.
	backupWait = 30 * time.Second
)

var (
	// errStale is returned when the target changed after it was planned.
	errStale = errors.New("the target changed since the tool was planned; plan it again")
	// errOutOfScope is returned for a target the runner's tools config does not allow.
	errOutOfScope = errors.New("outside the tools scope")
	// errRefused is a tool that cannot run against the target as it is, such as activating a hot tenant.
	errRefused = errors.New("refused")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

var (
	collectionParam = pluginsdk.ToolParam{
		Name: "collection", Description: "Collection name, as the collection asset's collection_name metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 256, Pattern: namePattern,
	}
	shardParam = pluginsdk.ToolParam{
		Name: "shard", Description: "Shard name, as get_collection_status lists it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 64, Pattern: tenantPattern,
	}
	tenantParam = pluginsdk.ToolParam{
		Name: "tenant", Description: "Tenant name, as the collection's tenants metadata lists it", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 64, Pattern: tenantPattern,
	}
	aliasParam = pluginsdk.ToolParam{
		Name: "alias", Description: "Alias name", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 256, Pattern: namePattern,
	}
)

// ToolSpecs is the plugin's tool manifest. The reads return shard status and object counts. Each write changes one collection, shard, tenant or alias that the runner's tools config names, through one fixed Weaviate call: none creates, deletes or edits a collection or an object, and none restores a backup.
func ToolSpecs() []pluginsdk.ToolSpec {
	optionalTenant := tenantParam
	optionalTenant.Required = false
	optionalTenant.Description = "Tenant to count in. Required on a multi-tenant collection, refused on any other"
	return []pluginsdk.ToolSpec{
		{
			Name: toolCollectionStatus, Version: 1,
			Title:         "Read a collection's shard status",
			Description:   "Returns each shard of a collection with its status (READY or READONLY), the node holding it, its object count and its vector indexing status.",
			Targets:       []pluginsdk.TargetKind{kindCollection},
			Params:        []pluginsdk.ToolParam{collectionParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolCountObjects, Version: 1,
			Title:       "Count objects",
			Description: "Counts a collection's objects, optionally only those where one text, UUID, int, number, boolean or date property compares to a value read as that type. Other properties, such as cross-references, are refused, and IsNull needs the collection to index null values.",
			Targets:     []pluginsdk.TargetKind{kindCollection},
			Params: []pluginsdk.ToolParam{
				collectionParam,
				optionalTenant,
				{Name: "property", Description: "Property to filter on. Leave empty to count every object", Type: pluginsdk.ParamString, MaxLength: 256, Pattern: namePattern},
				{Name: "operator", Description: "How the property compares to the value. Required with a property", Type: pluginsdk.ParamEnum, Enum: filterOperators},
				{Name: "value", Description: "Value to compare with, written as text: a number for int and number properties, true or false for boolean ones and IsNull, an RFC 3339 time for dates. Like takes * and ? wildcards", Type: pluginsdk.ParamString, MaxLength: pluginsdk.MaxStringParamLength},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolCreateBackup, Version: 1,
			Title:       "Back up a collection",
			Description: "Starts a backup of one collection, named after it and the task run, to the instance's backup module and waits up to 30 seconds for it to finish. Refused when no backup module is enabled or another backup is running.",
			Targets:     []pluginsdk.TargetKind{kindCollection},
			Params:      []pluginsdk.ToolParam{collectionParam},
			// The collection is untouched; the backup only adds a copy in the backup store.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolShardReadOnly, Version: 1,
			Title:       "Mark a shard read-only",
			Description: "Marks a READY shard of a collection without multi-tenancy READONLY, so writes to it fail until it is marked ready. Undone by set_shard_ready.",
			Targets:     []pluginsdk.TargetKind{kindShard},
			Params:      []pluginsdk.ToolParam{collectionParam, shardParam},
			// Reversible, but writes to the shard fail meanwhile.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskCostly,
			Inverse:       toolShardReady,
		},
		{
			Name: toolShardReady, Version: 1,
			Title:         "Mark a shard ready",
			Description:   "Marks a READONLY shard of a collection without multi-tenancy READY, so it takes writes again, such as after Weaviate made it read-only when the disk filled. Undone by set_shard_readonly.",
			Targets:       []pluginsdk.TargetKind{kindShard},
			Params:        []pluginsdk.ToolParam{collectionParam, shardParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolShardReadOnly,
		},
		{
			Name: toolDeactivateTenant, Version: 1,
			Title:       "Deactivate a tenant",
			Description: "Sets a HOT tenant of a multi-tenant collection COLD, unloading it from memory; it cannot be read or written until activated. Undone by activate_tenant.",
			Targets:     []pluginsdk.TargetKind{kindTenant},
			Params:      []pluginsdk.ToolParam{collectionParam, tenantParam},
			// Reversible, but the tenant is unavailable meanwhile.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskCostly,
			Inverse:       toolActivateTenant,
		},
		{
			Name: toolActivateTenant, Version: 1,
			Title:         "Activate a tenant",
			Description:   "Sets a COLD tenant of a multi-tenant collection HOT, loading it so it can be read and written. Undone by deactivate_tenant.",
			Targets:       []pluginsdk.TargetKind{kindTenant},
			Params:        []pluginsdk.ToolParam{collectionParam, tenantParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeactivateTenant,
		},
		{
			Name: toolSwitchAlias, Version: 1,
			Title:       "Point an alias at another collection",
			Description: "Points an existing alias at another collection, so queries through the alias read that collection. Undone by switching it back.",
			Targets:     []pluginsdk.TargetKind{kindAlias},
			Params:      []pluginsdk.ToolParam{aliasParam, collectionParam},
			// Reversible, but every query through the alias moves at once.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskCostly,
			Inverse:       toolSwitchAlias,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// toolEngine plans and runs tools against one instance.
type toolEngine struct {
	c      *client
	config ToolsConfig
}

func (s *Source) toolEngine(ctx context.Context, rawConfig pluginsdk.RawConfig) (*toolEngine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	return &toolEngine{c: newConfigClient(ctx, config), config: config.Tools}, nil
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.toolEngine(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := e.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.toolEngine(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	var ae *apiError
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &ae):
		switch ae.Status {
		case http.StatusNotFound:
			return status.Error(codes.NotFound, err.Error())
		case http.StatusForbidden, http.StatusUnauthorized:
			return status.Error(codes.PermissionDenied, err.Error())
		case http.StatusUnprocessableEntity, http.StatusBadRequest, http.StatusConflict:
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return err
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw: Weaviate has no version on a shard, tenant or alias, so it is a digest of the fields the tool depends on.
func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

// collection reads a collection by name, giving its name as Weaviate spells it.
func (e *toolEngine) collection(ctx context.Context, name string) (*class, error) {
	cl, err := e.c.getClass(ctx, name)
	if err != nil {
		if isNotFound(err) {
			return nil, refuse("Weaviate has no collection %q", name)
		}
		return nil, fmt.Errorf("reading Weaviate collection %s: %w", name, err)
	}
	return cl, nil
}

// writableCollection reads a collection a write names and checks the tools config allows it.
func (e *toolEngine) writableCollection(ctx context.Context, name string) (*class, error) {
	if !e.config.allowsCollection(name) {
		return nil, fmt.Errorf("%w: collection %s is not in tools.collections", errOutOfScope, name)
	}
	cl, err := e.collection(ctx, name)
	if err != nil {
		return nil, err
	}
	if !e.config.allowsCollection(cl.Class) {
		return nil, fmt.Errorf("%w: collection %s is not in tools.collections", errOutOfScope, cl.Class)
	}
	return cl, nil
}

func (e *toolEngine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolCreateBackup:
		return e.planBackup(ctx, req)
	case toolShardReadOnly, toolShardReady:
		return e.planShard(ctx, req)
	case toolDeactivateTenant, toolActivateTenant:
		return e.planTenant(ctx, req)
	case toolSwitchAlias:
		return e.planAlias(ctx, req)
	case toolCollectionStatus, toolCountObjects:
		return nil, fmt.Errorf("%s only reads, so it has no plan", req.Tool)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (e *toolEngine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolCollectionStatus:
		return e.readStatus(ctx, req.StringParam("collection"))
	case toolCountObjects:
		return e.countObjects(ctx, req)
	}
	// A write: plan again against the target as it is now, and refuse if that is not the state the caller approved.
	p, err := e.plan(ctx, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// Weaviate has nowhere to record who made a change, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Weaviate tool")
	return p.apply(ctx)
}

// backupBackends lists the backup modules the instance enables, by backend name.
func backupBackends(m *metaResponse) []string {
	var out []string
	for mod := range m.Modules {
		if name, ok := strings.CutPrefix(mod, "backup-"); ok {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// backupID is the ID of the backup one task run takes of one collection, so a retried run finds its own backup rather than starting a second.
func backupID(origin, collection string) string {
	sum := sha256.Sum256([]byte(origin + "\x00" + collection))
	name := strings.ToLower(collection)
	if len(name) > 40 {
		name = name[:40]
	}
	return "marmot-" + name + "-" + hex.EncodeToString(sum[:6])
}

func backupRunning(b backupStatus) bool {
	switch b.Status {
	case "STARTED", "TRANSFERRING", "TRANSFERRED", "FINALIZING":
		return true
	}
	return false
}

func (e *toolEngine) planBackup(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	cl, err := e.writableCollection(ctx, req.StringParam("collection"))
	if err != nil {
		return nil, err
	}
	meta, err := e.c.meta(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading Weaviate's modules: %w", err)
	}
	backends := backupBackends(meta)
	backend := e.config.BackupBackend
	switch {
	case len(backends) == 0:
		return nil, refuse("this Weaviate enables no backup module (backup-filesystem, backup-s3, backup-gcs or backup-azure), so it cannot take backups")
	case backend != "" && !slices.Contains(backends, backend):
		return nil, refuse("tools.backup_backend is %s, but this Weaviate enables only %s", backend, strings.Join(backends, ", "))
	case backend == "" && len(backends) > 1:
		return nil, refuse("this Weaviate enables several backup modules (%s); choose one in tools.backup_backend", strings.Join(backends, ", "))
	case backend == "":
		backend = backends[0]
	}
	existing, err := e.c.listBackups(ctx, backend)
	if err != nil {
		return nil, fmt.Errorf("listing backups in %s: %w", backend, err)
	}
	id := backupID(req.Origin, cl.Class)
	for _, b := range existing {
		if b.ID == id {
			return nil, refuse("this task run already took backup %s of %s (%s)", id, cl.Class, b.Status)
		}
		if backupRunning(b) {
			return nil, refuse("backup %s is still running, and Weaviate takes one backup at a time", b.ID)
		}
	}
	target := "collection/" + cl.Class
	summary := fmt.Sprintf("Back up Weaviate collection %s to %s as %s", cl.Class, backend, id)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindCollection,
			Summary:      summary,
			After:        raw(map[string]any{"backup_id": id, "backend": backend}),
			Precondition: precondition(map[string]any{"collection": cl.Class, "backend": backend, "id": id, "running": false}),
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			started, err := e.c.createBackup(ctx, backend, id, []string{cl.Class})
			if err != nil {
				return nil, fmt.Errorf("starting backup %s of %s: %w", id, cl.Class, err)
			}
			final := e.waitBackup(ctx, backend, id, started)
			out := &pluginsdk.ToolResult{
				Target: target, TargetKind: kindCollection,
				Summary: fmt.Sprintf("Backup %s of Weaviate collection %s to %s is %s", id, cl.Class, backend, final.Status),
				After:   raw(map[string]any{"backup_id": id, "backend": backend, "status": final.Status}),
			}
			switch {
			case final.Status == "FAILED":
				out.Warnings = append(out.Warnings, "the backup failed: "+clean(final.Error, maxErrorMessage))
			case final.Status != "SUCCESS":
				out.Warnings = append(out.Warnings, fmt.Sprintf("the backup was still running after %s; Weaviate finishes it in the background", backupWait))
			}
			return out, nil
		},
	}, nil
}

// waitBackup polls a backup until it ends or backupWait passes, and returns the last status it saw.
func (e *toolEngine) waitBackup(ctx context.Context, backend, id string, last *backupStatus) *backupStatus {
	deadline := time.Now().Add(backupWait)
	for backupRunning(*last) && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return last
		case <-time.After(time.Second):
		}
		b, err := e.c.getBackup(ctx, backend, id)
		if err != nil {
			log.Warn().Err(err).Str("backup", id).Msg("Reading the backup's status failed")
			return last
		}
		last = b
	}
	return last
}

func (e *toolEngine) planShard(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	cl, err := e.writableCollection(ctx, req.StringParam("collection"))
	if err != nil {
		return nil, err
	}
	if cl.multiTenant() {
		return nil, refuse("%s is multi-tenant: each shard is a tenant, so use activate_tenant and deactivate_tenant", cl.Class)
	}
	shardName := req.StringParam("shard")
	shards, err := e.c.shards(ctx, cl.Class)
	if err != nil {
		return nil, fmt.Errorf("reading the shards of %s: %w", cl.Class, err)
	}
	i := slices.IndexFunc(shards, func(s shardStatus) bool { return s.Name == shardName })
	if i < 0 {
		return nil, refuse("%s has no shard %q", cl.Class, shardName)
	}
	current := shards[i].Status
	want, from, undo := "READONLY", "READY", toolShardReady
	if req.Tool == toolShardReady {
		want, from, undo = "READY", "READONLY", toolShardReadOnly
	}
	if current != from {
		return nil, refuse("shard %s of %s is %s, and this tool only changes a %s shard", shardName, cl.Class, current, from)
	}
	target := "shard/" + cl.Class + "/" + shardName
	summary := fmt.Sprintf("Mark shard %s of Weaviate collection %s %s", shardName, cl.Class, want)
	var warnings []string
	if want == "READONLY" {
		warnings = []string{"writes to the shard fail until it is marked ready again"}
	}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindShard,
			Summary:      summary,
			Before:       raw(map[string]any{"status": current}),
			After:        raw(map[string]any{"status": want}),
			Diff:         fmt.Sprintf("- status: %s\n+ status: %s\n", current, want),
			Precondition: precondition(map[string]any{"collection": cl.Class, "shard": shardName, "status": current}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.updateShard(ctx, cl.Class, shardName, want); err != nil {
				return nil, fmt.Errorf("marking shard %s of %s %s: %w", shardName, cl.Class, want, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindShard,
				Summary:  summary,
				Before:   raw(map[string]any{"status": current}),
				After:    raw(map[string]any{"status": want}),
				Undo:     &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"collection": cl.Class, "shard": shardName}},
				Warnings: warnings,
			}, nil
		},
	}, nil
}

// tenantHot and tenantCold include the names Weaviate 1.26 introduced for the same states.
func tenantHot(s string) bool  { return s == "HOT" || s == "ACTIVE" }
func tenantCold(s string) bool { return s == "COLD" || s == "INACTIVE" }

func (e *toolEngine) planTenant(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	cl, err := e.writableCollection(ctx, req.StringParam("collection"))
	if err != nil {
		return nil, err
	}
	if !cl.multiTenant() {
		return nil, refuse("%s is not multi-tenant, so it has no tenants", cl.Class)
	}
	name := req.StringParam("tenant")
	tenants, err := e.c.tenants(ctx, cl.Class)
	if err != nil {
		return nil, fmt.Errorf("listing the tenants of %s: %w", cl.Class, err)
	}
	i := slices.IndexFunc(tenants, func(t tenant) bool { return t.Name == name })
	if i < 0 {
		return nil, refuse("%s has no tenant %q", cl.Class, name)
	}
	current := tenants[i].ActivityStatus
	activate := req.Tool == toolActivateTenant
	want, undo := "COLD", toolActivateTenant
	if activate {
		want, undo = "HOT", toolDeactivateTenant
		if !tenantCold(current) {
			return nil, refuse("tenant %s of %s is %s; only a COLD tenant can be activated", name, cl.Class, current)
		}
	} else if !tenantHot(current) {
		return nil, refuse("tenant %s of %s is %s; only a HOT tenant can be deactivated", name, cl.Class, current)
	}
	target := "tenant/" + cl.Class + "/" + name
	summary := fmt.Sprintf("Set tenant %s of Weaviate collection %s %s", name, cl.Class, want)
	var warnings []string
	if !activate {
		warnings = append(warnings, "the tenant cannot be read or written until it is activated again")
		if cl.MultiTenancyConfig.AutoTenantActivation {
			warnings = append(warnings, "the collection activates tenants automatically, so the next request for this tenant makes it HOT again")
		}
	}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindTenant,
			Summary:      summary,
			Before:       raw(map[string]any{"activity_status": current}),
			After:        raw(map[string]any{"activity_status": want}),
			Diff:         fmt.Sprintf("- activity_status: %s\n+ activity_status: %s\n", current, want),
			Precondition: precondition(map[string]any{"collection": cl.Class, "tenant": name, "status": current}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.updateTenant(ctx, cl.Class, name, want); err != nil {
				return nil, fmt.Errorf("setting tenant %s of %s %s: %w", name, cl.Class, want, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindTenant,
				Summary:  summary,
				Before:   raw(map[string]any{"activity_status": current}),
				After:    raw(map[string]any{"activity_status": want}),
				Undo:     &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"collection": cl.Class, "tenant": name}},
				Warnings: warnings,
			}, nil
		},
	}, nil
}

func (e *toolEngine) planAlias(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	name := req.StringParam("alias")
	if !e.config.allowsAlias(name) {
		return nil, fmt.Errorf("%w: alias %s is not in tools.aliases", errOutOfScope, name)
	}
	a, err := e.c.getAlias(ctx, name)
	if err != nil {
		if isStatus(err, http.StatusNotFound, http.StatusMethodNotAllowed) {
			return nil, refuse("Weaviate has no alias %q (aliases need Weaviate 1.32 or later)", name)
		}
		return nil, fmt.Errorf("reading Weaviate alias %s: %w", name, err)
	}
	cl, err := e.collection(ctx, req.StringParam("collection"))
	if err != nil {
		return nil, err
	}
	if a.Class == cl.Class {
		return nil, refuse("alias %s already points at %s", a.Alias, cl.Class)
	}
	target := "alias/" + a.Alias
	summary := fmt.Sprintf("Point Weaviate alias %s at %s instead of %s", a.Alias, cl.Class, a.Class)
	warnings := []string{"every query through the alias reads the new collection at once"}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindAlias,
			Summary:      summary,
			Before:       raw(map[string]any{"collection": a.Class}),
			After:        raw(map[string]any{"collection": cl.Class}),
			Diff:         fmt.Sprintf("- collection: %s\n+ collection: %s\n", a.Class, cl.Class),
			Precondition: precondition(map[string]any{"alias": a.Alias, "collection": a.Class}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.updateAlias(ctx, a.Alias, cl.Class); err != nil {
				return nil, fmt.Errorf("pointing alias %s at %s: %w", a.Alias, cl.Class, err)
			}
			return &pluginsdk.ToolResult{
				Target: target, TargetKind: kindAlias,
				Summary:  summary,
				Before:   raw(map[string]any{"collection": a.Class}),
				After:    raw(map[string]any{"collection": cl.Class}),
				Undo:     &pluginsdk.ToolRequest{Tool: toolSwitchAlias, Params: map[string]any{"alias": a.Alias, "collection": a.Class}},
				Warnings: warnings,
			}, nil
		},
	}, nil
}

func (e *toolEngine) readStatus(ctx context.Context, name string) (*pluginsdk.ToolResult, error) {
	cl, err := e.collection(ctx, name)
	if err != nil {
		return nil, err
	}
	shards, err := e.c.shards(ctx, cl.Class)
	if err != nil {
		return nil, fmt.Errorf("reading the shards of %s: %w", cl.Class, err)
	}
	nodes, err := e.c.nodes(ctx, cl.Class)
	if err != nil {
		return nil, fmt.Errorf("reading the nodes of %s: %w", cl.Class, err)
	}
	type shardOut struct {
		Name                 string `json:"name"`
		Status               string `json:"status"`
		Node                 string `json:"node,omitempty"`
		ObjectCount          *int64 `json:"object_count,omitempty"`
		VectorIndexingStatus string `json:"vector_indexing_status,omitempty"`
		VectorQueueSize      int64  `json:"vector_queue_size"`
	}
	byName := map[string]nodeShard{}
	nodeOf := map[string]string{}
	var nodesOut []map[string]any
	for _, n := range nodes {
		nodesOut = append(nodesOut, map[string]any{"name": n.Name, "status": n.Status, "version": n.Version})
		for _, s := range n.Shards {
			if s.Class == cl.Class {
				byName[s.Name] = s
				nodeOf[s.Name] = n.Name
			}
		}
	}
	sort.Slice(shards, func(i, j int) bool { return shards[i].Name < shards[j].Name })
	truncated := false
	if len(shards) > maxStatusShards {
		shards, truncated = shards[:maxStatusShards], true
	}
	out := make([]shardOut, 0, len(shards))
	var total int64
	for _, s := range shards {
		so := shardOut{Name: s.Name, Status: s.Status, VectorQueueSize: s.VectorQueueSize, Node: nodeOf[s.Name]}
		if ns, ok := byName[s.Name]; ok {
			count := ns.ObjectCount
			so.ObjectCount = &count
			so.VectorIndexingStatus = ns.VectorIndexingStatus
			total += count
		}
		out = append(out, so)
	}
	body := map[string]any{"collection": cl.Class, "multi_tenancy": cl.multiTenant(), "shards": out, "nodes": nodesOut, "object_count": total}
	if truncated {
		body["truncated"] = true
	}
	data, err := jsonOutput(body)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "collection/" + cl.Class, TargetKind: kindCollection,
		Summary: fmt.Sprintf("Shard status of Weaviate collection %s", cl.Class),
		Output:  data,
		// Tenant names are chosen by the application that writes to Weaviate.
		Untrusted: true,
	}, nil
}

// whereValue reads a count_objects value as the property's own type and returns the GraphQL value field and literal for it.
func whereValue(p property, operator, value string) (field, literal string, err error) {
	if operator == "IsNull" {
		if value == "" {
			value = "true"
		}
		b, err := strconv.ParseBool(value)
		if err != nil {
			return "", "", refuse("IsNull takes true or false, not %q", value)
		}
		return "valueBoolean", strconv.FormatBool(b), nil
	}
	if value == "" {
		return "", "", refuse("%s needs a value", operator)
	}
	dt := strings.TrimSuffix(strings.Join(p.DataType, ""), "[]")
	ordered := operator != "Equal" && operator != "NotEqual" && operator != "Like"
	if operator == "Like" && dt != "text" && dt != "string" {
		return "", "", refuse("Like only works on text properties, and %s is %s", p.Name, dt)
	}
	switch dt {
	case "text", "string", "uuid":
		return "valueText", quote(value), nil
	case "int":
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return "", "", refuse("%s is an int property, and %q is not an integer", p.Name, value)
		}
		return "valueInt", strconv.FormatInt(n, 10), nil
	case "number":
		f, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return "", "", refuse("%s is a number property, and %q is not a number", p.Name, value)
		}
		return "valueNumber", strconv.FormatFloat(f, 'g', -1, 64), nil
	case "boolean":
		if ordered {
			return "", "", refuse("%s is a boolean property, which only takes Equal, NotEqual and IsNull", p.Name)
		}
		b, err := strconv.ParseBool(value)
		if err != nil {
			return "", "", refuse("%s is a boolean property, and %q is not true or false", p.Name, value)
		}
		return "valueBoolean", strconv.FormatBool(b), nil
	case "date":
		t, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return "", "", refuse("%s is a date property, and %q is not an RFC 3339 time", p.Name, value)
		}
		return "valueDate", quote(t.Format(time.RFC3339Nano)), nil
	}
	return "", "", refuse("count_objects cannot filter on %s, a %s property", p.Name, strings.Join(p.DataType, ", "))
}

// quote writes a GraphQL string literal. JSON's string escapes are a subset of GraphQL's.
func quote(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

func (e *toolEngine) countObjects(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	cl, err := e.collection(ctx, req.StringParam("collection"))
	if err != nil {
		return nil, err
	}
	if !nameRegexp.MatchString(cl.Class) {
		return nil, fmt.Errorf("weaviate named the collection %q, which is not a GraphQL name", cl.Class)
	}
	var args []string
	tenantName := req.StringParam("tenant")
	switch {
	case cl.multiTenant() && tenantName == "":
		return nil, refuse("%s is multi-tenant; name a tenant to count in", cl.Class)
	case !cl.multiTenant() && tenantName != "":
		return nil, refuse("%s is not multi-tenant, so it takes no tenant", cl.Class)
	case tenantName != "":
		args = append(args, "tenant: "+quote(tenantName))
	}

	propName, operator, value := req.StringParam("property"), req.StringParam("operator"), req.StringParam("value")
	filter := map[string]any{}
	if propName == "" {
		if operator != "" || value != "" {
			return nil, refuse("operator and value need a property")
		}
	} else {
		if operator == "" {
			return nil, refuse("a property needs an operator")
		}
		i := slices.IndexFunc(cl.Properties, func(p property) bool { return p.Name == propName })
		if i < 0 {
			return nil, refuse("%s has no property %q", cl.Class, propName)
		}
		p := cl.Properties[i]
		if len(propertyReferences(p)) > 0 {
			return nil, refuse("%s is a cross-reference, which count_objects cannot filter on", propName)
		}
		field, literal, err := whereValue(p, operator, value)
		if err != nil {
			return nil, err
		}
		args = append(args, fmt.Sprintf("where: {path: [%s], operator: %s, %s: %s}", quote(p.Name), operator, field, literal))
		filter = map[string]any{"property": p.Name, "operator": operator, "value": value}
	}

	query := "{ Aggregate { " + cl.Class
	if len(args) > 0 {
		query += "(" + strings.Join(args, ", ") + ")"
	}
	query += " { meta { count } } } }"
	var data struct {
		Aggregate map[string][]struct {
			Meta struct {
				Count int64 `json:"count"`
			} `json:"meta"`
		} `json:"Aggregate"`
	}
	if err := e.c.graphql(ctx, query, &data); err != nil {
		return nil, fmt.Errorf("counting objects in %s: %w", cl.Class, err)
	}
	var count int64
	if rows := data.Aggregate[cl.Class]; len(rows) > 0 {
		count = rows[0].Meta.Count
	}
	body := map[string]any{"collection": cl.Class, "count": count}
	if tenantName != "" {
		body["tenant"] = tenantName
	}
	if len(filter) > 0 {
		body["filter"] = filter
	}
	out, err := jsonOutput(body)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "collection/" + cl.Class, TargetKind: kindCollection,
		Summary: fmt.Sprintf("%d objects in Weaviate collection %s", count, cl.Class),
		Output:  out,
	}, nil
}
