package controller

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	sigsyaml "sigs.k8s.io/yaml"

	runsv1alpha1 "github.com/marmotdata/marmot/internal/operator/api/v1alpha1"
)

func communityRun(name, schedule string) *runsv1alpha1.Run {
	run := newTestRun(name, "default", schedule)
	run.Spec.Runs = append(run.Spec.Runs, mustJSON(map[string]any{"kelp-data/warehouse": map[string]any{"host": "db.internal"}}))
	return run
}

// A Run naming a community plugin fails its Job at once when the image's sandbox fails its self-test, rather than retrying on nodes where it cannot work; a Run of core plugins keeps its retries.
func TestCommunityRunJobsStopOnASandboxFailure(t *testing.T) {
	run := communityRun("community", "0 * * * *")
	for name, spec := range map[string]batchv1.JobSpec{
		"job":     buildJob(run, testConfig()).Spec,
		"cronjob": buildCronJob(run, testConfig()).Spec.JobTemplate.Spec,
		"trigger": buildTriggerJob(run, testConfig()).Spec,
	} {
		t.Run(name, func(t *testing.T) {
			require.NotNil(t, spec.PodFailurePolicy)
			require.Len(t, spec.PodFailurePolicy.Rules, 1)
			rule := spec.PodFailurePolicy.Rules[0]
			assert.Equal(t, batchv1.PodFailurePolicyActionFailJob, rule.Action)
			require.NotNil(t, rule.OnExitCodes)
			assert.Equal(t, "marmot-ingest", *rule.OnExitCodes.ContainerName)
			assert.Equal(t, batchv1.PodFailurePolicyOnExitCodesOpIn, rule.OnExitCodes.Operator)
			assert.Equal(t, []int32{12}, rule.OnExitCodes.Values)
			assert.Equal(t, corev1.RestartPolicyNever, spec.Template.Spec.RestartPolicy)
		})
	}
	assert.Nil(t, buildJob(newTestRun("core", "default", ""), testConfig()).Spec.PodFailurePolicy)
}

// Community plugin pods get no Kubernetes API token either: only the Marmot-audience token the CLI needs to reach Marmot, which the sandbox keeps from the plugin.
func TestCommunityRunPodsMountNoKubernetesToken(t *testing.T) {
	run := communityRun("community", "")
	for name, spec := range allWorkloadPods(run) {
		t.Run(name, func(t *testing.T) {
			require.NotNil(t, spec.AutomountServiceAccountToken)
			assert.False(t, *spec.AutomountServiceAccountToken)
			for _, v := range spec.Volumes {
				if v.Projected != nil {
					for _, src := range v.Projected.Sources {
						if src.ServiceAccountToken != nil {
							assert.Equal(t, "marmot", src.ServiceAccountToken.Audience)
						}
					}
				}
			}
		})
	}
}

// spec.allow becomes the pipeline file's allow block, Unix sockets as unix: hosts, which marmot ingest adds to what the server already holds.
func TestAllowRendersIntoThePipelineFile(t *testing.T) {
	run := communityRun("community", "")
	run.Spec.Allow = &runsv1alpha1.RunAllow{
		Hosts:       []string{"db.internal:5432"},
		UnixSockets: []string{"/var/run/postgresql/.s.PGSQL.5432"},
		Paths:       []string{"/data/shop.duckdb"},
	}
	var rendered struct {
		Name  string `json:"name"`
		Allow struct {
			Hosts []string `json:"hosts"`
			Paths []string `json:"paths"`
		} `json:"allow"`
		Runs []map[string]any `json:"runs"`
	}
	require.NoError(t, sigsyaml.Unmarshal([]byte(renderPipelineYAML(run)), &rendered))
	assert.Equal(t, []string{"db.internal:5432", "unix:/var/run/postgresql/.s.PGSQL.5432"}, rendered.Allow.Hosts)
	assert.Equal(t, []string{"/data/shop.duckdb"}, rendered.Allow.Paths)
	assert.Len(t, rendered.Runs, 2)

	// Without spec.allow the pipeline file has no allow block, and marmot ingest uses only the server's allowances.
	assert.NotContains(t, renderPipelineYAML(communityRun("plain", "")), "allow")
}

// The controller repeats the CRD's rules for spec.allow.
func TestValidateAllowMatchesCRD(t *testing.T) {
	require.NoError(t, validateAllow(nil))
	require.NoError(t, validateAllow(&runsv1alpha1.RunAllow{Hosts: []string{"db.internal:5432", "[fd00::1]:5432"}, UnixSockets: []string{"/var/run/postgresql/.s.PGSQL.5432"}, Paths: []string{"/data", "/certs/ca.pem"}}))
	for name, allow := range map[string]runsv1alpha1.RunAllow{
		"host without port":    {Hosts: []string{"db.internal"}},
		"host with path":       {Hosts: []string{"db/x:5432"}},
		"relative path":        {Paths: []string{"data"}},
		"dotdot path":          {Paths: []string{"/data/../config"}},
		"config":               {Paths: []string{"/config/pipeline.yaml"}},
		"secrets":              {Paths: []string{"/var/run/secrets/marmot/token"}},
		"parent of secrets":    {Paths: []string{"/var/run"}},
		"run secrets":          {Paths: []string{"/run/secrets/x"}},
		"socket under secrets": {UnixSockets: []string{"/var/run/secrets/x.sock"}},
		"root":                 {Paths: []string{"/"}},
	} {
		assert.Error(t, validateAllow(&allow), name)
	}
}

func finishedJob(run *runsv1alpha1.Run, name string, condition batchv1.JobConditionType, reason string, at time.Time) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: run.Namespace, Labels: commonLabels(run)},
		Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{
			Type: condition, Status: corev1.ConditionTrue, Reason: reason, LastTransitionTime: metav1.NewTime(at),
		}}},
	}
}

func reconcileWithJobs(t *testing.T, run *runsv1alpha1.Run, jobs ...client.Object) *runsv1alpha1.Run {
	t.Helper()
	scheme := testScheme()
	run.SetResourceVersion("1")
	builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(run).WithStatusSubresource(run)
	for _, j := range jobs {
		builder = builder.WithObjects(j)
	}
	c := builder.Build()
	r := &RunReconciler{Client: c, Scheme: scheme, Config: testConfig()}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: run.Name, Namespace: run.Namespace}})
	require.NoError(t, err)
	var got runsv1alpha1.Run
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Name: run.Name, Namespace: run.Namespace}, &got))
	return &got
}

// When the last finished Job of a community Run failed because the sandbox was unavailable, the Run says so in a condition of its own.
func TestSandboxConditionReportsTheSelfTestFailure(t *testing.T) {
	now := time.Now()

	t.Run("failed self-test", func(t *testing.T) {
		run := communityRun("refused", "0 * * * *")
		got := reconcileWithJobs(t, run,
			finishedJob(run, "refused-1", batchv1.JobComplete, "", now.Add(-time.Hour)),
			finishedJob(run, "refused-2", batchv1.JobFailed, batchv1.JobReasonPodFailurePolicy, now))
		c := meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady)
		require.NotNil(t, c)
		assert.Equal(t, metav1.ConditionFalse, c.Status)
		assert.Equal(t, "SandboxSelfTestFailed", c.Reason)
		assert.Contains(t, c.Message, "self-test")
	})

	t.Run("a later success clears it", func(t *testing.T) {
		run := communityRun("recovered", "0 * * * *")
		got := reconcileWithJobs(t, run,
			finishedJob(run, "recovered-1", batchv1.JobFailed, batchv1.JobReasonPodFailurePolicy, now.Add(-time.Hour)),
			finishedJob(run, "recovered-2", batchv1.JobComplete, "", now))
		c := meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady)
		require.NotNil(t, c)
		assert.Equal(t, metav1.ConditionTrue, c.Status)
	})

	t.Run("another failure is not a sandbox failure", func(t *testing.T) {
		run := communityRun("broken", "0 * * * *")
		got := reconcileWithJobs(t, run, finishedJob(run, "broken-1", batchv1.JobFailed, batchv1.JobReasonBackoffLimitExceeded, now))
		c := meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady)
		require.NotNil(t, c)
		assert.Equal(t, metav1.ConditionTrue, c.Status)
	})

	t.Run("core plugins get no sandbox condition", func(t *testing.T) {
		run := newTestRun("core", "default", "0 * * * *")
		got := reconcileWithJobs(t, run, finishedJob(run, "core-1", batchv1.JobFailed, batchv1.JobReasonPodFailurePolicy, now))
		assert.Nil(t, meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady))
	})

	t.Run("jobs are matched to their run by label", func(t *testing.T) {
		run := communityRun("mapped", "0 * * * *")
		reqs := runForJob(context.Background(), finishedJob(run, "mapped-123", batchv1.JobComplete, "", now))
		require.Len(t, reqs, 1)
		assert.Equal(t, types.NamespacedName{Namespace: "default", Name: "mapped"}, reqs[0].NamespacedName)
		assert.Empty(t, runForJob(context.Background(), &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "x", Labels: map[string]string{"runs.marmotdata.io/run": "mapped"}}}))
	})
}

// servingPod is a pod of a serving Run whose ingest container is in state now and was in last before its latest restart.
func servingPod(run *runsv1alpha1.Run, name string, now, last corev1.ContainerState, ready bool) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: run.Namespace, Labels: commonLabels(run)},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: ingestContainer, State: now, LastTerminationState: last, Ready: ready,
		}}},
	}
}

// A serving Run's Deployment restarts its pod rather than failing, so the exit code of the pod's ingest container says when the sandbox failed its self-test.
func TestSandboxConditionOfServingRuns(t *testing.T) {
	serving := func(name string) *runsv1alpha1.Run {
		run := communityRun(name, "")
		run.Spec.Serve = true
		return run
	}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	exited := func(code int32) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code}}
	}
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}

	t.Run("a pod restarting after the self-test failed", func(t *testing.T) {
		run := serving("serve-refused")
		got := reconcileWithJobs(t, run, servingPod(run, "serve-refused-a", waiting, exited(exitSandboxUnavailable), false))
		c := meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady)
		require.NotNil(t, c)
		assert.Equal(t, metav1.ConditionFalse, c.Status)
		assert.Equal(t, "SandboxSelfTestFailed", c.Reason)
	})

	t.Run("a pod that has just exited with the code", func(t *testing.T) {
		run := serving("serve-exited")
		got := reconcileWithJobs(t, run, servingPod(run, "serve-exited-a", exited(exitSandboxUnavailable), corev1.ContainerState{}, false))
		c := meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady)
		require.NotNil(t, c)
		assert.Equal(t, metav1.ConditionFalse, c.Status)
	})

	t.Run("a ready pod", func(t *testing.T) {
		run := serving("serve-ready")
		got := reconcileWithJobs(t, run, servingPod(run, "serve-ready-a", running, corev1.ContainerState{}, true))
		c := meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady)
		require.NotNil(t, c)
		assert.Equal(t, metav1.ConditionTrue, c.Status)
	})

	t.Run("another exit code is not a sandbox failure", func(t *testing.T) {
		run := serving("serve-other")
		got := reconcileWithJobs(t, run, servingPod(run, "serve-other-a", running, exited(1), true))
		c := meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady)
		require.NotNil(t, c)
		assert.Equal(t, metav1.ConditionTrue, c.Status)
	})

	t.Run("nothing is said before a pod is ready", func(t *testing.T) {
		run := serving("serve-starting")
		got := reconcileWithJobs(t, run, servingPod(run, "serve-starting-a", waiting, corev1.ContainerState{}, false))
		assert.Nil(t, meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady))
	})

	t.Run("pods of other Runs are not read", func(t *testing.T) {
		run := serving("serve-mine")
		other := serving("serve-theirs")
		got := reconcileWithJobs(t, run, servingPod(other, "serve-theirs-a", waiting, exited(exitSandboxUnavailable), false))
		assert.Nil(t, meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady))
	})

	t.Run("core plugins get no sandbox condition", func(t *testing.T) {
		run := newTestRun("serve-core", "default", "")
		run.Spec.Serve = true
		got := reconcileWithJobs(t, run, servingPod(run, "serve-core-a", waiting, exited(exitSandboxUnavailable), false))
		assert.Nil(t, meta.FindStatusCondition(got.Status.Conditions, conditionTypeSandboxReady))
	})

	t.Run("pods are matched to their run by label", func(t *testing.T) {
		run := serving("serve-mapped")
		reqs := runForJob(context.Background(), servingPod(run, "serve-mapped-a", running, corev1.ContainerState{}, true))
		require.Len(t, reqs, 1)
		assert.Equal(t, types.NamespacedName{Namespace: "default", Name: "serve-mapped"}, reqs[0].NamespacedName)
	})
}

// Allowances that reached the controller without the CRD's checks build nothing.
func TestReconcile_RefusesInvalidAllow(t *testing.T) {
	run := communityRun("bad-allow", "")
	run.Spec.Allow = &runsv1alpha1.RunAllow{Paths: []string{"/config"}}
	got := reconcileWithJobs(t, run)
	c := meta.FindStatusCondition(got.Status.Conditions, conditionTypeReady)
	require.NotNil(t, c)
	assert.Equal(t, "InvalidAllow", c.Reason)
	assert.Equal(t, runsv1alpha1.RunPhaseFailed, got.Status.Phase)
}
