package kubernetes

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The managers a workload can name. Any other is the value of its managed-by label, in lower case.
const (
	managerFlux      = "flux"
	managerArgoCD    = "argocd"
	managerHelm      = "helm"
	managerKustomize = "kustomize"
	managerOperator  = "operator"
	managerTerraform = "terraform"
	managerPulumi    = "pulumi"
	managerKapp      = "kapp"
)

const (
	fluxKustomizePrefix = fluxKustomizeGroup + "/"
	fluxHelmPrefix      = fluxHelmGroup + "/"
	// The Flux Operator applies a ResourceSet's objects itself, and Flux's own controllers from a FluxInstance.
	fluxResourceSetPrefix = "resourceset.fluxcd.controlplane.io/"
	fluxInstancePrefix    = "fluxcd.controlplane.io/"

	argoTrackingID    = "argocd.argoproj.io/tracking-id"
	argoInstanceLabel = "argocd.argoproj.io/instance"

	helmReleaseName      = "meta.helm.sh/release-name"
	helmReleaseNamespace = "meta.helm.sh/release-namespace"

	// kappAppLabel holds the ID kapp selects an app's objects by, which is no name.
	kappAppLabel = "kapp.k14s.io/app"

	managedByLabel = "app.kubernetes.io/managed-by"
	instanceLabel  = "app.kubernetes.io/instance"

	// kustomizeOrigin is written by the originAnnotations build option.
	kustomizeOrigin = "config.kubernetes.io/origin"

	managedFieldsKey = "metadata.managedFields"
)

// argoFieldManagers are the names Argo CD writes objects under. They tell its default tracking label, app.kubernetes.io/instance, from the same label set by a Helm chart.
var argoFieldManagers = []string{"argocd-controller", "argocd-application-controller"}

// fieldManagers are the names Flux, Helm and others write objects under, which stay on the object when someone removes the marks.
var fieldManagers = map[string]managedBy{
	"kustomize-controller": {manager: managerFlux, kind: "Kustomization", key: managedFieldsKey},
	"helm-controller":      {manager: managerFlux, kind: "HelmRelease", key: managedFieldsKey},
	"flux-operator":        {manager: managerFlux, key: managedFieldsKey},
	"helm":                 {manager: managerHelm, key: managedFieldsKey},
	"HashiCorp":            {manager: managerTerraform, key: managedFieldsKey},
	"Terraform":            {manager: managerTerraform, key: managedFieldsKey},
	"kapp":                 {manager: managerKapp, key: managedFieldsKey},
}

// byFieldManager returns who writes under a field manager's name. Pulumi adds a suffix of its own to each resource's.
func byFieldManager(name string) (managedBy, bool) {
	if strings.HasPrefix(name, "pulumi-") {
		return managedBy{manager: managerPulumi, key: managedFieldsKey}, true
	}
	m, ok := fieldManagers[name]
	return m, ok
}

// fluxSettings are the settings Flux documents on what it applies. The name of any other key is as free as a value.
var fluxSettings = []string{"checksum", "force", "name", "namespace", "prune", "reconcile", "ssa", "substitute"}

// managedBy is one thing that defines a workload and would undo a change made to it directly.
type managedBy struct {
	manager, name, namespace string
	// key is the label, annotation or owner reference it was read from.
	key string
	// kind is the Flux object or the owner that manages the workload, for the refusal's text.
	kind string
}

// managersOf reads who manages an object from the object alone, whoever has to be changed first coming first. A mark that cannot be checked counts: a wrong "managed" costs a detour, a wrong "nobody" a change that is undone.
func managersOf(kind string, obj metav1.Object) []managedBy {
	labels, annotations := obj.GetLabels(), obj.GetAnnotations()

	out := operatorManagers(obj)
	for _, f := range []struct{ prefix, kind string }{{fluxKustomizePrefix, "Kustomization"}, {fluxHelmPrefix, "HelmRelease"}, {fluxResourceSetPrefix, "ResourceSet"}, {fluxInstancePrefix, "FluxInstance"}} {
		if m, ok := fluxManager(f.prefix, f.kind, labels, annotations); ok {
			out = append(out, m)
		}
	}
	if m, ok := argoManager(kind, obj); ok {
		out = append(out, m)
	}
	has := func(managers ...string) bool {
		return slices.ContainsFunc(out, func(m managedBy) bool { return slices.Contains(managers, m.manager) })
	}

	if name, ok := annotations[helmReleaseName]; ok {
		out = append(out, managedBy{manager: managerHelm, name: safeName(name), namespace: safeName(annotations[helmReleaseNamespace]), key: helmReleaseName})
	}
	if _, ok := labels[kappAppLabel]; ok {
		out = append(out, managedBy{manager: managerKapp, key: kappAppLabel})
	}
	for _, f := range obj.GetManagedFields() {
		if m, ok := byFieldManager(f.Manager); ok && !has(m.manager) {
			out = append(out, m)
		}
	}

	manager, key := strings.ToLower(labels[managedByLabel]), managedByLabel
	if _, ok := annotations[kustomizeOrigin]; ok && (manager == "" || manager == managerHelm && !has(managerHelm)) {
		// Kustomize renders charts too, and those keep the chart's label.
		manager, key = managerKustomize, kustomizeOrigin
	}
	switch {
	case manager == "tiller":
		manager = managerHelm
	case manager == "flux-operator":
		manager = managerFlux
	case strings.HasPrefix(manager, "kustomize-"):
		// The managedByLabel build option writes kustomize-v5.4.1.
		manager = managerKustomize
	}
	rendered := manager == managerHelm || manager == managerKustomize
	// Flux and Argo CD render charts and kustomizations themselves, so there these only name the format.
	if manager != "" && !has(manager) && (!rendered || !has(managerFlux, managerArgoCD)) {
		out = append(out, managedBy{manager: manager, key: key})
	}
	return out
}

func fluxManager(prefix, kind string, labels, annotations map[string]string) (managedBy, bool) {
	for _, m := range []map[string]string{labels, annotations} {
		if name := m[prefix+"name"]; name != "" {
			return managedBy{manager: managerFlux, kind: kind, name: safeName(name), namespace: safeName(m[prefix+"namespace"]), key: prefix + "name"}, true
		}
	}
	// Flux's own settings, such as prune, are written on what it applies.
	var keys []string
	for _, m := range []map[string]string{labels, annotations} {
		for k := range m {
			if setting, ok := strings.CutPrefix(k, prefix); ok {
				if !slices.Contains(fluxSettings, setting) {
					k = strings.TrimSuffix(prefix, "/")
				}
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 {
		return managedBy{}, false
	}
	return managedBy{manager: managerFlux, kind: kind, key: slices.Min(keys)}, true
}

func argoManager(kind string, obj metav1.Object) (managedBy, bool) {
	labels := obj.GetLabels()
	app := func(value, key string) (managedBy, bool) {
		// An application outside Argo CD's own namespace is written <namespace>_<name>.
		ns, name, ok := strings.Cut(value, "_")
		if !ok {
			ns, name = "", value
		}
		return managedBy{manager: managerArgoCD, name: safeName(name), namespace: safeName(ns), key: key}, true
	}

	id, tracked := obj.GetAnnotations()[argoTrackingID]
	if tracked && trackingIDCovers(id, kind, obj) {
		value, _, _ := strings.Cut(id, ":")
		return app(value, argoTrackingID)
	}
	// With an ID naming another object, the label came along in the same copy and Argo CD ignores both.
	if value := labels[argoInstanceLabel]; value != "" && !tracked {
		return app(value, argoInstanceLabel)
	}
	for _, f := range obj.GetManagedFields() {
		if !slices.Contains(argoFieldManagers, f.Manager) {
			continue
		}
		if value := labels[instanceLabel]; value != "" {
			return app(value, instanceLabel)
		}
		return managedBy{manager: managerArgoCD, key: managedFieldsKey}, true
	}
	return managedBy{}, false
}

// trackingIDCovers reports whether an Argo CD tracking ID, <app>:<group>/<kind>:<namespace>/<name>, names the object or an owner whose annotations were copied to it. Argo CD ignores an ID that names something else, which is what a copied manifest carries. An ID in no known form counts.
func trackingIDCovers(id, kind string, obj metav1.Object) bool {
	parts := strings.SplitN(id, ":", 3)
	if len(parts) != 3 {
		return true
	}
	idGroup, idKind, ok := strings.Cut(parts[1], "/")
	idNamespace, idName, ok2 := strings.Cut(parts[2], "/")
	if !ok || !ok2 {
		return true
	}
	if idNamespace != "" && idNamespace != obj.GetNamespace() {
		return false
	}
	if idGroup == workloadGroup(kind) && idKind == kind && idName == obj.GetName() {
		return true
	}
	return slices.ContainsFunc(obj.GetOwnerReferences(), func(ref metav1.OwnerReference) bool {
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		return err == nil && idGroup == gv.Group && idKind == ref.Kind && idName == ref.Name
	})
}

func workloadGroup(kind string) string {
	switch kind {
	case "Pod", "Node":
		return ""
	case "Job", "CronJob":
		return "batch"
	}
	return "apps"
}

// lifetimeGroups are the built-in API groups with a dot, whose objects define no workload, and SIG Apps' Application. They are named because operators' own groups can end in k8s.io too, such as the Gateway API's.
var lifetimeGroups = []string{
	"admissionregistration.k8s.io", "apiextensions.k8s.io", "apiregistration.k8s.io", "app.k8s.io", "authentication.k8s.io", "authorization.k8s.io",
	"certificates.k8s.io", "coordination.k8s.io", "discovery.k8s.io", "events.k8s.io", "flowcontrol.apiserver.k8s.io", "networking.k8s.io",
	"node.k8s.io", "rbac.authorization.k8s.io", "resource.k8s.io", "scheduling.k8s.io", "storage.k8s.io",
}

// operatorManagers are the owners that rewrite the object from their own spec. Some operators leave the controller flag unset, so any owner of a custom resource type counts, while a built-in type such as a ConfigMap or ClusterRole, or the SIG Apps Application, only ties lifetimes together.
func operatorManagers(obj metav1.Object) []managedBy {
	var out []managedBy
	for _, ref := range obj.GetOwnerReferences() {
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err != nil {
			continue
		}
		if controls := ref.Controller != nil && *ref.Controller; !controls && (!strings.Contains(gv.Group, ".") || slices.Contains(lifetimeGroups, gv.Group)) {
			continue
		}
		// The reference does not say whether the owner is cluster-scoped, so no namespace is given.
		out = append(out, managedBy{manager: managerOperator, kind: safeName(ref.Kind), name: safeName(ref.Name), key: "metadata.ownerReferences"})
	}
	return out
}

var namePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?$`)

// safeName drops a value that is no Kubernetes name, or is longer than a label's value may be, which leaves less room for a sentence. Annotations hold free text, and these values are read by a model.
func safeName(s string) string {
	if !namePattern.MatchString(s) {
		return ""
	}
	return s
}

// managedByMetadata is the managed_by field: always a list, so that empty says nobody and absent says it could not be read.
func managedByMetadata(managers []managedBy) []interface{} {
	out := make([]interface{}, 0, len(managers))
	for _, m := range managers {
		entry := map[string]interface{}{"manager": m.manager, "key": m.key}
		if m.kind != "" {
			entry["kind"] = m.kind
		}
		if m.name != "" {
			entry["name"] = m.name
		}
		if m.namespace != "" {
			entry["namespace"] = m.namespace
		}
		out = append(out, entry)
	}
	return out
}

// undoes reports whether the manager would undo what the tool changes. A restart only adds an annotation, which a merge or server-side apply leaves alone, as Flux, Argo CD, helm upgrade and kubectl apply do. Terraform, Pulumi, kapp and an operator may put the whole pod template back.
func (m managedBy) undoes(tool string) bool {
	return tool != toolRolloutRestart || !slices.Contains([]string{managerFlux, managerArgoCD, managerHelm, managerKustomize}, m.manager)
}

// String names the manager as a person would, such as Argo CD (application payments).
func (m managedBy) String() string {
	object := func(title, kind string) string {
		switch {
		case m.name == "":
			return title
		case m.namespace == "":
			return fmt.Sprintf("%s (%s %s)", title, kind, m.name)
		}
		return fmt.Sprintf("%s (%s %s in namespace %s)", title, kind, m.name, m.namespace)
	}
	switch m.manager {
	case managerFlux:
		return object("Flux", m.kind)
	case managerArgoCD:
		return object("Argo CD", "application")
	case managerHelm:
		return object("Helm", "release")
	case managerKustomize:
		return "Kustomize"
	case managerTerraform:
		return "Terraform"
	case managerPulumi:
		return "Pulumi"
	case managerOperator:
		return strings.TrimSpace("its owner " + strings.TrimSpace(m.kind+" "+m.name))
	}
	return fmt.Sprintf("%q", m.manager)
}

// source says where a change belongs instead.
func (m managedBy) source() string {
	switch m.manager {
	case managerFlux:
		switch m.kind {
		case "HelmRelease":
			return "in the values of the HelmRelease, in the Git repository that defines it"
		case "ResourceSet", "FluxInstance":
			return fmt.Sprintf("in the %s, in the Git repository that defines it", m.kind)
		}
		return "in the Git repository or other source that Flux applies"
	case managerArgoCD:
		return "in the source the application deploys from, usually a Git repository"
	case managerHelm:
		if m.name == "" {
			return "in the chart's values, then apply the chart the way it was installed"
		}
		return "in the chart's values, then run helm upgrade for the release"
	case managerKustomize:
		return "in the kustomization files, then apply them again"
	case managerTerraform, managerPulumi:
		return "in the code it is defined in, then apply that"
	case managerKapp:
		return "in the files kapp deploys, then run kapp deploy"
	case managerOperator:
		return "in the spec of that owner, which its operator applies"
	}
	return "through whatever the label names"
}

// evidenceValue is what a value must look like to be shown as evidence: labels, annotations and names are free text that a model reads, so a long one is left out.
var evidenceValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,62}$`)

// evidence is the key and value the manager was read from, for a person to check, or the key alone when the value is no plain name.
func (m managedBy) evidence(obj metav1.Object) string {
	switch m.key {
	case "metadata.ownerReferences":
		return strings.TrimSpace("owner reference " + strings.Trim(m.kind+"/"+m.name, "/"))
	case managedFieldsKey:
		for _, f := range obj.GetManagedFields() {
			if by, ok := byFieldManager(f.Manager); ok && by.manager == m.manager || m.manager == managerArgoCD && slices.Contains(argoFieldManagers, f.Manager) {
				if !evidenceValue.MatchString(f.Manager) {
					break
				}
				return "field manager " + f.Manager
			}
		}
		return "field manager"
	}
	what, value := "label", obj.GetLabels()[m.key]
	if _, ok := obj.GetLabels()[m.key]; !ok {
		what, value = "annotation", obj.GetAnnotations()[m.key]
	}
	if !evidenceValue.MatchString(value) {
		return what + " " + m.key
	}
	return what + " " + m.key + "=" + value
}

// managedError is the refusal of a direct change, for a person and a model to read: who manages the object, how that is known and where the change belongs. It carries the same as a pluginsdk.ManagedError for the host.
func (e *ToolEngine) managedError(t *target, obj object, managers []managedBy, tool string) error {
	names, keys := make([]string, 0, len(managers)), make([]string, 0, len(managers))
	for _, m := range managers {
		names = append(names, m.String())
		if !slices.Contains(keys, m.key) {
			keys = append(keys, m.key)
		}
	}
	msg := fmt.Sprintf("%s was not changed: it is managed by %s, which can undo a direct change. Make the change %s. This was read from %s on the object. An administrator can allow direct changes with the pipeline's tools.allow_gitops_managed setting",
		t.label, strings.Join(names, " and "), managers[0].source(), strings.Join(keys, " and "))
	if breakGlass, ok := breakGlassTools[tool]; ok && e.config.BreakGlass {
		msg += fmt.Sprintf(". In an emergency that cannot wait for that, %s makes it directly", breakGlass)
	}
	return &managedRefusal{pluginsdk.ManagedError{Message: msg, Managed: t.managed, TargetMRN: e.targetMRN(t, obj)}}
}

// managedRefusal is a pluginsdk.ManagedError that errors.Is also finds as ErrGitOpsManaged.
type managedRefusal struct{ pluginsdk.ManagedError }

func (e *managedRefusal) Unwrap() []error { return []error{ErrGitOpsManaged, &e.ManagedError} }

// ownerIndex reads the owners of one namespace's pods, each kind listed once and only when a pod needs it.
type ownerIndex struct {
	d         *Discoverer
	namespace string
	kinds     map[string]map[string]*metav1.ObjectMeta
}

func newOwnerIndex(d *Discoverer, namespace string) *ownerIndex {
	return &ownerIndex{d: d, namespace: namespace, kinds: map[string]map[string]*metav1.ObjectMeta{}}
}

// get returns nil for an owner that is gone or cannot be read.
func (o *ownerIndex) get(ctx context.Context, kind, name string) *metav1.ObjectMeta {
	owners, ok := o.kinds[kind]
	if !ok {
		var err error
		if owners, err = o.list(ctx, kind); err != nil {
			log.Warn().Err(err).Str("namespace", o.namespace).Str("kind", kind).Msg("Failed to list the owners of pods; their managed_by and deployment lineage are left out")
			owners = nil
		}
		o.kinds[kind] = owners
	}
	return owners[name]
}

func (o *ownerIndex) list(ctx context.Context, kind string) (map[string]*metav1.ObjectMeta, error) {
	out := map[string]*metav1.ObjectMeta{}
	opts := metav1.ListOptions{Limit: listPageSize}
	for {
		page, err := o.page(ctx, kind, opts)
		if err != nil {
			return nil, err
		}
		err = meta.EachListItem(page, func(item runtime.Object) error {
			m, err := meta.Accessor(item)
			if err != nil {
				return err
			}
			out[m.GetName()] = &metav1.ObjectMeta{
				Name: m.GetName(), Namespace: m.GetNamespace(), Labels: m.GetLabels(), Annotations: m.GetAnnotations(),
				OwnerReferences: m.GetOwnerReferences(), ManagedFields: m.GetManagedFields(),
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		list, err := meta.ListAccessor(page)
		if err != nil {
			return nil, err
		}
		if opts.Continue = list.GetContinue(); opts.Continue == "" {
			return out, nil
		}
	}
}

func (o *ownerIndex) page(ctx context.Context, kind string, opts metav1.ListOptions) (runtime.Object, error) {
	apps, batch := o.d.client.AppsV1(), o.d.client.BatchV1()
	switch kind {
	case "ReplicaSet":
		return apps.ReplicaSets(o.namespace).List(ctx, opts)
	case "Deployment":
		return apps.Deployments(o.namespace).List(ctx, opts)
	case "StatefulSet":
		return apps.StatefulSets(o.namespace).List(ctx, opts)
	case "DaemonSet":
		return apps.DaemonSets(o.namespace).List(ctx, opts)
	case "Job":
		return batch.Jobs(o.namespace).List(ctx, opts)
	case "CronJob":
		return batch.CronJobs(o.namespace).List(ctx, opts)
	}
	return nil, fmt.Errorf("%s is not a workload kind", kind)
}

// builtinOwner is the Kubernetes workload that controls obj, such as a pod's ReplicaSet, or nil.
func builtinOwner(obj metav1.Object) *metav1.OwnerReference {
	ref := metav1.GetControllerOf(obj)
	if ref == nil {
		return nil
	}
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	if err != nil || !slices.Contains([]string{"", "apps", "batch"}, gv.Group) ||
		!slices.Contains([]string{"ReplicaSet", "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob"}, ref.Kind) {
		return nil
	}
	return ref
}

// managers follows a pod up to the workload it belongs to and reads who manages that, since a pod's own labels are the template's. It is false when an owner could not be read.
func (o *ownerIndex) managers(ctx context.Context, kind string, obj *metav1.ObjectMeta) ([]managedBy, bool) {
	for ref := builtinOwner(obj); ref != nil; ref = builtinOwner(obj) {
		owner := o.get(ctx, ref.Kind, ref.Name)
		if owner == nil {
			return nil, false
		}
		kind, obj = ref.Kind, owner
	}
	return managersOf(kind, obj), true
}

// deploymentOf returns the Deployment that controls a ReplicaSet, or nothing.
func (o *ownerIndex) deploymentOf(ctx context.Context, replicaSet string) string {
	if rs := o.get(ctx, "ReplicaSet", replicaSet); rs != nil {
		if ref := metav1.GetControllerOf(rs); ref != nil && ref.Kind == "Deployment" {
			return ref.Name
		}
	}
	return ""
}
