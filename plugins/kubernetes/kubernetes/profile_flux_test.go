package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

var kustomizationGVR = schema.GroupVersionResource{Group: fluxKustomizeGroup, Version: "v1", Resource: "kustomizations"}

// fluxEngine is a tool engine with the flux profile enabled over the
// fixtures, and the typed client holding objects such as events.
func fluxEngine(t *testing.T, config ToolsConfig, typed []runtime.Object, objs ...*unstructured.Unstructured) (*ToolEngine, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	c := withAPIs(newCluster(t, typed...))
	dyn := newDynamicCluster(t, objs...)
	e := engine(t, c, config).WithCustomResources(NewCustomResources(dyn, c.Discovery(), nil, []string{"flux"}))
	return e, dyn
}

func dynamicWrites(c *dynamicfake.FakeDynamicClient) int {
	n := 0
	for _, a := range c.Actions() {
		if pa, ok := a.(clienttesting.PatchActionImpl); ok && len(pa.GetPatchOptions().DryRun) == 0 {
			n++
		}
	}
	return n
}

func planAndExecuteDynamic(t *testing.T, dyn *dynamicfake.FakeDynamicClient, e *ToolEngine, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	ctx := context.Background()
	writes := dynamicWrites(dyn)
	plan, err := e.Plan(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, writes, dynamicWrites(dyn), "a plan must persist nothing")
	require.NotEmpty(t, plan.Precondition)
	req.Precondition = plan.Precondition
	result, err := e.Execute(ctx, req)
	require.NoError(t, err)
	return plan, result
}

func getKustomization(t *testing.T, dyn *dynamicfake.FakeDynamicClient, ns, name string) *unstructured.Unstructured {
	t.Helper()
	u, err := dyn.Resource(kustomizationGVR).Namespace(ns).Get(context.Background(), name, metav1.GetOptions{})
	require.NoError(t, err)
	return u
}

func fluxParams(kind, ns, name string) map[string]any {
	return map[string]any{"kind": kind, "namespace": ns, "name": name}
}

func TestFluxSuspendAndResume(t *testing.T) {
	e, dyn := fluxEngine(t, ToolsConfig{}, nil, fluxFixtures()...)

	plan, result := planAndExecuteDynamic(t, dyn, e, request(toolFluxSuspend, fluxParams("kustomization", "flux-system", "apps")))
	assert.Equal(t, pluginsdk.TargetKind("flux/kustomization"), plan.TargetKind)
	assert.Equal(t, "kustomization/flux-system/apps", plan.Target)
	assert.Contains(t, plan.Diff, "+ spec.suspend: true")
	assert.Contains(t, plan.Diff, `+ metadata.annotations["marmot.io/origin"]: "task_run:42"`)

	u := getKustomization(t, dyn, "flux-system", "apps")
	suspended, _, _ := unstructured.NestedBool(u.Object, "spec", "suspend")
	assert.True(t, suspended)
	assert.Equal(t, "user:alice", u.GetAnnotations()[annotationActor])

	require.NotNil(t, result.Undo)
	assert.Equal(t, toolFluxResume, result.Undo.Tool)
	assert.Equal(t, fluxParams("kustomization", "flux-system", "apps"), result.Undo.Params)

	_, err := e.Plan(context.Background(), request(toolFluxSuspend, fluxParams("kustomization", "flux-system", "apps")))
	assert.ErrorContains(t, err, "already suspended")

	plan, result = planAndExecuteDynamic(t, dyn, e, request(toolFluxResume, fluxParams("kustomization", "flux-system", "apps")))
	assert.Contains(t, plan.Warnings[0], "last revision applied was main@sha1:abc123")
	u = getKustomization(t, dyn, "flux-system", "apps")
	suspended, _, _ = unstructured.NestedBool(u.Object, "spec", "suspend")
	assert.False(t, suspended)
	assert.Equal(t, "2026-11-25T09:00:00Z", u.GetAnnotations()[fluxRequestedAt], "resume asks for a reconcile, as flux resume does")
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolFluxSuspend, result.Undo.Tool)
}

func TestFluxReconcile(t *testing.T) {
	e, dyn := fluxEngine(t, ToolsConfig{}, nil, fluxFixtures()...)

	plan, result := planAndExecuteDynamic(t, dyn, e, request(toolFluxReconcile, fluxParams("helmrelease", "payments", "podinfo")))
	assert.Equal(t, pluginsdk.TargetKind("flux/helmrelease"), plan.TargetKind)
	assert.Nil(t, result.Undo)
	u, err := dyn.Resource(schema.GroupVersionResource{Group: fluxHelmGroup, Version: "v2", Resource: "helmreleases"}).
		Namespace("payments").Get(context.Background(), "podinfo", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "2026-11-25T09:00:00Z", u.GetAnnotations()[fluxRequestedAt])
	assert.Equal(t, "task_run:42", u.GetAnnotations()[annotationOrigin])
	_, hasSuspend, _ := unstructured.NestedBool(u.Object, "spec", "suspend")
	assert.False(t, hasSuspend, "reconcile changes no spec")

	// The source served at a non-preferred version is found too.
	oci := crObject("source.toolkit.fluxcd.io/v1beta2", "OCIRepository", "flux-system", "manifests", map[string]any{"spec": map[string]any{"suspend": true}})
	e, _ = fluxEngine(t, ToolsConfig{}, nil, oci)
	_, err = e.Plan(context.Background(), request(toolFluxReconcile, fluxParams("ocirepository", "flux-system", "manifests")))
	assert.ErrorContains(t, err, "is suspended")
}

func TestFluxToolsRefusals(t *testing.T) {
	ctx := context.Background()
	req := request(toolFluxSuspend, fluxParams("kustomization", "flux-system", "apps"))

	// Without the profile, the tools exist in the manifest but do nothing.
	c := withAPIs(newCluster(t))
	_, err := engine(t, c, ToolsConfig{}).Plan(ctx, req)
	assert.ErrorIs(t, err, ErrOutOfScope)
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(err)))

	e, _ := fluxEngine(t, ToolsConfig{Namespaces: []string{"payments"}}, nil, fluxFixtures()...)
	_, err = e.Plan(ctx, req)
	assert.ErrorIs(t, err, ErrOutOfScope)

	e, _ = fluxEngine(t, ToolsConfig{Selector: "marmot.io/tools=enabled"}, nil, fluxFixtures()...)
	_, err = e.Plan(ctx, req)
	assert.ErrorIs(t, err, ErrOutOfScope)

	e, _ = fluxEngine(t, ToolsConfig{}, nil, fluxFixtures()...)
	_, err = e.Plan(ctx, request(toolFluxSuspend, fluxParams("kustomization", "flux-system", "missing")))
	assert.Equal(t, codes.NotFound, status.Code(wireError(err)))
}

func TestFluxToolsActOnFluxManagedObjects(t *testing.T) {
	// A Kustomization applied by its parent carries the parent's labels,
	// which the plugin's own tools refuse; Flux's tools are how Flux is
	// operated, so they act and warn instead.
	child := fluxFixtures()[2]
	child.SetLabels(map[string]string{"kustomize.toolkit.fluxcd.io/name": "flux-system", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"})
	e, dyn := fluxEngine(t, ToolsConfig{}, nil, child)
	plan, _ := planAndExecuteDynamic(t, dyn, e, request(toolFluxSuspend, fluxParams("kustomization", "flux-system", "apps")))
	assert.Contains(t, plan.Warnings, "Kustomization flux-system/flux-system applies this object from Git; if Git sets spec.suspend, its next reconcile reverts this")
}

func TestFluxStaleRefused(t *testing.T) {
	e, dyn := fluxEngine(t, ToolsConfig{}, nil, fluxFixtures()...)
	ctx := context.Background()
	req := request(toolFluxSuspend, fluxParams("kustomization", "flux-system", "apps"))
	plan, err := e.Plan(ctx, req)
	require.NoError(t, err)

	u := getKustomization(t, dyn, "flux-system", "apps")
	u.SetResourceVersion("7")
	require.NoError(t, unstructured.SetNestedField(u.Object, "1h", "spec", "interval"))
	require.NoError(t, dyn.Tracker().Update(kustomizationGVR, u, "flux-system"))

	req.Precondition = plan.Precondition
	_, err = e.Execute(ctx, req)
	assert.ErrorIs(t, err, ErrStale)
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(err)))
}

func TestFluxStatus(t *testing.T) {
	event := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: "flux-system", Name: "apps.1"},
		InvolvedObject: corev1.ObjectReference{Kind: "Kustomization", Name: "apps", Namespace: "flux-system"},
		Type:           "Warning", Reason: "HealthCheckFailed", Count: 2,
		Message:       "timeout waiting for: [Deployment/payments/api]\x1b[31m",
		LastTimestamp: metav1.NewTime(time.Date(2026, 11, 25, 8, 55, 0, 0, time.UTC)),
	}
	other := event.DeepCopy()
	other.Name, other.InvolvedObject.Name = "infra.1", "infra"
	e, _ := fluxEngine(t, ToolsConfig{}, []runtime.Object{event, other}, fluxFixtures()...)

	result, err := e.Execute(context.Background(), request(toolFluxStatus, fluxParams("kustomization", "flux-system", "apps")))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	assert.Equal(t, "kustomization/flux-system/apps is Failed", result.Summary)

	var out fluxStatus
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.Equal(t, "Failed", out.Status)
	assert.Equal(t, "main@sha1:abc123", out.Revisions.LastApplied)
	assert.Equal(t, "GitRepository/flux-system/flux-system", out.SourceRef)
	assert.Equal(t, []string{"flux-system/infra"}, out.DependsOn)
	require.Len(t, out.Conditions, 1)
	assert.Equal(t, "HealthCheckFailed", out.Conditions[0].Reason)
	require.Len(t, out.Events, 1, "only the object's own events")
	assert.Equal(t, "timeout waiting for: [Deployment/payments/api][31m", out.Events[0].Message, "control characters are stripped")
	assert.Equal(t, int32(2), out.Events[0].Count)
}

func TestProfileToolsInManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	for _, name := range []string{toolFluxReconcile, toolFluxSuspend, toolFluxResume, toolFluxStatus, toolFluxList} {
		assert.NotNil(t, profileForTool(name), name)
	}
	assert.True(t, isRead(toolFluxStatus))
	assert.True(t, isRead(toolFluxList))
	assert.False(t, isRead(toolFluxSuspend))
}

// A source whose config names no profile still has Flux's tools when the
// cluster serves Flux's types, as a built-in source's form never sets one.
func TestFluxProfileDetected(t *testing.T) {
	ctx := context.Background()
	s := &Source{client: fluxCluster(), dynamic: newDynamicCluster(t, fluxFixtures()...)}
	result, err := s.ExecuteTool(ctx, pluginsdk.RawConfig{}, request(toolFluxStatus, fluxParams("kustomization", "flux-system", "apps")))
	require.NoError(t, err)
	assert.Equal(t, "kustomization/flux-system/apps is Failed", result.Summary)

	// Writes are detected too; which a run may call is the tools policy's.
	c := withAPIs(newCluster(t))
	dyn := newDynamicCluster(t, fluxFixtures()...)
	e := engine(t, c, ToolsConfig{}).WithCustomResources(NewCustomResources(dyn, c.Discovery(), nil, nil).DetectProfiles())
	planAndExecuteDynamic(t, dyn, e, request(toolFluxSuspend, fluxParams("kustomization", "flux-system", "apps")))
}

func TestFluxToolsMessages(t *testing.T) {
	ctx := context.Background()
	req := request(toolFluxStatus, fluxParams("kustomization", "flux-system", "apps"))

	// Not turned on: no detection and no profile configured.
	c := newCluster(t)
	_, err := engine(t, c, ToolsConfig{}).Execute(ctx, req)
	assert.ErrorIs(t, err, ErrOutOfScope)
	assert.Equal(t, "Flux tools aren't turned on for this source: turn them on in its Tools section", err.Error())
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(err)))

	// Detected as absent: the cluster serves none of Flux's types.
	e := engine(t, c, ToolsConfig{}).WithCustomResources(NewCustomResources(newDynamicCluster(t), c.Discovery(), nil, nil).DetectProfiles())
	_, err = e.Execute(ctx, req)
	assert.ErrorIs(t, err, ErrNotInstalled)
	assert.Equal(t, "Flux isn't installed on this cluster: the API server serves none of its resource types", err.Error())
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(err)))
	_, err = e.Execute(ctx, request(toolFluxList, map[string]any{}))
	assert.ErrorIs(t, err, ErrNotInstalled)
}

func fluxListOf(t *testing.T, e *ToolEngine, params map[string]any) (*pluginsdk.ToolResult, fluxList) {
	t.Helper()
	result, err := e.Execute(context.Background(), request(toolFluxList, params))
	require.NoError(t, err)
	var out fluxList
	require.NoError(t, json.Unmarshal(result.Output, &out))
	return result, out
}

func TestFluxList(t *testing.T) {
	objs := fluxFixtures()
	suspended := crObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "payments", "jobs", map[string]any{
		"spec":   map[string]any{"suspend": true},
		"status": readyStatus("True", "ReconciliationSucceeded", "Applied revision: main@sha1:abc123"),
	})
	system := crObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "kube-system", "hidden", map[string]any{
		"status": readyStatus("False", "BuildFailed", "kustomize build failed"),
	})
	objs = append(objs, suspended, system)
	e, _ := fluxEngine(t, ToolsConfig{}, nil, objs...)

	// By default, cluster-wide, only what needs attention, failing first;
	// kube-system is outside the default tools scope.
	result, out := fluxListOf(t, e, map[string]any{})
	assert.True(t, result.Untrusted)
	assert.Equal(t, pluginsdk.TargetKind("kubernetes/cluster"), result.TargetKind)
	assert.Equal(t, "2 of 7 Flux objects in the cluster are not Ready or are suspended", result.Summary)
	require.Len(t, out.Objects, 2)
	assert.Equal(t, fluxListItem{
		Kind: "Kustomization", Namespace: "flux-system", Name: "apps", Status: "Failed",
		Reason: "HealthCheckFailed", Message: "timeout waiting for: [Deployment/payments/api]",
		Since: out.Objects[0].Since, Revision: "main@sha1:abc123",
	}, out.Objects[0])
	require.NotNil(t, out.Objects[0].Since)
	assert.Equal(t, "jobs", out.Objects[1].Name)
	assert.True(t, out.Objects[1].Suspended)

	// One namespace, and every object in it.
	result, out = fluxListOf(t, e, map[string]any{"namespace": "payments", "include_ready": true})
	assert.Equal(t, "namespace/payments", result.Target)
	assert.Equal(t, "2 Flux objects in namespace payments", result.Summary)
	assert.Len(t, out.Objects, 2)

	// One kind.
	_, out = fluxListOf(t, e, map[string]any{"kind": "gitrepository", "include_ready": true})
	require.Len(t, out.Objects, 1)
	assert.Equal(t, "GitRepository", out.Objects[0].Kind)
	assert.Equal(t, "main@sha1:abc123", out.Objects[0].Revision, "a source's revision is its artifact's")

	// The tools scope bounds the list and refuses a namespace outside it.
	e, _ = fluxEngine(t, ToolsConfig{Namespaces: []string{"payments"}}, nil, objs...)
	_, out = fluxListOf(t, e, map[string]any{"include_ready": true})
	assert.Equal(t, 2, out.Scanned)
	_, err := e.Execute(context.Background(), request(toolFluxList, map[string]any{"namespace": "flux-system"}))
	assert.ErrorIs(t, err, ErrOutOfScope)
}

// A role in the tools' namespaces is enough to list them: nothing outside is asked for.
func TestFluxListReadsOnlyTheToolsNamespaces(t *testing.T) {
	forbidOthers := func(dyn *dynamicfake.FakeDynamicClient, allowed ...string) *[]string {
		var asked []string
		dyn.PrependReactor("list", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
			asked = append(asked, a.GetNamespace())
			if !slices.Contains(allowed, a.GetNamespace()) {
				return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("no role there"))
			}
			return false, nil, nil
		})
		return &asked
	}

	e, dyn := fluxEngine(t, ToolsConfig{Namespaces: []string{"payments", "flux-system", "payments"}}, nil, fluxFixtures()...)
	asked := forbidOthers(dyn, "payments", "flux-system")
	result, all := fluxListOf(t, e, map[string]any{"include_ready": true})
	assert.NotContains(t, *asked, metav1.NamespaceAll)
	assert.Equal(t, pluginsdk.TargetKind("kubernetes/cluster"), result.TargetKind)
	assert.Contains(t, result.Summary, "in the namespaces in tools.namespaces")
	_, payments := fluxListOf(t, e, map[string]any{"include_ready": true, "namespace": "payments"})
	_, system := fluxListOf(t, e, map[string]any{"include_ready": true, "namespace": "flux-system"})
	assert.NotZero(t, payments.Scanned)
	assert.NotZero(t, system.Scanned)
	assert.Equal(t, payments.Scanned+system.Scanned, all.Scanned, "each namespace is counted once")

	// With no namespaces set the tools may read all of them, which a role in one does not allow.
	e, dyn = fluxEngine(t, ToolsConfig{}, nil, fluxFixtures()...)
	forbidOthers(dyn, "payments")
	_, err := e.Execute(context.Background(), request(toolFluxList, map[string]any{}))
	require.Error(t, err)
	assert.True(t, apierrors.IsForbidden(err))
	assert.Contains(t, err.Error(), "tools.namespaces is set")
	_, one := fluxListOf(t, e, map[string]any{"namespace": "payments", "include_ready": true})
	assert.Equal(t, payments.Scanned, one.Scanned)
}

// startResourceWatch is startWatch with the flux profile and the generic
// Widget type enabled.
func startResourceWatch(t *testing.T, params map[string]any, objs ...*unstructured.Unstructured) (*TriggerWatch, *recorder) {
	t.Helper()
	c := withAPIs(newCluster(t))
	cr := NewCustomResources(newDynamicCluster(t, objs...), c.Discovery(),
		[]ResourceType{{Group: "example.com", Kind: "Widget"}}, []string{"flux"})
	r := &recorder{t: t}
	w, err := NewTriggerWatch(c, ToolsConfig{}, triggerResourceNotReady, params, r.emit(triggerResourceNotReady), WithWatchCustomResources(cr))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	require.NoError(t, w.checkAccess(ctx))
	require.NoError(t, w.start(ctx))
	return w, r
}

func TestResourceNotReady(t *testing.T) {
	widget := crObject("example.com/v1", "Widget", "payments", "orders", map[string]any{"status": readyStatus("False", "Degraded", "disk full")})
	suspended := crObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "paused", map[string]any{
		"spec": map[string]any{"suspend": true}, "status": readyStatus("False", "BuildFailed", "broken"),
	})
	objs := append(fluxFixtures(), widget, suspended)
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)

	w, r := startResourceWatch(t, map[string]any{"for_minutes": 30}, objs...)
	got := eventually(t, w, r, at, 2)
	require.Len(t, got, 2, "the suspended Kustomization is left out")
	byName := map[string]pluginsdk.TriggerEvent{}
	for _, ev := range got {
		byName[ev.Target.Name] = ev
	}

	apps := byName["apps"]
	assert.Equal(t, pluginsdk.TargetKind("flux/kustomization"), apps.Target.Kind)
	assert.Equal(t, "flux-system", apps.Target.Namespace)
	assert.Equal(t, condNotReady, apps.Facts["condition"])
	assert.Equal(t, "HealthCheckFailed", apps.Facts["reason"])
	assert.Equal(t, "Kustomization", apps.Facts["kind"])
	assert.Equal(t, fluxKustomizeGroup, apps.Facts["api_group"])
	// It has been failing since the condition's own transition, an hour
	// before the first look, so for_minutes is already met.
	assert.Equal(t, "2026-11-25T08:00:00Z", apps.Facts["since"])
	assert.Equal(t, "timeout waiting for: [Deployment/payments/api]", apps.Detail)

	orders := byName["orders"]
	assert.Equal(t, kindCustomResource, orders.Target.Kind)
	assert.Equal(t, "Widget", orders.Facts["kind"])

	// Each fires once while it holds.
	require.NoError(t, w.evaluate(at.Add(time.Minute)))
	assert.Empty(t, r.take())
}

func TestResourceNotReadyFilters(t *testing.T) {
	widget := crObject("example.com/v1", "Widget", "payments", "orders", map[string]any{"status": readyStatus("False", "Degraded", "disk full")})
	suspended := crObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "paused", map[string]any{
		"spec": map[string]any{"suspend": true}, "status": readyStatus("False", "BuildFailed", "broken"),
	})
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)

	w, r := startResourceWatch(t, map[string]any{"kinds": []any{"Kustomization"}, "ignore_reasons": []any{"HealthCheckFailed"}, "include_suspended": true},
		append(fluxFixtures(), widget, suspended)...)
	got := eventually(t, w, r, at, 1)
	require.Len(t, got, 1)
	assert.Equal(t, "paused", got[0].Target.Name)
	assert.Equal(t, true, got[0].Facts["suspended"])

	c := withAPIs(newCluster(t))
	cr := NewCustomResources(newDynamicCluster(t), c.Discovery(), nil, []string{"flux"})
	_, err := NewTriggerWatch(c, ToolsConfig{}, triggerResourceNotReady, map[string]any{"kinds": []any{"Widget"}}, func(pluginsdk.TriggerEvent) error { return nil }, WithWatchCustomResources(cr))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	_, err = NewTriggerWatch(c, ToolsConfig{}, triggerResourceNotReady, nil, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Equal(t, codes.InvalidArgument, status.Code(err), "without resources or profiles there is nothing to watch")
}
