package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

func ago(d time.Duration) metav1.Time { return metav1.NewTime(testNow.Add(-d)) }

func unhealthyOf(t *testing.T, c *fake.Clientset, config ToolsConfig, params map[string]any) unhealthyList {
	t.Helper()
	result, err := engine(t, c, config).Execute(context.Background(), request(toolListUnhealthy, params))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var out unhealthyList
	require.NoError(t, json.Unmarshal(result.Output, &out))
	return out
}

// said is each item as kind/namespace/name condition reason since.
func said(l unhealthyList) []string {
	out := []string{}
	for _, i := range l.Unhealthy {
		since := "-"
		if i.Since != nil {
			since = testNow.Sub(*i.Since).String()
		}
		out = append(out, strings.Join([]string{i.Kind + "/" + i.Namespace + "/" + i.Name, i.Condition, i.Reason, since}, " "))
	}
	return out
}

// madePod is a pod as a deployment's replica set makes it, with one container in the state given.
func madePod(deploy string, status corev1.ContainerStatus) *corev1.Pod {
	p := healthyPod("payments", deploy, "a")
	p.Labels["pod-template-hash"] = "abc12"
	p.Spec.RestartPolicy = corev1.RestartPolicyAlways
	status.Name = "app"
	p.Status.ContainerStatuses = []corev1.ContainerStatus{status}
	return p
}

func stopped(reason string, code int32, ran, since time.Duration) *corev1.ContainerStateTerminated {
	return &corev1.ContainerStateTerminated{Reason: reason, ExitCode: code, StartedAt: ago(since + ran), FinishedAt: ago(since)}
}

func waitingFor(reason string) corev1.ContainerState {
	return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}
}

func runningFor(d time.Duration) corev1.ContainerState {
	return corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: ago(d)}}
}

func TestUnhealthyContainers(t *testing.T) {
	for name, tc := range map[string]struct {
		status corev1.ContainerStatus
		want   []string
	}{
		"up":                      {corev1.ContainerStatus{State: runningFor(time.Hour)}, nil},
		"starting":                {corev1.ContainerStatus{State: waitingFor("ContainerCreating")}, nil},
		"up and not ready":        {corev1.ContainerStatus{State: runningFor(time.Minute)}, nil},
		"kept from starting":      {corev1.ContainerStatus{RestartCount: 4, State: waitingFor("CrashLoopBackOff"), LastTerminationState: corev1.ContainerState{Terminated: stopped("Error", 1, time.Second, time.Minute)}}, []string{"crash_looping CrashLoopBackOff -"}},
		"up between two crashes":  {corev1.ContainerStatus{RestartCount: 4, State: runningFor(5 * time.Second), LastTerminationState: corev1.ContainerState{Terminated: stopped("Error", 1, time.Second, time.Minute)}}, []string{"crash_looping CrashLoopBackOff -"}},
		"just stopped again":      {corev1.ContainerStatus{RestartCount: 4, State: corev1.ContainerState{Terminated: stopped("Completed", 0, time.Second, 0)}}, []string{"crash_looping CrashLoopBackOff -"}},
		"up for ten minutes":      {corev1.ContainerStatus{RestartCount: 4, State: runningFor(10 * time.Minute), LastTerminationState: corev1.ContainerState{Terminated: stopped("Error", 1, time.Second, 11*time.Minute)}}, nil},
		"stopped after days":      {corev1.ContainerStatus{RestartCount: 9, State: runningFor(5 * time.Second), LastTerminationState: corev1.ContainerState{Terminated: stopped("Error", 1, 72*time.Hour, time.Minute)}}, nil},
		"stopped once":            {corev1.ContainerStatus{RestartCount: 1, State: runningFor(5 * time.Second), LastTerminationState: corev1.ContainerState{Terminated: stopped("Error", 1, time.Second, time.Minute)}}, nil},
		"no image":                {corev1.ContainerStatus{State: waitingFor("ErrImagePull")}, []string{"image_pull_failing ErrImagePull -"}},
		"no image, waiting":       {corev1.ContainerStatus{State: waitingFor("ImagePullBackOff")}, []string{"image_pull_failing ImagePullBackOff -"}},
		"out of memory and down":  {corev1.ContainerStatus{State: corev1.ContainerState{Terminated: stopped("OOMKilled", 137, time.Hour, time.Second)}}, []string{"oom_killed OOMKilled 1s"}},
		"out of memory, up again": {corev1.ContainerStatus{RestartCount: 1, State: runningFor(time.Second), LastTerminationState: corev1.ContainerState{Terminated: stopped("OOMKilled", 137, time.Hour, time.Minute)}}, nil},
		"out of memory in a loop": {corev1.ContainerStatus{RestartCount: 3, State: waitingFor("CrashLoopBackOff"), LastTerminationState: corev1.ContainerState{Terminated: stopped("OOMKilled", 137, time.Second, time.Minute)}}, []string{"crash_looping CrashLoopBackOff -", "oom_killed OOMKilled 1m0s"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := said(unhealthyOf(t, newCluster(t, deployment("payments", "api", 1), madePod("api", tc.status)), ToolsConfig{}, nil))
			want := []string{}
			for _, w := range tc.want {
				want = append(want, "deployment/payments/api "+w)
			}
			assert.Equal(t, want, got)
		})
	}
}

func TestUnhealthyLeavesOutWhatIsDone(t *testing.T) {
	loop := corev1.ContainerStatus{RestartCount: 3, State: waitingFor("CrashLoopBackOff")}
	// An init container that failed twice and then did its work
	prepared := madePod("prepared", corev1.ContainerStatus{State: runningFor(time.Hour)})
	prepared.Status.InitContainerStatuses = []corev1.ContainerStatus{{RestartCount: 2, State: corev1.ContainerState{Terminated: stopped("Completed", 0, time.Second, time.Hour)}}}
	leaving := madePod("leaving", loop)
	leaving.DeletionTimestamp, leaving.Finalizers = ptr.To(ago(0)), []string{"test/keep"}
	evicted := madePod("evicted", corev1.ContainerStatus{State: corev1.ContainerState{Terminated: stopped("OOMKilled", 137, time.Hour, time.Hour)}})
	evicted.Status.Phase = corev1.PodFailed

	done := job("report", nil, batchv1.JobComplete, time.Hour)
	ofDone := madePod("x", loop)
	ofDone.Name, ofDone.OwnerReferences = "report-1", []metav1.OwnerReference{{Kind: "Job", Name: "report", Controller: ptr.To(true)}}

	moving := deployment("payments", "moving", 3)
	moving.Status = appsv1.DeploymentStatus{UnavailableReplicas: 2, Conditions: []appsv1.DeploymentCondition{
		{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated"}, {Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, Reason: "MinimumReplicasUnavailable"}}}

	got := unhealthyOf(t, newCluster(t, deployment("payments", "prepared", 1), deployment("payments", "leaving", 1), deployment("payments", "evicted", 1), moving, prepared, leaving, evicted, done, ofDone), ToolsConfig{}, nil)
	assert.Empty(t, said(got))
	assert.False(t, got.Truncated)
}

func job(name string, owner *batchv1.CronJob, ended batchv1.JobConditionType, since time.Duration) *batchv1.Job {
	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "payments", Name: name, CreationTimestamp: ago(since + time.Minute)}}
	if owner != nil {
		j.OwnerReferences = []metav1.OwnerReference{{Kind: "CronJob", Name: owner.Name, UID: owner.UID, Controller: ptr.To(true)}}
	}
	if ended != "" {
		j.Status.Conditions = []batchv1.JobCondition{{Type: ended, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", LastTransitionTime: ago(since)}}
	}
	return j
}

func TestUnhealthyJobs(t *testing.T) {
	nightly := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "payments", Name: "nightly", UID: "cj"}}
	failed := job("nightly-1", nightly, batchv1.JobFailed, 3*time.Hour)
	byHand := job("again", nightly, batchv1.JobComplete, time.Hour)
	byHand.OwnerReferences[0].Controller = nil
	succeededSince := nightly.DeepCopy()
	succeededSince.Status.LastSuccessfulTime = ptr.To(ago(time.Hour))
	succeededBefore := nightly.DeepCopy()
	succeededBefore.Status.LastSuccessfulTime = ptr.To(ago(20 * time.Hour))
	holds := []string{"cronjob/payments/nightly job_failed BackoffLimitExceeded 3h0m0s"}

	for name, tc := range map[string]struct {
		objects []runtime.Object
		want    []string
	}{
		"one that failed":                 {[]runtime.Object{job("load", nil, batchv1.JobFailed, time.Hour)}, []string{"job/payments/load job_failed BackoffLimitExceeded 1h0m0s"}},
		"one that is running":             {[]runtime.Object{job("load", nil, "", time.Hour)}, []string{}},
		"the last of a cron job failed":   {[]runtime.Object{succeededBefore, job("nightly-0", nightly, batchv1.JobComplete, 20*time.Hour), failed}, holds},
		"the next is only running":        {[]runtime.Object{nightly, failed, job("nightly-2", nightly, "", time.Minute)}, holds},
		"a later one succeeded":           {[]runtime.Object{nightly, failed, job("nightly-2", nightly, batchv1.JobComplete, time.Hour)}, []string{}},
		"a later one succeeded, unkept":   {[]runtime.Object{succeededSince, failed}, []string{}},
		"one started by hand succeeded":   {[]runtime.Object{nightly, failed, byHand}, []string{}},
		"a cron job of that name was new": {[]runtime.Object{&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "payments", Name: "nightly", UID: "other"}}, failed}, []string{"job/payments/nightly-1 job_failed BackoffLimitExceeded 3h0m0s"}},
	} {
		t.Run(name, func(t *testing.T) {
			objects := make([]runtime.Object, len(tc.objects))
			for i, o := range tc.objects {
				objects[i] = o.DeepCopyObject()
			}
			assert.Equal(t, tc.want, said(unhealthyOf(t, newCluster(t, objects...), ToolsConfig{}, nil)))
		})
	}
}

func TestUnhealthyRolloutsOwnersAndNodes(t *testing.T) {
	stuck := deployment("payments", "stuck", 1)
	stuck.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded", LastTransitionTime: ago(time.Hour)}}
	loop := corev1.ContainerStatus{RestartCount: 3, State: waitingFor("CrashLoopBackOff")}
	owned := func(name, kind, owner string) *corev1.Pod {
		p := madePod("x", loop)
		p.Name, p.OwnerReferences = name, []metav1.OwnerReference{{Kind: kind, Name: owner, Controller: ptr.To(true)}}
		return p
	}
	bare := owned("bare", "", "")
	bare.OwnerReferences = nil
	second := madePod("stuck", loop)
	second.Name = "stuck-abc12-b"
	// A replica set of somebody's own whose name begins like a deployment's
	stray := owned("stray", "ReplicaSet", "stuck-mine")
	delete(stray.Labels, "pod-template-hash")
	hourly := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "payments", Name: "hourly", UID: types.UID("cj")}}
	node := func(name string, conditions ...corev1.NodeCondition) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Conditions: conditions}}
	}
	cordoned := node("n2", corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionTrue})
	cordoned.Spec.Unschedulable = true

	got := unhealthyOf(t, newCluster(t, stuck, madePod("stuck", loop), second, stray, bare, owned("db-0", "StatefulSet", "db"), owned("log-x", "DaemonSet", "log"), owned("roll-x", "Rollout", "roll"),
		hourly, job("hourly-1", hourly, "", time.Minute), owned("hourly-1-x", "Job", "hourly-1"), cordoned,
		node("n1", corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionUnknown, LastTransitionTime: ago(time.Minute)}, corev1.NodeCondition{Type: corev1.NodeDiskPressure, Status: corev1.ConditionTrue, LastTransitionTime: ago(time.Hour)})), ToolsConfig{}, nil)
	assert.Equal(t, []string{
		"node//n1 node_unhealthy DiskPressure 1h0m0s", "node//n1 node_unhealthy NotReady 1m0s",
		"cronjob/payments/hourly crash_looping CrashLoopBackOff -", "daemonset/payments/log crash_looping CrashLoopBackOff -",
		"deployment/payments/stuck crash_looping CrashLoopBackOff -", "deployment/payments/stuck rollout_stuck ProgressDeadlineExceeded 1h0m0s",
		"pod/payments/bare crash_looping CrashLoopBackOff -", "pod/payments/roll-x crash_looping CrashLoopBackOff -", "pod/payments/stray crash_looping CrashLoopBackOff -",
		"statefulset/payments/db crash_looping CrashLoopBackOff -",
	}, said(got))
	assert.Equal(t, 2, got.Unhealthy[4].Pods)
	assert.Empty(t, got.NotRead)
}

func forbid(c *fake.Clientset, resource string) {
	c.PrependReactor("list", resource, func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: resource}, "", nil)
	})
}

func TestUnhealthyStaysInScope(t *testing.T) {
	loop := corev1.ContainerStatus{RestartCount: 3, State: waitingFor("CrashLoopBackOff")}
	in := func(ns string) *corev1.Pod {
		p := madePod("api", loop)
		p.Namespace, p.OwnerReferences = ns, nil
		return p
	}
	set := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "payments", Name: "db", Labels: map[string]string{"team": "data"}}}
	ofSet := in("payments")
	ofSet.Name, ofSet.OwnerReferences = "db-0", []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", Controller: ptr.To(true)}}
	c := newCluster(t, in("payments"), in("internal"), in("kube-system"), set, ofSet)

	assert.Len(t, unhealthyOf(t, c, ToolsConfig{}, nil).Unhealthy, 3, "not the system's namespaces")
	assert.Len(t, unhealthyOf(t, c, ToolsConfig{Namespaces: []string{"internal"}}, nil).Unhealthy, 1)
	assert.Len(t, unhealthyOf(t, c, ToolsConfig{}, map[string]any{"namespace": "internal"}).Unhealthy, 1)
	assert.Equal(t, []string{"statefulset/payments/db crash_looping CrashLoopBackOff -"}, said(unhealthyOf(t, c, ToolsConfig{Selector: "team=data"}, nil)))
	_, err := engine(t, c, ToolsConfig{Namespaces: []string{"payments"}}).Execute(context.Background(), request(toolListUnhealthy, map[string]any{"namespace": "internal"}))
	require.ErrorIs(t, err, ErrOutOfScope)

	forbid(c, "nodes")
	got := unhealthyOf(t, c, ToolsConfig{}, nil)
	assert.Equal(t, []string{"nodes"}, got.NotRead, "without the right to nodes the rest is still read")
	assert.Len(t, got.Unhealthy, 3)
	assert.Empty(t, unhealthyOf(t, c, ToolsConfig{}, map[string]any{"namespace": "payments"}).NotRead, "one namespace has no nodes")
	forbid(c, "pods")
	_, err = engine(t, c, ToolsConfig{}).Execute(context.Background(), request(toolListUnhealthy, nil))
	require.ErrorContains(t, err, "tools.namespaces", "a read without the pods would say that nothing is wrong")
}

func TestUnhealthyReadsInPagesAndSaysWhenItIsCut(t *testing.T) {
	c := newCluster(t)
	pages := 0
	endless := false
	c.PrependReactor("list", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		opts := a.(clienttesting.ListActionImpl).GetListOptions()
		assert.Equal(t, int64(unhealthyPage), opts.Limit)
		assert.Equal(t, "status.phase!=Succeeded", opts.FieldSelector)
		l := &corev1.PodList{}
		for i := range unhealthyPage {
			p := madePod("api", corev1.ContainerStatus{State: waitingFor("ErrImagePull")})
			p.Name, p.OwnerReferences = fmt.Sprintf("p-%d-%d", pages%2, i), nil
			l.Items = append(l.Items, *p)
		}
		if pages++; endless || pages < 2 {
			l.Continue = "more"
		}
		return true, l, nil
	})
	got := unhealthyOf(t, c, ToolsConfig{}, map[string]any{"limit": int64(maxUnhealthy)})
	assert.Equal(t, 2, pages)
	assert.Equal(t, 2*unhealthyPage, got.Total)
	assert.Len(t, got.Unhealthy, maxUnhealthy)
	assert.True(t, got.Truncated)

	endless = true
	got = unhealthyOf(t, c, ToolsConfig{}, nil)
	assert.True(t, got.Truncated)
	assert.Equal(t, 2+maxUnhealthyScan/unhealthyPage, pages)
}

func TestUnhealthyFitsAReadWhateverTheNames(t *testing.T) {
	since := testNow
	l := unhealthyList{}
	for range maxUnhealthy {
		l.Unhealthy = append(l.Unhealthy, unhealthyItem{Kind: "statefulset", Namespace: strings.Repeat("n", 63), Name: strings.Repeat("n", 253), Condition: unhealthyImagePull, Reason: "ProgressDeadlineExceeded", Since: &since, Pods: 1000})
	}
	data, err := json.Marshal(l)
	require.NoError(t, err)
	assert.Less(t, len(data), pluginsdk.MaxReadOutputBytes)
}

// Each namespace that is named takes four requests, and Marmot waits 30 seconds for a read.
func TestUnhealthyReadsManyNamedNamespacesInTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items": []}`))
	}))
	defer srv.Close()
	config := ToolsConfig{}
	for i := range 40 {
		config.Namespaces = append(config.Namespaces, fmt.Sprintf("team-%d", i))
	}
	client, err := newToolClient(&Config{Host: srv.URL}, "task_run:42")
	require.NoError(t, err)
	e, err := NewToolEngine(client, config)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = e.Execute(ctx, request(toolListUnhealthy, nil))
	require.NoError(t, err)
}
