package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
)

// Custom resources are any resource type the plugin has no typed client for,
// usually a CRD, read through the dynamic client. Everything here works from
// the fields most controllers share: status.conditions in the Ready,
// Reconciling and Stalled style kstatus reads, observedGeneration and
// spec.suspend. A profile (see profiles.go) adds what one family of CRDs
// means on top, such as Flux's sources and inventories.

// ResourceType names one resource type to catalogue. The version and whether
// it is namespaced come from the API server's discovery, so a config keeps
// working when a CRD is served at a newer version.
type ResourceType struct {
	Group     string `json:"group" description:"API group, such as kustomize.toolkit.fluxcd.io. Empty for the core group"`
	Version   string `json:"version,omitempty" description:"API version. Defaults to the version the API server prefers"`
	Kind      string `json:"kind,omitempty" description:"Kind, such as Kustomization. Give this or resource"`
	Resource  string `json:"resource,omitempty" description:"Plural resource name, such as kustomizations. Give this or kind"`
	AssetType string `json:"asset_type,omitempty" description:"Asset type to catalogue objects as. Defaults to the kind"`
}

func (t ResourceType) String() string {
	name := t.Kind
	if name == "" {
		name = t.Resource
	}
	if t.Group == "" {
		return name
	}
	return name + "." + t.Group
}

// builtinAssetTypes are the asset types the typed discovery already uses. A
// custom resource catalogued under one of them would share its MRNs.
var builtinAssetTypes = []string{"Cluster", "Namespace", "Service", "Deployment", "StatefulSet", "CronJob", "Pod"}

func (t ResourceType) validate() error {
	if (t.Kind == "") == (t.Resource == "") {
		return fmt.Errorf("resources: %q needs exactly one of kind and resource", t.String())
	}
	assetType := t.AssetType
	if assetType == "" {
		assetType = t.Kind
	}
	if slices.Contains(builtinAssetTypes, assetType) {
		return fmt.Errorf("resources: %s would be catalogued as %s, which the plugin already uses for its own discovery: set asset_type", t.String(), assetType)
	}
	return nil
}

// resolvedType is a ResourceType the API server serves.
type resolvedType struct {
	gvr        schema.GroupVersionResource
	kind       string
	namespaced bool
	assetType  string
	// profile is the profile that brought the type in, or nil.
	profile profile
}

func (r resolvedType) apiVersion() string {
	return r.gvr.GroupVersion().String()
}

// targetKind is how tools and triggers name an object of this type: the
// profile's own kind when it has one, otherwise the generic one.
func (r resolvedType) targetKind() pluginsdk.TargetKind {
	if r.profile != nil {
		if k := r.profile.targetKind(r.gvr.Group, r.kind); k != "" {
			return k
		}
	}
	return kindCustomResource
}

// kindCustomResource is the target kind of any custom resource no profile
// claims. The manifests are static, so they cannot name the configured kinds.
const kindCustomResource pluginsdk.TargetKind = "kubernetes/customresource"

// errNotServed is a resource type the API server does not serve, usually a
// CRD that is not installed.
var errNotServed = errors.New("not served by the API server")

// CustomResources is the dynamic client and the custom resource types one
// plugin config asks for, resolved against the API server on first use.
type CustomResources struct {
	client    dynamic.Interface
	discovery discovery.DiscoveryInterface
	types     []ResourceType
	profiles  []profile
	// detect also enables every other built-in profile whose types the
	// API server serves, so a cluster running Flux gets Flux's tools
	// without anyone naming the profile.
	detect bool

	once     sync.Once
	resolved []resolvedType
	err      error
}

// NewCustomResources returns the custom resources for the configured types
// and enabled profiles. Profile names must already be validated.
func NewCustomResources(client dynamic.Interface, disc discovery.DiscoveryInterface, types []ResourceType, profileNames []string) *CustomResources {
	cr := &CustomResources{client: client, discovery: disc, types: types}
	for _, name := range profileNames {
		if p := profileNamed(name); p != nil {
			cr.profiles = append(cr.profiles, p)
		}
	}
	return cr
}

// DetectProfiles makes cr enable every built-in profile whose resource
// types the API server serves, besides the configured ones.
func (cr *CustomResources) DetectProfiles() *CustomResources {
	cr.detect = true
	return cr
}

// enabled reports whether p's tools run: it is configured, or detection
// is on and the API server serves at least one of its types.
func (cr *CustomResources) enabled(p profile) (bool, error) {
	if cr == nil {
		return false, nil
	}
	if slices.ContainsFunc(cr.profiles, func(q profile) bool { return q.name() == p.name() }) {
		return true, nil
	}
	if !cr.detect {
		return false, nil
	}
	types, err := cr.resolve()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(types, func(r resolvedType) bool { return r.profile != nil && r.profile.name() == p.name() }), nil
}

// resolve resolves every type once. A type the API server does not serve is
// left out with a log line, since a profile names CRDs a cluster may not have
// installed, such as helm-controller's; any other discovery failure is
// returned.
func (cr *CustomResources) resolve() ([]resolvedType, error) {
	cr.once.Do(func() {
		cr.resolved, cr.err = cr.resolveAll()
	})
	return cr.resolved, cr.err
}

func (cr *CustomResources) resolveAll() ([]resolvedType, error) {
	type wanted struct {
		t       ResourceType
		profile profile
		// detected is a type of a profile only detection asks for, which
		// most clusters do not serve, so its absence is not worth a log line.
		detected bool
	}
	var all []wanted
	for _, p := range cr.profiles {
		for _, t := range p.types() {
			all = append(all, wanted{t, p, false})
		}
	}
	if cr.detect {
		for _, p := range builtinProfiles {
			if slices.ContainsFunc(cr.profiles, func(q profile) bool { return q.name() == p.name() }) {
				continue
			}
			for _, t := range p.types() {
				all = append(all, wanted{t, p, true})
			}
		}
	}
	for _, t := range cr.types {
		all = append(all, wanted{t, nil, false})
	}

	// versions holds each group's served versions, preferred first, as
	// discovery lists them. A kind need not be served at its group's
	// preferred version: Flux before 2.6 serves OCIRepository at v1beta2
	// only, while the source group prefers v1.
	var versions map[string][]string
	var out []resolvedType
	for _, w := range all {
		candidates := []string{w.t.Version}
		if w.t.Version == "" {
			if versions == nil {
				groups, err := cr.discovery.ServerGroups()
				if err != nil {
					return nil, fmt.Errorf("discovering API groups: %w", err)
				}
				versions = map[string][]string{}
				for _, g := range groups.Groups {
					vs := []string{g.PreferredVersion.Version}
					for _, v := range g.Versions {
						if !slices.Contains(vs, v.Version) {
							vs = append(vs, v.Version)
						}
					}
					versions[g.Name] = vs
				}
			}
			candidates = versions[w.t.Group]
		}
		var r resolvedType
		err := errNotServed
		for _, version := range candidates {
			if r, err = cr.resolveVersion(w.t, version); !errors.Is(err, errNotServed) {
				break
			}
		}
		if errors.Is(err, errNotServed) {
			if w.detected {
				continue
			}
			log.Info().Str("resource", w.t.String()).Msg("Custom resource type is not served; skipping it")
			continue
		}
		if err != nil {
			return nil, err
		}
		r.profile = w.profile
		// A type named both directly and by a profile is catalogued once,
		// as the profile's, so its lineage and tools apply.
		if slices.ContainsFunc(out, func(o resolvedType) bool { return o.gvr.GroupResource() == r.gvr.GroupResource() }) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (cr *CustomResources) resolveVersion(t ResourceType, version string) (resolvedType, error) {
	gv := schema.GroupVersion{Group: t.Group, Version: version}
	list, err := cr.discovery.ServerResourcesForGroupVersion(gv.String())
	if apierrors.IsNotFound(err) {
		return resolvedType{}, errNotServed
	}
	if err != nil {
		return resolvedType{}, fmt.Errorf("discovering %s: %w", gv, err)
	}
	for _, res := range list.APIResources {
		// Subresources, such as kustomizations/status, are not types.
		if strings.Contains(res.Name, "/") {
			continue
		}
		if (t.Kind != "" && res.Kind != t.Kind) || (t.Resource != "" && res.Name != t.Resource) {
			continue
		}
		if !slices.Contains(res.Verbs, "list") {
			return resolvedType{}, fmt.Errorf("%s cannot be listed", t.String())
		}
		assetType := t.AssetType
		if assetType == "" {
			assetType = res.Kind
		}
		return resolvedType{gvr: gv.WithResource(res.Name), kind: res.Kind, namespaced: res.Namespaced, assetType: assetType}, nil
	}
	return resolvedType{}, errNotServed
}

// lookup returns the resolved type of a group and kind.
func (cr *CustomResources) lookup(group, kind string) (resolvedType, error) {
	types, err := cr.resolve()
	if err != nil {
		return resolvedType{}, err
	}
	for _, r := range types {
		if r.gvr.Group == group && r.kind == kind {
			return r, nil
		}
	}
	return resolvedType{}, fmt.Errorf("%s.%s is %w", kind, group, errNotServed)
}

func (cr *CustomResources) resource(r resolvedType, namespace string) dynamic.ResourceInterface {
	if r.namespaced {
		return cr.client.Resource(r.gvr).Namespace(namespace)
	}
	return cr.client.Resource(r.gvr)
}

// list lists one type in one namespace, or across the cluster for a
// cluster-scoped type, a page at a time.
func (cr *CustomResources) list(ctx context.Context, r resolvedType, namespace, selector string) ([]unstructured.Unstructured, error) {
	var out []unstructured.Unstructured
	opts := metav1.ListOptions{LabelSelector: selector, Limit: listPageSize}
	for {
		page, err := cr.resource(r, namespace).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.GetContinue() == "" {
			return out, nil
		}
		opts.Continue = page.GetContinue()
	}
}

// conditionOf is one entry of status.conditions.
type conditionOf struct {
	Type, Status, Reason, Message string
	LastTransition                time.Time
}

func conditionsOf(u *unstructured.Unstructured) []conditionOf {
	items, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	out := make([]conditionOf, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		c := conditionOf{}
		c.Type, _ = m["type"].(string)
		c.Status, _ = m["status"].(string)
		c.Reason, _ = m["reason"].(string)
		c.Message, _ = m["message"].(string)
		if s, ok := m["lastTransitionTime"].(string); ok {
			c.LastTransition, _ = time.Parse(time.RFC3339, s)
		}
		out = append(out, c)
	}
	return out
}

func findCondition(conds []conditionOf, typ string) (conditionOf, bool) {
	for _, c := range conds {
		if c.Type == typ {
			return c, true
		}
	}
	return conditionOf{}, false
}

// Health statuses, as kstatus names them.
const (
	statusCurrent     = "Current"
	statusInProgress  = "InProgress"
	statusFailed      = "Failed"
	statusTerminating = "Terminating"
)

// Trigger conditions of resource_not_ready.
const (
	condNotReady         = "not_ready"
	condStalled          = "stalled"
	condStuckInProgress  = "stuck_in_progress"
	condStuckTerminating = "stuck_terminating"
)

var resourceConditions = []string{condNotReady, condStalled, condStuckInProgress, condStuckTerminating}

// health is a custom resource's state read the way kstatus reads it, from
// fields most controllers share.
type health struct {
	status string
	// condition is the resource_not_ready condition that holds, or "".
	condition string
	ready     string
	reason    string
	message   string
	since     time.Time

	reconciling, stalled bool
	generation           int64
	observedGeneration   int64
	hasObserved          bool
	suspended            bool
}

// healthOf reads an object's health. An object that sets none of the fields
// is Current, as kstatus treats it: there is nothing to say it is not.
func healthOf(u *unstructured.Unstructured) health {
	h := health{status: statusCurrent, generation: u.GetGeneration()}
	h.observedGeneration, h.hasObserved, _ = unstructured.NestedInt64(u.Object, "status", "observedGeneration")
	h.suspended, _, _ = unstructured.NestedBool(u.Object, "spec", "suspend")

	conds := conditionsOf(u)
	ready, hasReady := findCondition(conds, "Ready")
	if hasReady {
		h.ready, h.reason, h.message = ready.Status, ready.Reason, ready.Message
	}
	reconciling, _ := findCondition(conds, "Reconciling")
	stalled, _ := findCondition(conds, "Stalled")
	h.reconciling, h.stalled = reconciling.Status == "True", stalled.Status == "True"

	set := func(status, condition string, c conditionOf) {
		h.status, h.condition = status, condition
		if c.Type != "" {
			h.reason, h.message, h.since = c.Reason, c.Message, c.LastTransition
		}
	}
	switch {
	case u.GetDeletionTimestamp() != nil:
		h.status, h.condition, h.reason, h.since = statusTerminating, condStuckTerminating, "Terminating", u.GetDeletionTimestamp().Time
	case h.stalled:
		set(statusFailed, condStalled, stalled)
	case hasReady && ready.Status == "False":
		set(statusFailed, condNotReady, ready)
	case h.hasObserved && h.observedGeneration < h.generation:
		h.status, h.condition, h.reason = statusInProgress, condStuckInProgress, "ObservedGenerationStale"
	case h.reconciling:
		set(statusInProgress, condStuckInProgress, reconciling)
	case hasReady && ready.Status != "True":
		set(statusInProgress, condStuckInProgress, ready)
	}
	return h
}

// maxStatusMessage caps a status message in asset metadata. Controllers
// write them, often quoting what users wrote, such as a failing manifest.
const maxStatusMessage = 1024

func (d *Discoverer) createCustomResourceAsset(r resolvedType, u *unstructured.Unstructured) pluginsdk.Asset {
	h := healthOf(u)
	metadata := map[string]interface{}{
		"api_version": r.apiVersion(),
		"kind":        r.kind,
		"status":      h.status,
		"generation":  h.generation,
	}
	if r.namespaced {
		metadata["namespace"] = u.GetNamespace()
	}
	if h.ready != "" {
		metadata["ready"] = h.ready
	}
	if h.reason != "" {
		metadata["status_reason"] = h.reason
	}
	if h.message != "" {
		metadata["status_message"] = capText(stripControl(h.message), maxStatusMessage)
	}
	if h.reconciling {
		metadata["reconciling"] = true
	}
	if h.stalled {
		metadata["stalled"] = true
	}
	if h.hasObserved {
		metadata["observed_generation"] = h.observedGeneration
	}
	if h.suspended {
		metadata["suspended"] = true
	}
	d.addObjectMeta(metadata, metav1.ObjectMeta{
		CreationTimestamp: u.GetCreationTimestamp(),
		Labels:            u.GetLabels(),
		Annotations:       u.GetAnnotations(),
	})
	if r.profile != nil {
		r.profile.enrich(u, metadata)
	}
	return d.newAsset(r.assetType, d.assetName(objectPath(r.namespaced, u.GetNamespace(), u.GetName())...), metadata)
}

// objectPath is an object's place under the cluster in its MRN: namespace
// and name, or just the name for a cluster-scoped object, as namespaces are.
func objectPath(namespaced bool, namespace, name string) []string {
	if namespaced {
		return []string{namespace, name}
	}
	return []string{name}
}

// discoverCustom catalogues every resolved custom resource type in the
// discovered namespaces, and cluster-scoped types once.
func (d *Discoverer) discoverCustom(ctx context.Context, namespaces []string) ([]pluginsdk.Asset, []pluginsdk.LineageEdge, error) {
	types, err := d.custom.resolve()
	if err != nil {
		return nil, nil, fmt.Errorf("resolving custom resource types: %w", err)
	}
	var assets []pluginsdk.Asset
	var lineage []pluginsdk.LineageEdge
	for _, r := range types {
		scopes := namespaces
		if !r.namespaced {
			scopes = []string{metav1.NamespaceAll}
		}
		for _, ns := range scopes {
			items, err := d.custom.list(ctx, r, ns, d.config.LabelSelector)
			if err != nil {
				// One type the runner may not read does not stop the rest.
				log.Warn().Err(err).Str("resource", r.gvr.String()).Str("namespace", ns).Msg("Failed to list custom resources")
				continue
			}
			for i := range items {
				u := &items[i]
				assets = append(assets, d.createCustomResourceAsset(r, u))
				if r.namespaced {
					lineage = append(lineage, d.namespaceEdge(r.assetType, u.GetNamespace(), u.GetName())...)
				}
				d.catalogue.add(&record{
					group: r.gvr.Group, kind: r.kind, assetType: r.assetType, namespaced: r.namespaced,
					namespace: u.GetNamespace(), name: u.GetName(), labels: u.GetLabels(), owners: u.GetOwnerReferences(), obj: u,
				})
			}
		}
	}
	return assets, lineage, nil
}

// record is one object discovery catalogued, kept so lineage can find what
// an edge points at by group, kind, namespace and name.
type record struct {
	group, kind, assetType string
	namespaced             bool
	namespace, name        string
	labels                 map[string]string
	owners                 []metav1.OwnerReference
	// obj is set for custom resources, which profiles read.
	obj *unstructured.Unstructured
}

// catalogue is everything one discovery run catalogued. Lineage drawn from
// it only ever links assets the run emitted, so no edge dangles.
type catalogue struct {
	records []*record
	index   map[string]*record
	mrn     func(assetType string, parts ...string) string
}

func newCatalogue(mrn func(assetType string, parts ...string) string) *catalogue {
	return &catalogue{index: map[string]*record{}, mrn: mrn}
}

func catalogueKey(group, kind, namespace, name string) string {
	return group + "/" + kind + "/" + namespace + "/" + name
}

func (c *catalogue) add(r *record) {
	ns := r.namespace
	if !r.namespaced {
		ns = ""
	}
	c.records = append(c.records, r)
	c.index[catalogueKey(r.group, r.kind, ns, r.name)] = r
}

// lookup finds a catalogued object. A cluster-scoped one is found with
// any namespace, since references to them often carry the referrer's.
func (c *catalogue) lookup(group, kind, namespace, name string) *record {
	if r, ok := c.index[catalogueKey(group, kind, namespace, name)]; ok {
		return r
	}
	if r, ok := c.index[catalogueKey(group, kind, "", name)]; ok && !r.namespaced {
		return r
	}
	return nil
}

func (c *catalogue) mrnOf(r *record) string {
	return c.mrn(r.assetType, objectPath(r.namespaced, r.namespace, r.name)...)
}

func (c *catalogue) edge(from, to *record, typ string) pluginsdk.LineageEdge {
	return pluginsdk.LineageEdge{Source: c.mrnOf(from), Target: c.mrnOf(to), Type: typ}
}

// ownerLineage links every catalogued object to the catalogued objects that
// own it, by ownerReferences, such as an operator's custom resource to the
// StatefulSet it runs.
func (c *catalogue) ownerLineage() []pluginsdk.LineageEdge {
	var out []pluginsdk.LineageEdge
	for _, r := range c.records {
		for _, ref := range r.owners {
			gv, err := schema.ParseGroupVersion(ref.APIVersion)
			if err != nil {
				continue
			}
			if owner := c.lookup(gv.Group, ref.Kind, r.namespace, ref.Name); owner != nil && owner != r {
				out = append(out, c.edge(owner, r, "CONTAINS"))
			}
		}
	}
	return out
}

// dedupeLineage drops repeated edges, which the typed discovery, owner
// references and profiles can each find.
func dedupeLineage(edges []pluginsdk.LineageEdge) []pluginsdk.LineageEdge {
	seen := make(map[string]bool, len(edges))
	out := edges[:0]
	for _, e := range edges {
		key := e.Source + "\x00" + e.Target + "\x00" + e.Type
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	return out
}

// addObject records an object the typed discovery catalogued.
func (c *catalogue) addObject(group, kind string, meta metav1.ObjectMeta) {
	c.add(&record{
		group: group, kind: kind, assetType: kind, namespaced: true,
		namespace: meta.Namespace, name: meta.Name, labels: meta.Labels, owners: meta.OwnerReferences,
	})
}
