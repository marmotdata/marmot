package kubernetes

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

// crAPI is one resource the fake API server serves.
type crAPI struct {
	groupVersion, resource, kind string
	namespaced                   bool
}

// servedAPIs are what the fake discovery serves. OCIRepository is served at
// v1beta2 only while the source group prefers v1, as Flux before 2.6 did.
var servedAPIs = []crAPI{
	{"source.toolkit.fluxcd.io/v1", "gitrepositories", "GitRepository", true},
	{"source.toolkit.fluxcd.io/v1", "helmrepositories", "HelmRepository", true},
	{"source.toolkit.fluxcd.io/v1", "helmcharts", "HelmChart", true},
	{"source.toolkit.fluxcd.io/v1", "buckets", "Bucket", true},
	{"source.toolkit.fluxcd.io/v1beta2", "ocirepositories", "OCIRepository", true},
	{"kustomize.toolkit.fluxcd.io/v1", "kustomizations", "Kustomization", true},
	{"helm.toolkit.fluxcd.io/v2", "helmreleases", "HelmRelease", true},
	{"example.com/v1", "widgets", "Widget", true},
	{"example.com/v1", "gadgets", "Gadget", false},
}

// withAPIs makes a typed fake clientset whose discovery serves servedAPIs.
func withAPIs(c *fake.Clientset) *fake.Clientset {
	lists := map[string]*metav1.APIResourceList{}
	var order []string
	for _, a := range servedAPIs {
		l, ok := lists[a.groupVersion]
		if !ok {
			l = &metav1.APIResourceList{GroupVersion: a.groupVersion}
			lists[a.groupVersion] = l
			order = append(order, a.groupVersion)
		}
		l.APIResources = append(l.APIResources,
			metav1.APIResource{Name: a.resource, Kind: a.kind, Namespaced: a.namespaced, Verbs: []string{"get", "list", "watch", "patch"}},
			metav1.APIResource{Name: a.resource + "/status", Kind: a.kind, Namespaced: a.namespaced, Verbs: []string{"get", "patch"}})
	}
	for _, gv := range order {
		c.Resources = append(c.Resources, lists[gv])
	}
	return c
}

// newDynamicCluster is a fake dynamic client that, like newCluster, gives
// every object a resourceVersion, bumps it on a real patch and applies a
// dry-run patch to a copy only.
func newDynamicCluster(t *testing.T, objects ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	listKinds := map[schema.GroupVersionResource]string{}
	for _, a := range servedAPIs {
		gv, err := schema.ParseGroupVersion(a.groupVersion)
		require.NoError(t, err)
		listKinds[gv.WithResource(a.resource)] = a.kind + "List"
	}
	objs := make([]runtime.Object, 0, len(objects))
	for _, o := range objects {
		if o.GetResourceVersion() == "" {
			o.SetResourceVersion("1")
		}
		objs = append(objs, o)
	}
	c := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, objs...)
	c.PrependReactor("patch", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
		pa := a.(clienttesting.PatchActionImpl)
		obj, err := c.Tracker().Get(pa.GetResource(), pa.GetNamespace(), pa.GetName())
		if err != nil {
			return true, nil, err
		}
		data, err := json.Marshal(obj)
		if err != nil {
			return true, nil, err
		}
		patch, err := jsonpatch.DecodePatch(pa.GetPatch())
		if err != nil {
			return true, nil, err
		}
		out, err := patch.Apply(data)
		if err != nil {
			return true, nil, err
		}
		fresh := &unstructured.Unstructured{}
		if err := fresh.UnmarshalJSON(out); err != nil {
			return true, nil, err
		}
		if len(pa.GetPatchOptions().DryRun) > 0 {
			return true, fresh, nil
		}
		rv, _ := strconv.Atoi(fresh.GetResourceVersion())
		fresh.SetResourceVersion(strconv.Itoa(rv + 1))
		return true, fresh, c.Tracker().Update(pa.GetResource(), fresh, pa.GetNamespace())
	})
	return c
}

// crObject builds a custom resource from a manifest-shaped map.
func crObject(apiVersion, kind, namespace, name string, fields map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
	for k, v := range fields {
		u.Object[k] = v
	}
	u.SetNamespace(namespace)
	u.SetName(name)
	return u
}

func readyStatus(status, reason, message string) map[string]any {
	return map[string]any{
		"observedGeneration": int64(1),
		"conditions": []any{map[string]any{
			"type": "Ready", "status": status, "reason": reason, "message": message,
			"lastTransitionTime": "2026-11-25T08:00:00Z",
		}},
	}
}

// fluxFixtures is a small Flux install: a Git source feeding two
// Kustomizations, one depending on the other, and a HelmRelease built from
// a HelmRepository through its HelmChart.
func fluxFixtures() []*unstructured.Unstructured {
	git := crObject("source.toolkit.fluxcd.io/v1", "GitRepository", "flux-system", "flux-system", map[string]any{
		"spec": map[string]any{"url": "ssh://git@github.com/example/fleet", "interval": "1m", "ref": map[string]any{"branch": "main"}},
		"status": map[string]any{
			"conditions": readyStatus("True", "Succeeded", "stored artifact")["conditions"],
			"artifact":   map[string]any{"revision": "main@sha1:abc123", "digest": "sha256:def"},
		},
	})
	infra := crObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "infra", map[string]any{
		"spec":   map[string]any{"interval": "10m", "path": "./infra", "prune": true, "sourceRef": map[string]any{"kind": "GitRepository", "name": "flux-system"}},
		"status": readyStatus("True", "ReconciliationSucceeded", "Applied revision: main@sha1:abc123"),
	})
	apps := crObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", map[string]any{
		"metadata": map[string]any{"generation": int64(1)},
		"spec": map[string]any{
			"interval": "10m", "path": "./apps", "prune": true, "wait": true, "timeout": "5m",
			"sourceRef": map[string]any{"kind": "GitRepository", "name": "flux-system"},
			"dependsOn": []any{map[string]any{"name": "infra"}},
		},
		"status": map[string]any{
			"observedGeneration":  int64(1),
			"lastAppliedRevision": "main@sha1:abc123",
			"conditions":          readyStatus("False", "HealthCheckFailed", "timeout waiting for: [Deployment/payments/api]")["conditions"],
			"inventory": map[string]any{"entries": []any{
				map[string]any{"id": "payments_api_apps_Deployment", "v": "v1"},
				map[string]any{"id": "_payments__Namespace", "v": "v1"},
				// Not catalogued, so no edge may point at it.
				map[string]any{"id": "payments_settings__ConfigMap", "v": "v1"},
			}},
		},
	})
	apps.SetGeneration(1)
	repo := crObject("source.toolkit.fluxcd.io/v1", "HelmRepository", "flux-system", "podinfo", map[string]any{
		"spec":   map[string]any{"url": "https://stefanprodan.github.io/podinfo", "interval": "1h"},
		"status": readyStatus("True", "Succeeded", "stored"),
	})
	chart := crObject("source.toolkit.fluxcd.io/v1", "HelmChart", "flux-system", "payments-podinfo", map[string]any{
		"spec":   map[string]any{"chart": "podinfo", "version": "6.x", "sourceRef": map[string]any{"kind": "HelmRepository", "name": "podinfo"}},
		"status": readyStatus("True", "ChartPullSucceeded", "pulled"),
	})
	release := crObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "payments", "podinfo", map[string]any{
		"spec": map[string]any{
			"interval": "10m",
			"chart":    map[string]any{"spec": map[string]any{"chart": "podinfo", "version": "6.x", "sourceRef": map[string]any{"kind": "HelmRepository", "name": "podinfo", "namespace": "flux-system"}}},
		},
		"status": map[string]any{
			"helmChart":  "flux-system/payments-podinfo",
			"conditions": readyStatus("True", "UpgradeSucceeded", "ok")["conditions"],
			"history":    []any{map[string]any{"chartName": "podinfo", "chartVersion": "6.7.0", "appVersion": "6.7.0", "status": "deployed"}},
		},
	})
	return []*unstructured.Unstructured{git, infra, apps, repo, chart, release}
}

func fluxCluster() *fake.Clientset {
	helmLabels := map[string]string{"app": "podinfo", "helm.toolkit.fluxcd.io/name": "podinfo", "helm.toolkit.fluxcd.io/namespace": "payments"}
	return withAPIs(fake.NewClientset(
		namespaceFixture("flux-system"),
		namespaceFixture("payments"),
		deploymentFixture("payments", "api", map[string]string{"app": "api"}),
		deploymentFixture("payments", "podinfo", helmLabels),
	))
}

func mrnOf(t *testing.T, result *pluginsdk.DiscoveryResult, assetType, name string) string {
	t.Helper()
	a := findAsset(result, assetType, name)
	require.NotNil(t, a, "no %s asset %s", assetType, name)
	return *a.MRN
}

func TestDiscover_FluxProfile(t *testing.T) {
	s := &Source{client: fluxCluster(), dynamic: newDynamicCluster(t, fluxFixtures()...)}
	result, err := s.Discover(context.Background(), pluginsdk.RawConfig{"cluster_name": "prod", "profiles": []any{"flux"}})
	require.NoError(t, err)

	apps := findAsset(result, "Kustomization", "prod/flux-system/apps")
	require.NotNil(t, apps)
	assert.Equal(t, "Failed", apps.Metadata["status"])
	assert.Equal(t, "False", apps.Metadata["ready"])
	assert.Equal(t, "HealthCheckFailed", apps.Metadata["status_reason"])
	assert.Equal(t, "./apps", apps.Metadata["path"])
	assert.Equal(t, "GitRepository/flux-system/flux-system", apps.Metadata["source_ref"])
	assert.Equal(t, "flux-system/infra", apps.Metadata["depends_on"])
	assert.Equal(t, true, apps.Metadata["prune"])
	assert.Equal(t, true, apps.Metadata["wait"])
	assert.Equal(t, "5m", apps.Metadata["timeout"])
	assert.Equal(t, 3, apps.Metadata["inventory_size"])
	assert.Equal(t, "main@sha1:abc123", apps.Metadata["last_applied_revision"])
	assert.Equal(t, "kustomize.toolkit.fluxcd.io/v1", apps.Metadata["api_version"])
	assert.Equal(t, []string{"Kubernetes"}, apps.Providers)

	git := findAsset(result, "GitRepository", "prod/flux-system/flux-system")
	require.NotNil(t, git)
	assert.Equal(t, "branch:main", git.Metadata["ref"])
	assert.Equal(t, "main@sha1:abc123", git.Metadata["artifact_revision"])

	release := findAsset(result, "HelmRelease", "prod/payments/podinfo")
	require.NotNil(t, release)
	assert.Equal(t, "podinfo", release.Metadata["chart"])
	assert.Equal(t, "6.7.0", release.Metadata["installed_chart_version"])
	assert.Equal(t, "deployed", release.Metadata["release_status"])

	gitMRN := mrnOf(t, result, "GitRepository", "prod/flux-system/flux-system")
	appsMRN := mrnOf(t, result, "Kustomization", "prod/flux-system/apps")
	infraMRN := mrnOf(t, result, "Kustomization", "prod/flux-system/infra")
	repoMRN := mrnOf(t, result, "HelmRepository", "prod/flux-system/podinfo")
	chartMRN := mrnOf(t, result, "HelmChart", "prod/flux-system/payments-podinfo")
	releaseMRN := mrnOf(t, result, "HelmRelease", "prod/payments/podinfo")
	// The workload MRNs are the typed discovery's own, so the edges join
	// the Flux objects to the Deployment and Namespace assets.
	apiMRN := mrnOf(t, result, "Deployment", "prod/payments/api")
	podinfoMRN := mrnOf(t, result, "Deployment", "prod/payments/podinfo")
	nsMRN := mrnOf(t, result, "Namespace", "prod/payments")

	assert.True(t, hasEdge(result, gitMRN, appsMRN, "FEEDS"))
	assert.True(t, hasEdge(result, gitMRN, infraMRN, "FEEDS"))
	assert.True(t, hasEdge(result, infraMRN, appsMRN, "DEPENDS_ON"))
	assert.True(t, hasEdge(result, appsMRN, apiMRN, "DEPLOYS"))
	assert.True(t, hasEdge(result, appsMRN, nsMRN, "DEPLOYS"))
	assert.True(t, hasEdge(result, repoMRN, chartMRN, "FEEDS"))
	assert.True(t, hasEdge(result, chartMRN, releaseMRN, "FEEDS"))
	assert.True(t, hasEdge(result, releaseMRN, podinfoMRN, "DEPLOYS"))

	mrns := map[string]bool{}
	for _, a := range result.Assets {
		mrns[*a.MRN] = true
	}
	seen := map[string]bool{}
	for _, e := range result.Lineage {
		assert.True(t, mrns[e.Source] && mrns[e.Target], "edge %s -> %s points outside the catalogue", e.Source, e.Target)
		key := e.Source + e.Target + e.Type
		assert.False(t, seen[key], "edge %s -> %s %s is repeated", e.Source, e.Target, e.Type)
		seen[key] = true
	}
}

func TestDiscover_FluxProfileMatchesTypedMRNs(t *testing.T) {
	// The same Deployment discovered by the typed discovery alone must have
	// the MRN the Flux edge points at, zone included.
	config := pluginsdk.RawConfig{"cluster_name": "prod", "zone": "eu", "profiles": []any{"flux"}}
	s := &Source{client: fluxCluster(), dynamic: newDynamicCluster(t, fluxFixtures()...)}
	result, err := s.Discover(context.Background(), config)
	require.NoError(t, err)

	plain := discover(t, pluginsdk.RawConfig{"cluster_name": "prod", "zone": "eu"}, deploymentFixture("payments", "api", map[string]string{"app": "api"}), namespaceFixture("payments"))
	apiMRN := mrnOf(t, plain, "Deployment", "prod/payments/api")
	assert.True(t, hasEdge(result, mrnOf(t, result, "Kustomization", "prod/flux-system/apps"), apiMRN, "DEPLOYS"))
}

func TestDiscover_GenericResources(t *testing.T) {
	widget := crObject("example.com/v1", "Widget", "payments", "orders", map[string]any{
		"metadata": map[string]any{"uid": "widget-uid"},
		"spec":     map[string]any{"suspend": true},
		"status": map[string]any{
			"observedGeneration": int64(1),
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "Unknown", "reason": "Progressing"},
				map[string]any{"type": "Reconciling", "status": "True", "reason": "Progressing", "message": "rolling out"},
			},
		},
	})
	widget.SetGeneration(2)
	gadget := crObject("example.com/v1", "Gadget", "", "shared", nil)

	dep := deploymentFixture("payments", "orders", map[string]string{"app": "orders"})
	dep.OwnerReferences = []metav1.OwnerReference{{APIVersion: "example.com/v1", Kind: "Widget", Name: "orders", UID: "widget-uid"}}
	client := withAPIs(fake.NewClientset(namespaceFixture("payments"), dep))
	s := &Source{client: client, dynamic: newDynamicCluster(t, widget, gadget)}
	result, err := s.Discover(context.Background(), pluginsdk.RawConfig{
		"cluster_name": "prod",
		"resources": []any{
			map[string]any{"group": "example.com", "kind": "Widget"},
			map[string]any{"group": "example.com", "resource": "gadgets", "asset_type": "Gadget Thing"},
			// Not served: skipped, not an error.
			map[string]any{"group": "missing.example.com", "kind": "Nothing"},
		},
	})
	require.NoError(t, err)

	w := findAsset(result, "Widget", "prod/payments/orders")
	require.NotNil(t, w)
	assert.Equal(t, "InProgress", w.Metadata["status"])
	assert.Equal(t, "ObservedGenerationStale", w.Metadata["status_reason"])
	assert.Equal(t, true, w.Metadata["reconciling"])
	assert.Equal(t, true, w.Metadata["suspended"])
	assert.Equal(t, int64(2), w.Metadata["generation"])
	assert.Equal(t, int64(1), w.Metadata["observed_generation"])
	assert.Equal(t, "payments", w.Metadata["namespace"])

	g := findAsset(result, "Gadget Thing", "prod/shared")
	require.NotNil(t, g, "a cluster-scoped type is named like a namespace, under the cluster")
	assert.Nil(t, g.Metadata["namespace"])

	widgetMRN := mrnOf(t, result, "Widget", "prod/payments/orders")
	assert.True(t, hasEdge(result, widgetMRN, mrnOf(t, result, "Deployment", "prod/payments/orders"), "CONTAINS"), "owner references link the custom resource to what it owns")
	assert.True(t, hasEdge(result, mrnOf(t, result, "Namespace", "prod/payments"), widgetMRN, "CONTAINS"))
}

func TestHealthOf(t *testing.T) {
	cond := func(typ, status, reason string) map[string]any {
		return map[string]any{"type": typ, "status": status, "reason": reason, "lastTransitionTime": "2026-11-25T08:00:00Z"}
	}
	obj := func(generation, observed int64, conds ...map[string]any) *unstructured.Unstructured {
		items := make([]any, 0, len(conds))
		for _, c := range conds {
			items = append(items, c)
		}
		u := crObject("example.com/v1", "Widget", "ns", "w", map[string]any{
			"status": map[string]any{"observedGeneration": observed, "conditions": items},
		})
		u.SetGeneration(generation)
		return u
	}
	terminating := obj(1, 1, cond("Ready", "True", "Ok"))
	now := metav1.NewTime(time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC))
	terminating.SetDeletionTimestamp(&now)

	tests := []struct {
		name              string
		obj               *unstructured.Unstructured
		status, condition string
		reason            string
	}{
		{"ready", obj(1, 1, cond("Ready", "True", "Ok")), statusCurrent, "", "Ok"},
		{"no conditions", obj(1, 1), statusCurrent, "", ""},
		{"ready false", obj(1, 1, cond("Ready", "False", "BuildFailed")), statusFailed, condNotReady, "BuildFailed"},
		{"stalled wins over ready", obj(1, 1, cond("Ready", "False", "BuildFailed"), cond("Stalled", "True", "InvalidPath")), statusFailed, condStalled, "InvalidPath"},
		{"stale generation", obj(2, 1, cond("Ready", "True", "Ok")), statusInProgress, condStuckInProgress, "ObservedGenerationStale"},
		{"reconciling", obj(1, 1, cond("Ready", "Unknown", "Progressing"), cond("Reconciling", "True", "Progressing")), statusInProgress, condStuckInProgress, "Progressing"},
		{"ready unknown", obj(1, 1, cond("Ready", "Unknown", "Waiting")), statusInProgress, condStuckInProgress, "Waiting"},
		{"terminating", terminating, statusTerminating, condStuckTerminating, "Terminating"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := healthOf(tc.obj)
			assert.Equal(t, tc.status, h.status)
			assert.Equal(t, tc.condition, h.condition)
			assert.Equal(t, tc.reason, h.reason)
		})
	}
}

func TestParseInventoryID(t *testing.T) {
	tests := []struct {
		id                    string
		ns, name, group, kind string
		ok                    bool
	}{
		{"payments_api_apps_Deployment", "payments", "api", "apps", "Deployment", true},
		{"payments_api__Service", "payments", "api", "", "Service", true},
		{"_payments__Namespace", "", "payments", "", "Namespace", true},
		{"_system__controller_rbac.authorization.k8s.io_ClusterRole", "", "system:controller", "rbac.authorization.k8s.io", "ClusterRole", true},
		{"garbage", "", "", "", "", false},
	}
	for _, tc := range tests {
		ns, name, group, kind, ok := parseInventoryID(tc.id)
		assert.Equal(t, tc.ok, ok, tc.id)
		if tc.ok {
			assert.Equal(t, []string{tc.ns, tc.name, tc.group, tc.kind}, []string{ns, name, group, kind}, tc.id)
		}
	}
}

func TestValidate_CustomResources(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"profiles": []any{"argo"}})
	assert.ErrorContains(t, err, `"argo" is not a built-in profile`)

	_, err = s.Validate(pluginsdk.RawConfig{"resources": []any{map[string]any{"group": "serving.knative.dev", "kind": "Service"}}})
	assert.ErrorContains(t, err, "set asset_type")

	_, err = s.Validate(pluginsdk.RawConfig{"resources": []any{map[string]any{"group": "example.com", "kind": "Widget", "resource": "widgets"}}})
	assert.ErrorContains(t, err, "exactly one of kind and resource")

	// Custom resources alone are something to discover.
	_, err = s.Validate(pluginsdk.RawConfig{
		"profiles":             []any{"flux"},
		"discover_namespaces":  false,
		"discover_services":    false,
		"discover_deployments": false, "discover_statefulsets": false, "discover_cronjobs": false,
	})
	assert.NoError(t, err)
}
