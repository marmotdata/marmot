package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
)

// The flux profile catalogues Flux's sources, Kustomizations and
// HelmReleases, links them to each other and to what they deploy, and
// offers the three changes Flux itself is operated by: asking for a
// reconcile, suspending and resuming. Nothing here edits a spec beyond
// spec.suspend: a real change to what Flux deploys belongs in Git.

const (
	fluxSourceGroup    = "source.toolkit.fluxcd.io"
	fluxKustomizeGroup = "kustomize.toolkit.fluxcd.io"
	fluxHelmGroup      = "helm.toolkit.fluxcd.io"

	// fluxRequestedAt is the annotation the Flux CLI sets to ask a
	// controller to reconcile now.
	fluxRequestedAt = "reconcile.fluxcd.io/requestedAt"

	toolFluxReconcile = "reconcile"
	toolFluxSuspend   = "suspend"
	toolFluxResume    = "resume"
	toolFluxStatus    = "flux_status"
	toolFluxList      = "flux_list"

	// maxFluxEvents bounds the events flux_status returns.
	maxFluxEvents = 20
	// maxFluxList bounds the objects flux_list returns.
	maxFluxList = 100
)

// fluxKind is one Flux kind, by the name a tool parameter gives it.
type fluxKind struct {
	param, group, kind string
}

var fluxKinds = []fluxKind{
	{"gitrepository", fluxSourceGroup, "GitRepository"},
	{"ocirepository", fluxSourceGroup, "OCIRepository"},
	{"helmrepository", fluxSourceGroup, "HelmRepository"},
	{"helmchart", fluxSourceGroup, "HelmChart"},
	{"bucket", fluxSourceGroup, "Bucket"},
	{"kustomization", fluxKustomizeGroup, "Kustomization"},
	{"helmrelease", fluxHelmGroup, "HelmRelease"},
}

type fluxProfile struct{}

func (fluxProfile) name() string { return "flux" }

func (fluxProfile) title() string { return "Flux" }

func (fluxProfile) types() []ResourceType {
	out := make([]ResourceType, 0, len(fluxKinds))
	for _, k := range fluxKinds {
		// The version is left to discovery, so a cluster serving
		// OCIRepository at v1beta2 or v1 works either way.
		out = append(out, ResourceType{Group: k.group, Kind: k.kind})
	}
	return out
}

func (fluxProfile) targetKind(group, kind string) pluginsdk.TargetKind {
	for _, k := range fluxKinds {
		if k.group == group && k.kind == kind {
			return pluginsdk.TargetKind("flux/" + k.param)
		}
	}
	return ""
}

func (fluxProfile) targetKinds() []pluginsdk.TargetKind {
	out := make([]pluginsdk.TargetKind, 0, len(fluxKinds))
	for _, k := range fluxKinds {
		out = append(out, pluginsdk.TargetKind("flux/"+k.param))
	}
	return out
}

func fluxKindParams() []string {
	out := make([]string, 0, len(fluxKinds))
	for _, k := range fluxKinds {
		out = append(out, k.param)
	}
	return out
}

func (p fluxProfile) toolSpecs() []pluginsdk.ToolSpec {
	params := []pluginsdk.ToolParam{
		{Name: "kind", Description: "Kind of Flux object", Type: pluginsdk.ParamEnum, Required: true, Enum: fluxKindParams()},
		namespaceParam, nameParam,
	}
	targets := p.targetKinds()
	return []pluginsdk.ToolSpec{
		{
			Name:          toolFluxReconcile,
			Version:       1,
			Title:         "Reconcile a Flux object",
			Description:   "Asks Flux to reconcile a source, Kustomization or HelmRelease now rather than at its next interval, as flux reconcile does, by setting the reconcile.fluxcd.io/requestedAt annotation. It applies what Git already holds and changes no spec.",
			Targets:       targets,
			Params:        params,
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name:          toolFluxSuspend,
			Version:       1,
			Title:         "Suspend a Flux object",
			Description:   "Sets spec.suspend so Flux stops reconciling a source, Kustomization or HelmRelease, as flux suspend does. What is deployed stays as it is. Undone by resume.",
			Targets:       targets,
			Params:        params,
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolFluxResume,
		},
		{
			Name:          toolFluxResume,
			Version:       1,
			Title:         "Resume a Flux object",
			Description:   "Clears spec.suspend and asks for a reconcile, as flux resume does, so Flux applies whatever Git holds now. Undone by suspend.",
			Targets:       targets,
			Params:        params,
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolFluxSuspend,
		},
		{
			Name:          toolFluxStatus,
			Version:       1,
			Title:         "Read a Flux object's status",
			Description:   "Returns a Flux object's conditions, revisions, suspension and up to 20 of its newest events. Condition and event messages quote what Git and the cluster hold, so they are marked untrusted.",
			Targets:       targets,
			Params:        params,
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolFluxList,
			Version:     1,
			Title:       "List Flux objects that need attention",
			Description: "Lists Flux sources, Kustomizations and HelmReleases across the cluster, or in one namespace, with each one's status, suspension, Ready reason and message and last revision, failing ones first. By default only objects that are not Ready or are suspended; set include_ready to list them all. Returns at most 100 and says how many matched. Messages quote what Git and the cluster hold, so they are marked untrusted. Use flux_status on one object for its events.",
			Targets:     []pluginsdk.TargetKind{kindCluster, kindNamespace},
			Params: []pluginsdk.ToolParam{
				{Name: "namespace", Description: "Namespace to list. Defaults to every namespace the tools may read", Type: pluginsdk.ParamString, MaxLength: 63, Pattern: dns1123Label},
				{Name: "kind", Description: "Kind of Flux object to list. Defaults to every kind", Type: pluginsdk.ParamEnum, Enum: fluxKindParams()},
				{Name: "include_ready", Description: "Also list objects that are Ready and not suspended", Type: pluginsdk.ParamBool},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

func (fluxProfile) lists(tool string) bool { return tool == toolFluxList }

// fluxListItem is one object flux_list returns.
type fluxListItem struct {
	Kind      string     `json:"kind"`
	Namespace string     `json:"namespace,omitempty"`
	Name      string     `json:"name"`
	Status    string     `json:"status"`
	Suspended bool       `json:"suspended"`
	Reason    string     `json:"reason,omitempty"`
	Message   string     `json:"message,omitempty"`
	Since     *time.Time `json:"since,omitempty"`
	Revision  string     `json:"revision,omitempty"`
}

type fluxList struct {
	Objects []fluxListItem `json:"objects"`
	// Matched counts every object that matched, of which Objects holds at
	// most maxFluxList; Scanned counts every Flux object read.
	Matched   int  `json:"matched"`
	Scanned   int  `json:"scanned"`
	Truncated bool `json:"truncated"`
	Untrusted bool `json:"untrusted"`
}

// fluxSeverity orders flux_list's objects, those failing first.
var fluxSeverity = map[string]int{statusFailed: 0, statusTerminating: 1, statusInProgress: 2, statusCurrent: 3}

func (fluxProfile) list(ctx context.Context, e *ToolEngine, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool != toolFluxList {
		return nil, fmt.Errorf("unknown flux list %q", req.Tool)
	}
	ns, only, includeReady := req.StringParam("namespace"), req.StringParam("kind"), req.BoolParam("include_ready")
	if ns != "" && !e.config.inScope(ns) {
		return nil, fmt.Errorf("namespace %q is %w: allow it in tools.namespaces", ns, ErrOutOfScope)
	}
	// Named namespaces are read one by one, so a runner whose role covers
	// only those needs no access to the whole cluster.
	scopes, target, kind, where := []string{metav1.NamespaceAll}, "cluster", kindCluster, "the cluster"
	switch {
	case ns != "":
		scopes, target, kind, where = []string{ns}, "namespace/"+ns, kindNamespace, "namespace "+ns
	case len(e.config.Namespaces) > 0:
		scopes, where = slices.Clone(e.config.Namespaces), "the namespaces in tools.namespaces"
		slices.Sort(scopes)
		scopes = slices.Compact(scopes)
	}
	out := &fluxList{Objects: []fluxListItem{}, Untrusted: true}
	for _, k := range fluxKinds {
		if only != "" && k.param != only {
			continue
		}
		r, err := e.custom.lookup(k.group, k.kind)
		if errors.Is(err, errNotServed) && only == "" {
			// A Flux install need not run every controller.
			continue
		}
		if err != nil {
			return nil, err
		}
		var objs []unstructured.Unstructured
		for _, scope := range scopes {
			found, err := e.custom.list(ctx, r, scope, e.config.Selector)
			if scope == metav1.NamespaceAll && apierrors.IsForbidden(err) {
				return nil, fmt.Errorf("listing %s in every namespace, which needs access to the whole cluster unless a namespace is given or tools.namespaces is set: %w", r.gvr.Resource, err)
			}
			if err != nil {
				return nil, fmt.Errorf("listing %s: %w", r.gvr.Resource, err)
			}
			objs = append(objs, found...)
		}
		for i := range objs {
			u := &objs[i]
			// The API server filters by namespace and selector; this is
			// the plugin's own check, so one ignoring them cannot widen
			// the read.
			if (ns != "" && u.GetNamespace() != ns) || !e.config.inScope(u.GetNamespace()) || !e.selector.Matches(labels.Set(u.GetLabels())) {
				continue
			}
			out.Scanned++
			h := healthOf(u)
			if !includeReady && h.status == statusCurrent && !h.suspended {
				continue
			}
			item := fluxListItem{
				Kind: k.kind, Namespace: u.GetNamespace(), Name: u.GetName(),
				Status: h.status, Suspended: h.suspended, Reason: h.reason,
				Message:  capText(stripControl(h.message), maxConditionMessage),
				Revision: fluxString(u, "status", "lastAppliedRevision"),
			}
			if item.Revision == "" {
				item.Revision = fluxString(u, "status", "artifact", "revision")
			}
			if !h.since.IsZero() {
				t := h.since.UTC()
				item.Since = &t
			}
			out.Objects = append(out.Objects, item)
		}
	}
	sort.SliceStable(out.Objects, func(i, j int) bool {
		a, b := out.Objects[i], out.Objects[j]
		if fluxSeverity[a.Status] != fluxSeverity[b.Status] {
			return fluxSeverity[a.Status] < fluxSeverity[b.Status]
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Name < b.Name
	})
	out.Matched = len(out.Objects)
	if len(out.Objects) > maxFluxList {
		out.Objects, out.Truncated = out.Objects[:maxFluxList], true
	}

	data, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	summary := fmt.Sprintf("%d of %d Flux objects in %s are not Ready or are suspended", out.Matched, out.Scanned, where)
	if includeReady {
		summary = fmt.Sprintf("%d Flux objects in %s", out.Matched, where)
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: data, Untrusted: true}, nil
}

func (fluxProfile) toolTarget(req pluginsdk.ToolRequest) (group, kind, namespace, name string, err error) {
	param := req.StringParam("kind")
	for _, k := range fluxKinds {
		if k.param == param {
			return k.group, k.kind, req.StringParam("namespace"), req.StringParam("name"), nil
		}
	}
	return "", "", "", "", fmt.Errorf("%s does not act on kind %q", req.Tool, param)
}

func (fluxProfile) change(e *ToolEngine, req pluginsdk.ToolRequest, obj *unstructured.Unstructured) (*change, error) {
	label := strings.ToLower(obj.GetKind()) + "/" + obj.GetNamespace() + "/" + obj.GetName()
	suspended, _, _ := unstructured.NestedBool(obj.Object, "spec", "suspend")
	params := map[string]any{"kind": req.StringParam("kind"), "namespace": obj.GetNamespace(), "name": obj.GetName()}
	now := e.now().UTC().Format(time.RFC3339Nano)

	switch req.Tool {
	case toolFluxReconcile:
		// flux reconcile refuses too: a suspended object ignores the
		// request, so the change would do nothing.
		if suspended {
			return nil, fmt.Errorf("%s is suspended; resume it instead, which also reconciles", label)
		}
		return &change{
			annotations: map[string]string{fluxRequestedAt: now},
			summary:     fmt.Sprintf("Ask Flux to reconcile %s now", label),
		}, nil
	case toolFluxSuspend:
		if suspended {
			return nil, fmt.Errorf("%s is already suspended", label)
		}
		ch := &change{
			ops:      []patchOp{{Op: "add", Path: "/spec/suspend", Value: true}},
			summary:  fmt.Sprintf("Suspend %s so Flux stops reconciling it; what is deployed stays", label),
			warnings: []string{fmt.Sprintf("nothing merged to Git reaches %s until it is resumed", label)},
			undo:     &pluginsdk.ToolRequest{Tool: toolFluxResume, Params: params},
		}
		ch.warnings = append(ch.warnings, fluxParentWarning(obj)...)
		return ch, nil
	case toolFluxResume:
		if !suspended {
			return nil, fmt.Errorf("%s is not suspended", label)
		}
		warning := fmt.Sprintf("resuming applies whatever Git holds for %s now", label)
		if rev := fluxString(obj, "status", "lastAppliedRevision"); rev != "" {
			warning += "; the last revision applied was " + rev
		}
		ch := &change{
			ops:         []patchOp{{Op: "add", Path: "/spec/suspend", Value: false}},
			annotations: map[string]string{fluxRequestedAt: now},
			summary:     fmt.Sprintf("Resume %s and ask Flux to reconcile it now", label),
			warnings:    []string{warning},
			undo:        &pluginsdk.ToolRequest{Tool: toolFluxSuspend, Params: params},
		}
		ch.warnings = append(ch.warnings, fluxParentWarning(obj)...)
		return ch, nil
	}
	return nil, fmt.Errorf("unknown flux tool %q", req.Tool)
}

// fluxParentWarning flags a Flux object that another Kustomization applies
// from Git: if Git sets spec.suspend, that Kustomization's next reconcile
// puts it back.
func fluxParentWarning(obj *unstructured.Unstructured) []string {
	l := obj.GetLabels()
	name, ns := l["kustomize.toolkit.fluxcd.io/name"], l["kustomize.toolkit.fluxcd.io/namespace"]
	if name == "" {
		return nil
	}
	return []string{fmt.Sprintf("Kustomization %s/%s applies this object from Git; if Git sets spec.suspend, its next reconcile reverts this", ns, name)}
}

type fluxRevisions struct {
	LastApplied   string `json:"last_applied,omitempty"`
	LastAttempted string `json:"last_attempted,omitempty"`
	Artifact      string `json:"artifact,omitempty"`
}

type fluxStatus struct {
	Kind                   string              `json:"kind"`
	APIVersion             string              `json:"api_version"`
	Namespace              string              `json:"namespace"`
	Name                   string              `json:"name"`
	Status                 string              `json:"status"`
	Suspended              bool                `json:"suspended"`
	Generation             int64               `json:"generation"`
	ObservedGeneration     int64               `json:"observed_generation"`
	Interval               string              `json:"interval,omitempty"`
	SourceRef              string              `json:"source_ref,omitempty"`
	DependsOn              []string            `json:"depends_on,omitempty"`
	Revisions              fluxRevisions       `json:"revisions"`
	LastHandledReconcileAt string              `json:"last_handled_reconcile_at,omitempty"`
	Conditions             []workloadCondition `json:"conditions"`
	Events                 []eventSummary      `json:"events"`
	// EventsError says why events could not be read, which leaves the
	// rest of the status still worth returning.
	EventsError string `json:"events_error,omitempty"`
	Untrusted   bool   `json:"untrusted"`
}

func (fluxProfile) read(ctx context.Context, e *ToolEngine, req pluginsdk.ToolRequest, obj *unstructured.Unstructured) (*pluginsdk.ToolResult, error) {
	if req.Tool != toolFluxStatus {
		return nil, fmt.Errorf("unknown flux read %q", req.Tool)
	}
	h := healthOf(obj)
	out := &fluxStatus{
		Kind: obj.GetKind(), APIVersion: obj.GetAPIVersion(), Namespace: obj.GetNamespace(), Name: obj.GetName(),
		Status: h.status, Suspended: h.suspended, Generation: h.generation, ObservedGeneration: h.observedGeneration,
		Interval:  fluxString(obj, "spec", "interval"),
		SourceRef: fluxSourceRef(obj),
		DependsOn: fluxDependsOn(obj),
		Revisions: fluxRevisions{
			LastApplied:   fluxString(obj, "status", "lastAppliedRevision"),
			LastAttempted: fluxString(obj, "status", "lastAttemptedRevision"),
			Artifact:      fluxString(obj, "status", "artifact", "revision"),
		},
		LastHandledReconcileAt: fluxString(obj, "status", "lastHandledReconcileAt"),
		Conditions:             []workloadCondition{},
		Events:                 []eventSummary{},
		Untrusted:              true,
	}
	for _, c := range conditionsOf(obj) {
		out.Conditions = append(out.Conditions, condition(c.Type, c.Status, c.Reason, c.Message, metav1.NewTime(c.LastTransition)))
	}

	list, err := e.client.CoreV1().Events(obj.GetNamespace()).List(ctx, metav1.ListOptions{
		FieldSelector: fields.SelectorFromSet(fields.Set{"involvedObject.kind": obj.GetKind(), "involvedObject.name": obj.GetName()}).String(),
	})
	if err != nil {
		out.EventsError = capText(err.Error(), maxConditionMessage)
	} else {
		events := list.Items
		sort.SliceStable(events, func(i, j int) bool { return eventLastSeen(&events[i]).After(eventLastSeen(&events[j])) })
		for i := range events {
			ev := &events[i]
			// The field selector is the API server's filter; this is the
			// plugin's, so one ignoring it cannot widen the read.
			if ev.InvolvedObject.Kind != obj.GetKind() || ev.InvolvedObject.Name != obj.GetName() {
				continue
			}
			if len(out.Events) >= maxFluxEvents {
				break
			}
			s := eventSummary{
				Type: ev.Type, Reason: ev.Reason, Count: max(ev.Count, 1),
				Object:  eventObject{Kind: ev.InvolvedObject.Kind, Name: ev.InvolvedObject.Name},
				Message: capText(stripControl(ev.Message), maxEventMessage),
			}
			if last := eventLastSeen(ev); !last.IsZero() {
				t := last.UTC()
				s.LastSeen = &t
			}
			out.Events = append(out.Events, s)
		}
	}

	data, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	target := strings.ToLower(obj.GetKind()) + "/" + obj.GetNamespace() + "/" + obj.GetName()
	summary := fmt.Sprintf("%s is %s", target, h.status)
	if h.suspended {
		summary += " and suspended"
	}
	return &pluginsdk.ToolResult{
		Target: target, TargetKind: fluxProfile{}.targetKind(obj.GroupVersionKind().Group, obj.GetKind()),
		Summary: summary, Output: data, Untrusted: true,
	}, nil
}

func fluxString(obj *unstructured.Unstructured, path ...string) string {
	s, _, _ := unstructured.NestedString(obj.Object, path...)
	return s
}

// fluxRef reads a {kind, name, namespace} reference at path, defaulting the
// namespace to the object's own as Flux does.
func fluxRef(obj *unstructured.Unstructured, path ...string) (kind, namespace, name string, ok bool) {
	m, found, _ := unstructured.NestedMap(obj.Object, path...)
	if !found {
		return "", "", "", false
	}
	kind, _ = m["kind"].(string)
	name, _ = m["name"].(string)
	namespace, _ = m["namespace"].(string)
	if namespace == "" {
		namespace = obj.GetNamespace()
	}
	return kind, namespace, name, kind != "" && name != ""
}

// fluxSourceRef is the source an object reads from, as Kind/namespace/name.
func fluxSourceRef(obj *unstructured.Unstructured) string {
	for _, path := range [][]string{{"spec", "sourceRef"}, {"spec", "chartRef"}, {"spec", "chart", "spec", "sourceRef"}} {
		if kind, ns, name, ok := fluxRef(obj, path...); ok {
			return kind + "/" + ns + "/" + name
		}
	}
	return ""
}

func fluxDependsOn(obj *unstructured.Unstructured) []string {
	items, _, _ := unstructured.NestedSlice(obj.Object, "spec", "dependsOn")
	var out []string
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		ns, _ := m["namespace"].(string)
		if ns == "" {
			ns = obj.GetNamespace()
		}
		if name != "" {
			out = append(out, ns+"/"+name)
		}
	}
	return out
}

func (fluxProfile) enrich(obj *unstructured.Unstructured, metadata map[string]any) {
	set := func(key, value string) {
		if value != "" {
			metadata[key] = value
		}
	}
	setBool := func(key string, path ...string) {
		if v, found, _ := unstructured.NestedBool(obj.Object, path...); found {
			metadata[key] = v
		}
	}
	set("interval", fluxString(obj, "spec", "interval"))
	set("timeout", fluxString(obj, "spec", "timeout"))
	set("last_applied_revision", fluxString(obj, "status", "lastAppliedRevision"))
	set("last_attempted_revision", fluxString(obj, "status", "lastAttemptedRevision"))
	set("last_handled_reconcile_at", fluxString(obj, "status", "lastHandledReconcileAt"))
	set("source_ref", fluxSourceRef(obj))
	set("depends_on", strings.Join(fluxDependsOn(obj), ", "))

	switch obj.GetKind() {
	case "Kustomization":
		set("path", fluxString(obj, "spec", "path"))
		set("target_namespace", fluxString(obj, "spec", "targetNamespace"))
		set("service_account", fluxString(obj, "spec", "serviceAccountName"))
		setBool("prune", "spec", "prune")
		setBool("wait", "spec", "wait")
		if entries, found, _ := unstructured.NestedSlice(obj.Object, "status", "inventory", "entries"); found {
			metadata["inventory_size"] = len(entries)
		}
	case "HelmRelease":
		set("chart", fluxString(obj, "spec", "chart", "spec", "chart"))
		set("chart_version", fluxString(obj, "spec", "chart", "spec", "version"))
		set("release_name", fluxString(obj, "spec", "releaseName"))
		set("target_namespace", fluxString(obj, "spec", "targetNamespace"))
		set("service_account", fluxString(obj, "spec", "serviceAccountName"))
		set("helm_chart", fluxString(obj, "status", "helmChart"))
		// status.history holds the newest release first.
		if history, _, _ := unstructured.NestedSlice(obj.Object, "status", "history"); len(history) > 0 {
			if latest, ok := history[0].(map[string]any); ok {
				for key, field := range map[string]string{
					"installed_chart_version": "chartVersion", "app_version": "appVersion", "release_status": "status",
				} {
					if s, _ := latest[field].(string); s != "" {
						metadata[key] = s
					}
				}
				if s, _ := latest["chartName"].(string); s != "" && metadata["chart"] == nil {
					metadata["chart"] = s
				}
			}
		}
	default:
		// Sources.
		set("url", cleanAddress(fluxString(obj, "spec", "url"), true))
		set("provider", fluxString(obj, "spec", "provider"))
		set("source_type", fluxString(obj, "spec", "type"))
		set("bucket_name", fluxString(obj, "spec", "bucketName"))
		set("endpoint", cleanAddress(fluxString(obj, "spec", "endpoint"), false))
		set("chart", fluxString(obj, "spec", "chart"))
		set("chart_version", fluxString(obj, "spec", "version"))
		set("ref", fluxSourceRefSpec(obj))
		set("artifact_revision", fluxString(obj, "status", "artifact", "revision"))
		set("artifact_digest", fluxString(obj, "status", "artifact", "digest"))
		set("artifact_last_update", fluxString(obj, "status", "artifact", "lastUpdateTime"))
	}
}

// fluxSourceRefSpec renders a Git or OCI source's spec.ref, such as
// "branch:main" or "tag:v1.2.0".
func fluxSourceRefSpec(obj *unstructured.Unstructured) string {
	ref, found, _ := unstructured.NestedStringMap(obj.Object, "spec", "ref")
	if !found {
		return ""
	}
	keys := make([]string, 0, len(ref))
	for k, v := range ref {
		if v != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+":"+ref[k])
	}
	return strings.Join(parts, ", ")
}

// lineage links sources to what reads them, dependencies to what depends
// on them, and Kustomizations and HelmReleases to every catalogued object
// they apply, found by inventory and by the labels the controllers stamp.
func (fluxProfile) lineage(c *catalogue) []pluginsdk.LineageEdge {
	var out []pluginsdk.LineageEdge
	link := func(from, to *record, typ string) {
		if from != nil && to != nil && from != to {
			out = append(out, c.edge(from, to, typ))
		}
	}
	source := func(kind, ns, name string) *record {
		return c.lookup(fluxSourceGroup, kind, ns, name)
	}

	for _, r := range c.records {
		if l := r.labels; l != nil {
			if name := l["kustomize.toolkit.fluxcd.io/name"]; name != "" {
				link(c.lookup(fluxKustomizeGroup, "Kustomization", l["kustomize.toolkit.fluxcd.io/namespace"], name), r, "DEPLOYS")
			}
			if name := l["helm.toolkit.fluxcd.io/name"]; name != "" {
				link(c.lookup(fluxHelmGroup, "HelmRelease", l["helm.toolkit.fluxcd.io/namespace"], name), r, "DEPLOYS")
			}
		}
		obj := r.obj
		if obj == nil {
			continue
		}
		switch {
		case r.group == fluxKustomizeGroup && r.kind == "Kustomization":
			if kind, ns, name, ok := fluxRef(obj, "spec", "sourceRef"); ok {
				link(source(kind, ns, name), r, "FEEDS")
			}
			for _, dep := range fluxDependsOn(obj) {
				ns, name, _ := strings.Cut(dep, "/")
				link(c.lookup(fluxKustomizeGroup, "Kustomization", ns, name), r, "DEPENDS_ON")
			}
			entries, _, _ := unstructured.NestedSlice(obj.Object, "status", "inventory", "entries")
			for _, e := range entries {
				m, _ := e.(map[string]any)
				id, _ := m["id"].(string)
				if ns, name, group, kind, ok := parseInventoryID(id); ok {
					link(r, c.lookup(group, kind, ns, name), "DEPLOYS")
				}
			}
		case r.group == fluxHelmGroup && r.kind == "HelmRelease":
			if kind, ns, name, ok := fluxRef(obj, "spec", "chartRef"); ok {
				link(source(kind, ns, name), r, "FEEDS")
			} else if ns, name, ok := strings.Cut(fluxString(obj, "status", "helmChart"), "/"); ok && source("HelmChart", ns, name) != nil {
				link(source("HelmChart", ns, name), r, "FEEDS")
			} else if kind, ns, name, ok := fluxRef(obj, "spec", "chart", "spec", "sourceRef"); ok {
				// Before the HelmChart exists, the chart's own source is
				// the nearest thing feeding the release.
				link(source(kind, ns, name), r, "FEEDS")
			}
			for _, dep := range fluxDependsOn(obj) {
				ns, name, _ := strings.Cut(dep, "/")
				link(c.lookup(fluxHelmGroup, "HelmRelease", ns, name), r, "DEPENDS_ON")
			}
		case r.group == fluxSourceGroup && r.kind == "HelmChart":
			if kind, ns, name, ok := fluxRef(obj, "spec", "sourceRef"); ok {
				link(source(kind, ns, name), r, "FEEDS")
			}
		}
	}
	return out
}

// parseInventoryID splits a Kustomization inventory id,
// <namespace>_<name>_<group>_<kind>, which kustomize-controller writes with
// an empty namespace for a cluster-scoped object, an empty group for the
// core group, and any colon in the name as a double underscore. Namespaces,
// groups and kinds hold no underscore, so the outer fields split cleanly.
func parseInventoryID(id string) (namespace, name, group, kind string, ok bool) {
	first, last := strings.Index(id, "_"), strings.LastIndex(id, "_")
	if first < 0 || last <= first {
		return "", "", "", "", false
	}
	namespace, kind = id[:first], id[last+1:]
	rest := id[first+1 : last]
	sep := strings.LastIndex(rest, "_")
	if sep < 0 {
		return "", "", "", "", false
	}
	name, group = strings.ReplaceAll(rest[:sep], "__", ":"), rest[sep+1:]
	return namespace, name, group, kind, name != "" && kind != ""
}
