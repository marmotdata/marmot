package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	runsv1alpha1 "github.com/marmotdata/marmot/internal/operator/api/v1alpha1"
)

func testScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = runsv1alpha1.AddToScheme(s)
	_ = batchv1.AddToScheme(s)
	_ = appsv1.AddToScheme(s)
	return s
}

func testConfig() OperatorConfig {
	return OperatorConfig{
		MarmotURL:            "http://marmot:8080",
		IngestServiceAccount: "marmot-ingest",
		Image:                "ghcr.io/marmotdata/marmot:v0.8.5",
	}
}

func mustJSON(v interface{}) apiextensionsv1.JSON {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return apiextensionsv1.JSON{Raw: raw}
}

func newTestRun(name, namespace string, schedule string) *runsv1alpha1.Run {
	run := &runsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  namespace,
			Generation: 1,
		},
		Spec: runsv1alpha1.RunSpec{
			Runs: []apiextensionsv1.JSON{
				mustJSON(map[string]interface{}{
					"postgresql": map[string]interface{}{
						"host":     "db.example.com",
						"port":     float64(5432),
						"database": "mydb",
						"user":     "readonly",
					},
				}),
			},
			Schedule: schedule,
		},
	}
	return run
}

func TestBuildConfigMap(t *testing.T) {
	run := newTestRun("my-pipeline", "default", "")

	cm := buildConfigMap(run)

	assert.Equal(t, "my-pipeline-config", cm.Name)
	assert.Equal(t, "default", cm.Namespace)
	assert.Contains(t, cm.Data["pipeline.yaml"], "name: my-pipeline")
	assert.Contains(t, cm.Data["pipeline.yaml"], "postgresql")
	assert.Equal(t, "marmot-operator", cm.Labels["app.kubernetes.io/managed-by"])
	assert.Equal(t, "my-pipeline", cm.Labels["runs.marmotdata.io/run"])
}

func TestBuildCronJob(t *testing.T) {
	run := newTestRun("scheduled-pipeline", "default", "0 */6 * * *")
	suspend := false
	run.Spec.Suspend = &suspend
	run.Spec.ConcurrencyPolicy = batchv1.ForbidConcurrent
	backoff := int32(5)
	run.Spec.BackoffLimit = &backoff
	successLimit := int32(3)
	run.Spec.SuccessfulJobsHistoryLimit = &successLimit
	failedLimit := int32(1)
	run.Spec.FailedJobsHistoryLimit = &failedLimit

	cfg := testConfig()
	cj := buildCronJob(run, cfg)

	assert.Equal(t, "scheduled-pipeline", cj.Name)
	assert.Equal(t, "0 */6 * * *", cj.Spec.Schedule)
	assert.Equal(t, false, *cj.Spec.Suspend)
	assert.Equal(t, batchv1.ForbidConcurrent, cj.Spec.ConcurrencyPolicy)
	assert.Equal(t, int32(3), *cj.Spec.SuccessfulJobsHistoryLimit)
	assert.Equal(t, int32(1), *cj.Spec.FailedJobsHistoryLimit)

	// Check job template
	container := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
	assert.Equal(t, "marmot-ingest", container.Name)
	assert.Equal(t, cfg.Image, container.Image)
	assert.Contains(t, container.Command, "marmot")
	assert.Equal(t, int32(5), *cj.Spec.JobTemplate.Spec.BackoffLimit)

	// Check service account
	assert.Equal(t, "marmot-ingest", cj.Spec.JobTemplate.Spec.Template.Spec.ServiceAccountName)

	// Check env vars (only MARMOT_HOST, no MARMOT_API_KEY)
	require.Len(t, container.Env, 1)
	assert.Equal(t, "MARMOT_HOST", container.Env[0].Name)
	assert.Equal(t, "http://marmot:8080", container.Env[0].Value)

	// Check volume mount
	assert.Len(t, container.VolumeMounts, 2)
	assert.Equal(t, "/config", container.VolumeMounts[0].MountPath)
}

func TestBuildJob(t *testing.T) {
	run := newTestRun("oneshot-pipeline", "test-ns", "")
	backoff := int32(3)
	run.Spec.BackoffLimit = &backoff
	deadline := int64(3600)
	run.Spec.ActiveDeadlineSeconds = &deadline
	run.Spec.Resources = &corev1.ResourceRequirements{
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("2"),
			corev1.ResourceMemory: resource.MustParse("2Gi"),
		},
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("500m"),
			corev1.ResourceMemory: resource.MustParse("512Mi"),
		},
	}

	cfg := testConfig()
	job := buildJob(run, cfg)

	assert.Equal(t, "oneshot-pipeline", job.Name)
	assert.Equal(t, "test-ns", job.Namespace)
	assert.Equal(t, int32(3), *job.Spec.BackoffLimit)
	assert.Equal(t, int64(3600), *job.Spec.ActiveDeadlineSeconds)

	container := job.Spec.Template.Spec.Containers[0]
	assert.Equal(t, resource.MustParse("2"), container.Resources.Limits[corev1.ResourceCPU])
	assert.Equal(t, resource.MustParse("2Gi"), container.Resources.Limits[corev1.ResourceMemory])
}

func TestBuildTeardownJob(t *testing.T) {
	run := newTestRun("my-pipeline", "default", "")

	cfg := testConfig()
	job := buildTeardownJob(run, cfg)

	assert.Equal(t, "my-pipeline-teardown", job.Name)
	container := job.Spec.Template.Spec.Containers[0]
	assert.Contains(t, container.Command[2], "--destroy")
}

func TestRenderPipelineYAML(t *testing.T) {
	run := newTestRun("my-pipeline", "default", "")

	yaml := renderPipelineYAML(run)

	assert.Contains(t, yaml, "name: my-pipeline")
	assert.Contains(t, yaml, "runs:")
	assert.Contains(t, yaml, "postgresql")
	assert.Contains(t, yaml, "host: db.example.com")
}

func TestReconcile_CreatesConfigMapAndCronJob(t *testing.T) {
	scheme := testScheme()
	run := newTestRun("scheduled-run", "default", "0 * * * *")
	run.SetResourceVersion("1")

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(run).
		WithStatusSubresource(run).
		Build()

	reconciler := &RunReconciler{
		Client: k8sClient,
		Scheme: scheme,
		Config: testConfig(),
	}

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "scheduled-run", Namespace: "default"},
	})
	require.NoError(t, err)
	assert.True(t, result.RequeueAfter > 0)

	// Verify ConfigMap was created
	var cm corev1.ConfigMap
	err = k8sClient.Get(context.Background(), types.NamespacedName{Name: "scheduled-run-config", Namespace: "default"}, &cm)
	require.NoError(t, err)
	assert.Contains(t, cm.Data["pipeline.yaml"], "name: scheduled-run")

	// Verify CronJob was created
	var cj batchv1.CronJob
	err = k8sClient.Get(context.Background(), types.NamespacedName{Name: "scheduled-run", Namespace: "default"}, &cj)
	require.NoError(t, err)
	assert.Equal(t, "0 * * * *", cj.Spec.Schedule)
}

func TestReconcile_CreatesConfigMapAndJob(t *testing.T) {
	scheme := testScheme()
	run := newTestRun("oneshot-run", "default", "")
	run.SetResourceVersion("1")

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(run).
		WithStatusSubresource(run).
		Build()

	reconciler := &RunReconciler{
		Client: k8sClient,
		Scheme: scheme,
		Config: testConfig(),
	}

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "oneshot-run", Namespace: "default"},
	})
	require.NoError(t, err)
	assert.True(t, result.RequeueAfter > 0)

	// Verify ConfigMap was created
	var cm corev1.ConfigMap
	err = k8sClient.Get(context.Background(), types.NamespacedName{Name: "oneshot-run-config", Namespace: "default"}, &cm)
	require.NoError(t, err)

	// Verify Job was created
	var job batchv1.Job
	err = k8sClient.Get(context.Background(), types.NamespacedName{Name: "oneshot-run", Namespace: "default"}, &job)
	require.NoError(t, err)
}

func TestReconcile_NotFound(t *testing.T) {
	scheme := testScheme()

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		Build()

	reconciler := &RunReconciler{
		Client: k8sClient,
		Scheme: scheme,
		Config: testConfig(),
	}

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "nonexistent", Namespace: "default"},
	})
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)
}

func TestBuildJobWithPodLabelsAndAnnotations(t *testing.T) {
	run := newTestRun("labeled-pipeline", "default", "")
	run.Spec.PodLabels = map[string]string{
		"team":        "data-eng",
		"cost-center": "1234",
	}
	run.Spec.PodAnnotations = map[string]string{
		"prometheus.io/scrape": "true",
		"prometheus.io/port":   "9090",
	}

	cfg := testConfig()
	job := buildJob(run, cfg)

	podLabels := job.Spec.Template.Labels
	assert.Equal(t, "marmot-operator", podLabels["app.kubernetes.io/managed-by"])
	assert.Equal(t, "labeled-pipeline", podLabels["runs.marmotdata.io/run"])
	assert.Equal(t, "data-eng", podLabels["team"])
	assert.Equal(t, "1234", podLabels["cost-center"])

	podAnnotations := job.Spec.Template.Annotations
	assert.Equal(t, "true", podAnnotations["prometheus.io/scrape"])
	assert.Equal(t, "9090", podAnnotations["prometheus.io/port"])
}

func TestBuildCronJobWithPodLabelsAndAnnotations(t *testing.T) {
	run := newTestRun("scheduled-labeled", "default", "0 */6 * * *")
	run.Spec.PodLabels = map[string]string{
		"team": "data-eng",
	}
	run.Spec.PodAnnotations = map[string]string{
		"vault.hashicorp.com/agent-inject": "true",
	}

	cfg := testConfig()
	cj := buildCronJob(run, cfg)

	// Labels/annotations should appear on the JobTemplate ObjectMeta
	jtLabels := cj.Spec.JobTemplate.Labels
	assert.Equal(t, "data-eng", jtLabels["team"])
	assert.Equal(t, "marmot-operator", jtLabels["app.kubernetes.io/managed-by"])

	jtAnnotations := cj.Spec.JobTemplate.Annotations
	assert.Equal(t, "true", jtAnnotations["vault.hashicorp.com/agent-inject"])

	// And on the pod template
	podLabels := cj.Spec.JobTemplate.Spec.Template.Labels
	assert.Equal(t, "data-eng", podLabels["team"])
	assert.Equal(t, "marmot-operator", podLabels["app.kubernetes.io/managed-by"])

	podAnnotations := cj.Spec.JobTemplate.Spec.Template.Annotations
	assert.Equal(t, "true", podAnnotations["vault.hashicorp.com/agent-inject"])
}

func TestBuildJobWithoutPodLabelsAndAnnotations(t *testing.T) {
	run := newTestRun("plain-pipeline", "default", "")

	cfg := testConfig()
	job := buildJob(run, cfg)

	// Only common labels, no extra labels
	podLabels := job.Spec.Template.Labels
	assert.Equal(t, "marmot-operator", podLabels["app.kubernetes.io/managed-by"])
	assert.Equal(t, "plain-pipeline", podLabels["runs.marmotdata.io/run"])
	assert.Len(t, podLabels, 2)

	// No annotations
	assert.Empty(t, job.Spec.Template.Annotations)
}

func TestCommonLabels(t *testing.T) {
	run := newTestRun("test", "default", "")
	labels := commonLabels(run)

	assert.Equal(t, "marmot-operator", labels["app.kubernetes.io/managed-by"])
	assert.Equal(t, "test", labels["runs.marmotdata.io/run"])
}

func TestBuildJobPassesSecretEnv(t *testing.T) {
	run := newTestRun("secret-env", "test-ns", "")
	run.Spec.Env = []corev1.EnvVar{{
		Name: "PG_PASSWORD",
		ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "pg"},
			Key:                  "password",
		}},
	}}

	env := buildJob(run, testConfig()).Spec.Template.Spec.Containers[0].Env

	require.Len(t, env, 2)
	assert.Equal(t, "PG_PASSWORD", env[0].Name)
	assert.Equal(t, "pg", env[0].ValueFrom.SecretKeyRef.Name)
	assert.Equal(t, corev1.EnvVar{Name: "MARMOT_HOST", Value: "http://marmot:8080"}, env[1])
}

// A Run must never redirect the Job, and with it the ingest ServiceAccount token, to a host other than Marmot.
func TestBuildJobIgnoresMarmotEnvOverrides(t *testing.T) {
	run := newTestRun("hijack", "test-ns", "")
	run.Spec.Env = []corev1.EnvVar{
		{Name: "MARMOT_HOST", Value: "https://attacker.example"},
		{Name: "MARMOT_PLUGINS_REGISTRY", Value: "attacker.example/plugins"},
	}

	for _, job := range []*batchv1.Job{buildJob(run, testConfig()), buildTeardownJob(run, testConfig()), buildTriggerJob(run, testConfig())} {
		env := job.Spec.Template.Spec.Containers[0].Env
		assert.Equal(t, []corev1.EnvVar{{Name: "MARMOT_HOST", Value: "http://marmot:8080"}}, env)
	}
	cronEnv := buildCronJob(run, testConfig()).Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env
	assert.Equal(t, []corev1.EnvVar{{Name: "MARMOT_HOST", Value: "http://marmot:8080"}}, cronEnv)
}

// Ingestion pods never get the Kubernetes API token, only one Marmot accepts and the API server refuses.
func TestPodsMountOnlyAMarmotAudienceToken(t *testing.T) {
	run := newTestRun("tokens", "test-ns", "")
	for name, spec := range map[string]corev1.PodSpec{
		"job":        buildJob(run, testConfig()).Spec.Template.Spec,
		"deployment": buildDeployment(run, testConfig()).Spec.Template.Spec,
	} {
		t.Run(name, func(t *testing.T) {
			require.NotNil(t, spec.AutomountServiceAccountToken)
			assert.False(t, *spec.AutomountServiceAccountToken)

			var projection *corev1.ServiceAccountTokenProjection
			for _, v := range spec.Volumes {
				if v.Projected != nil {
					projection = v.Projected.Sources[0].ServiceAccountToken
				}
			}
			require.NotNil(t, projection)
			assert.Equal(t, "marmot", projection.Audience)
			assert.Equal(t, int64(3600), *projection.ExpirationSeconds)
			assert.Contains(t, spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "marmot-token", MountPath: "/var/run/secrets/marmot", ReadOnly: true})
		})
	}
}

func TestBuildDeploymentServes(t *testing.T) {
	run := newTestRun("serving", "test-ns", "")
	run.Spec.Serve = true

	deployment := buildDeployment(run, testConfig())

	assert.Equal(t, int32(1), *deployment.Spec.Replicas)
	assert.Equal(t, commonLabels(run), deployment.Spec.Selector.MatchLabels)
	assert.Equal(t, corev1.RestartPolicyAlways, deployment.Spec.Template.Spec.RestartPolicy)
	assert.Equal(t, []string{"marmot", "ingest", "-c", "/config/pipeline.yaml", "--host", "$(MARMOT_HOST)", "--serve"}, deployment.Spec.Template.Spec.Containers[0].Command)
	assert.Empty(t, deployment.Spec.Template.Spec.Containers[0].Ports, "a serving pod listens on nothing")
}

func TestReconcile_ServingRunReplacesItsJob(t *testing.T) {
	scheme := testScheme()
	run := newTestRun("serve-run", "default", "")
	run.SetResourceVersion("1")
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(run).WithStatusSubresource(run).Build()
	reconciler := &RunReconciler{Client: k8sClient, Scheme: scheme, Config: testConfig()}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "serve-run", Namespace: "default"}}
	ctx := context.Background()

	_, err := reconciler.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, k8sClient.Get(ctx, req.NamespacedName, &batchv1.Job{}))

	require.NoError(t, k8sClient.Get(ctx, req.NamespacedName, run))
	run.Spec.Serve = true
	require.NoError(t, k8sClient.Update(ctx, run))
	_, err = reconciler.Reconcile(ctx, req)
	require.NoError(t, err)

	require.NoError(t, k8sClient.Get(ctx, req.NamespacedName, &appsv1.Deployment{}))
	assert.True(t, apierrors.IsNotFound(k8sClient.Get(ctx, req.NamespacedName, &batchv1.Job{})), "the one-shot Job is removed once the Run serves")

	require.NoError(t, k8sClient.Get(ctx, req.NamespacedName, run))
	run.Spec.Serve = false
	require.NoError(t, k8sClient.Update(ctx, run))
	_, err = reconciler.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.True(t, apierrors.IsNotFound(k8sClient.Get(ctx, req.NamespacedName, &appsv1.Deployment{})), "the Deployment is removed once the Run stops serving")
}

func volumeRun() *runsv1alpha1.Run {
	run := newTestRun("certs", "test-ns", "")
	run.Spec.Volumes = []runsv1alpha1.SecretVolume{{
		Name: "clickhouse", SecretName: "ch-tls", MountPath: "/etc/clickhouse",
		Items: []runsv1alpha1.SecretKeyPath{{Key: "tls.crt", Path: "client.crt"}},
	}}
	return run
}

func TestSecretVolumesOnAllWorkloads(t *testing.T) {
	run := volumeRun()
	cron := newTestRun("certs", "test-ns", "0 * * * *")
	cron.Spec.Volumes = run.Spec.Volumes
	for name, spec := range map[string]corev1.PodSpec{
		"job":        buildJob(run, testConfig()).Spec.Template.Spec,
		"cronjob":    buildCronJob(cron, testConfig()).Spec.JobTemplate.Spec.Template.Spec,
		"deployment": buildDeployment(run, testConfig()).Spec.Template.Spec,
	} {
		t.Run(name, func(t *testing.T) {
			var found *corev1.Volume
			for i, v := range spec.Volumes {
				if v.Name == "secret-clickhouse" {
					found = &spec.Volumes[i]
				}
			}
			require.NotNil(t, found)
			require.NotNil(t, found.Secret)
			assert.Equal(t, "ch-tls", found.Secret.SecretName)
			assert.Equal(t, int32(0o440), *found.Secret.DefaultMode)
			assert.Equal(t, []corev1.KeyToPath{{Key: "tls.crt", Path: "client.crt"}}, found.Secret.Items)
			assert.Contains(t, spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "secret-clickhouse", MountPath: "/etc/clickhouse", ReadOnly: true})
			assert.Contains(t, spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "config", MountPath: "/config", ReadOnly: true})
			assert.Equal(t, int64(10001), *spec.SecurityContext.FSGroup)
		})
	}
}

func TestInvalidVolumesMountNothing(t *testing.T) {
	run := volumeRun()
	run.Spec.Volumes[0].MountPath = "/config"
	require.Error(t, validateVolumes(run.Spec.Volumes))
	spec := buildJob(run, testConfig()).Spec.Template.Spec
	assert.Len(t, spec.Volumes, 2)
	assert.Nil(t, spec.SecurityContext.FSGroup)

	for _, p := range []string{"/var/run/secrets/kubernetes.io/x", "/var/run", "/config/a", "/a/../config", "rel", "/a/"} {
		assert.Error(t, validateMountPath(p), p)
	}
	dup := []runsv1alpha1.SecretVolume{{Name: "a", SecretName: "s", MountPath: "/a"}, {Name: "b", SecretName: "s", MountPath: "/a"}}
	assert.Error(t, validateVolumes(dup))
}

// The controller repeats the CRD's rules, so a Run that reached the API without them still gets no pod.
func TestValidateVolumesMatchesCRD(t *testing.T) {
	vol := func(name, mountPath string) runsv1alpha1.SecretVolume {
		return runsv1alpha1.SecretVolume{Name: name, SecretName: "s", MountPath: mountPath}
	}
	require.NoError(t, validateVolumes(volumeRun().Spec.Volumes))
	require.NoError(t, validateVolumes(nil))

	many := make([]runsv1alpha1.SecretVolume, 17)
	for i := range many {
		many[i] = vol(fmt.Sprintf("v%d", i), fmt.Sprintf("/certs/v%d", i))
	}
	require.NoError(t, validateVolumes(many[:16]))

	items := make([]runsv1alpha1.SecretKeyPath, 33)
	for i := range items {
		items[i] = runsv1alpha1.SecretKeyPath{Key: "k", Path: fmt.Sprintf("f%d", i)}
	}
	withItems := func(it ...runsv1alpha1.SecretKeyPath) []runsv1alpha1.SecretVolume {
		v := vol("a", "/certs")
		v.Items = it
		return []runsv1alpha1.SecretVolume{v}
	}

	for name, vols := range map[string][]runsv1alpha1.SecretVolume{
		"too many":         many,
		"duplicate name":   {vol("a", "/x"), vol("a", "/y")},
		"duplicate path":   {vol("a", "/x"), vol("b", "/x")},
		"upper case name":  {vol("Certs", "/x")},
		"underscore name":  {vol("a_b", "/x")},
		"long name":        {vol(strings.Repeat("a", 57), "/x")},
		"no secret":        {{Name: "a", MountPath: "/x"}},
		"relative":         {vol("a", "certs")},
		"dotdot":           {vol("a", "/certs/../config")},
		"root":             {vol("a", "/")},
		"token":            {vol("a", "/var/run/secrets/marmot")},
		"inside token":     {vol("a", "/var/run/secrets/marmot/x")},
		"contains token":   {vol("a", "/var/run/secrets")},
		"config":           {vol("a", "/config")},
		"too many items":   withItems(items...),
		"absolute item":    withItems(runsv1alpha1.SecretKeyPath{Key: "k", Path: "/etc/passwd"}),
		"dotdot item":      withItems(runsv1alpha1.SecretKeyPath{Key: "k", Path: "a/../../b"}),
		"item without key": withItems(runsv1alpha1.SecretKeyPath{Path: "f"}),
	} {
		assert.Error(t, validateVolumes(vols), name)
	}
}

// With CEL bypassed, an invalid volume reaches the controller, which reports it on the Run and builds no workload.
func TestReconcile_RefusesInvalidVolumes(t *testing.T) {
	scheme := testScheme()
	run := volumeRun()
	run.Name = "bad-volumes"
	run.Spec.Volumes[0].MountPath = "/var/run/secrets/marmot"
	run.SetResourceVersion("1")
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(run).WithStatusSubresource(run).Build()
	reconciler := &RunReconciler{Client: k8sClient, Scheme: scheme, Config: testConfig()}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: run.Name, Namespace: run.Namespace}}
	ctx := context.Background()

	_, err := reconciler.Reconcile(ctx, req)
	require.NoError(t, err)

	require.NoError(t, k8sClient.Get(ctx, req.NamespacedName, run))
	assert.Equal(t, runsv1alpha1.RunPhaseFailed, run.Status.Phase)
	cond := meta.FindStatusCondition(run.Status.Conditions, "Ready")
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, "InvalidVolumes", cond.Reason)
	assert.Contains(t, cond.Message, "/var/run/secrets/marmot")

	assert.True(t, apierrors.IsNotFound(k8sClient.Get(ctx, req.NamespacedName, &batchv1.Job{})), "no Job is built")
	assert.True(t, apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: "bad-volumes-config", Namespace: run.Namespace}, &corev1.ConfigMap{})), "nothing is built")
}

// allWorkloadPods returns the pod spec of every workload the operator builds for run, each built for the kind of Run that produces it.
func allWorkloadPods(run *runsv1alpha1.Run) map[string]corev1.PodSpec {
	cron := run.DeepCopy()
	cron.Spec.Schedule = "0 * * * *"
	return map[string]corev1.PodSpec{
		"job":        buildJob(run, testConfig()).Spec.Template.Spec,
		"cronjob":    buildCronJob(cron, testConfig()).Spec.JobTemplate.Spec.Template.Spec,
		"trigger":    buildTriggerJob(cron, testConfig()).Spec.Template.Spec,
		"teardown":   buildTeardownJob(run, testConfig()).Spec.Template.Spec,
		"deployment": buildDeployment(run, testConfig()).Spec.Template.Spec,
	}
}

// assertRestricted checks spec field by field against every control of the restricted Pod Security Standard, so the pod is admitted to a namespace that enforces it. See https://kubernetes.io/docs/concepts/security/pod-security-standards/.
func assertRestricted(t *testing.T, spec corev1.PodSpec) {
	t.Helper()
	// Baseline: host namespaces.
	assert.False(t, spec.HostNetwork, "hostNetwork")
	assert.False(t, spec.HostPID, "hostPID")
	assert.False(t, spec.HostIPC, "hostIPC")

	// Restricted: only these volume types, which also rules out hostPath.
	for _, v := range spec.Volumes {
		vs := v.VolumeSource
		allowed := vs.ConfigMap != nil || vs.CSI != nil || vs.DownwardAPI != nil || vs.EmptyDir != nil || vs.Ephemeral != nil || vs.PersistentVolumeClaim != nil || vs.Projected != nil || vs.Secret != nil
		assert.True(t, allowed, "volume %s has a type restricted forbids", v.Name)
		assert.Nil(t, vs.HostPath, "hostPath volume %s", v.Name)
	}

	psc := spec.SecurityContext
	require.NotNil(t, psc, "pod securityContext")
	// Restricted: runAsNonRoot true at pod level, so containers need not repeat it.
	require.NotNil(t, psc.RunAsNonRoot)
	assert.True(t, *psc.RunAsNonRoot, "pod runAsNonRoot")
	// Restricted: runAsUser is never 0.
	if psc.RunAsUser != nil {
		assert.NotZero(t, *psc.RunAsUser, "pod runAsUser")
	}
	// Restricted: seccomp RuntimeDefault or Localhost at pod level.
	require.NotNil(t, psc.SeccompProfile, "pod seccompProfile")
	assert.Contains(t, []corev1.SeccompProfileType{corev1.SeccompProfileTypeRuntimeDefault, corev1.SeccompProfileTypeLocalhost}, psc.SeccompProfile.Type)
	// Baseline: SELinux user and role unset, type from the allowed set.
	if psc.SELinuxOptions != nil {
		assert.Empty(t, psc.SELinuxOptions.User)
		assert.Empty(t, psc.SELinuxOptions.Role)
		assert.Contains(t, []string{"", "container_t", "container_init_t", "container_kvm_t", "container_engine_t"}, psc.SELinuxOptions.Type)
	}
	// Baseline: AppArmor unset, RuntimeDefault or Localhost.
	if psc.AppArmorProfile != nil {
		assert.NotEqual(t, corev1.AppArmorProfileTypeUnconfined, psc.AppArmorProfile.Type)
	}
	// Baseline: only the safe sysctls.
	safe := []string{"kernel.shm_rmid_forced", "net.ipv4.ip_local_port_range", "net.ipv4.ip_unprivileged_port_start", "net.ipv4.tcp_syncookies", "net.ipv4.ping_group_range", "net.ipv4.ip_local_reserved_ports", "net.ipv4.tcp_keepalive_time", "net.ipv4.tcp_fin_timeout", "net.ipv4.tcp_keepalive_intvl", "net.ipv4.tcp_keepalive_probes"}
	for _, s := range psc.Sysctls {
		assert.Contains(t, safe, s.Name)
	}

	containers := append(append([]corev1.Container{}, spec.InitContainers...), spec.Containers...)
	require.NotEmpty(t, containers)
	for _, c := range containers {
		sc := c.SecurityContext
		require.NotNil(t, sc, "container %s securityContext", c.Name)
		// Baseline: not privileged, default /proc mount, no host ports.
		assert.True(t, sc.Privileged == nil || !*sc.Privileged, "container %s privileged", c.Name)
		assert.True(t, sc.ProcMount == nil || *sc.ProcMount == corev1.DefaultProcMount, "container %s procMount", c.Name)
		for _, p := range c.Ports {
			assert.Zero(t, p.HostPort, "container %s hostPort", c.Name)
		}
		// Restricted: allowPrivilegeEscalation explicitly false.
		require.NotNil(t, sc.AllowPrivilegeEscalation, "container %s allowPrivilegeEscalation", c.Name)
		assert.False(t, *sc.AllowPrivilegeEscalation, "container %s allowPrivilegeEscalation", c.Name)
		// Restricted: drop ALL and add nothing but NET_BIND_SERVICE.
		require.NotNil(t, sc.Capabilities, "container %s capabilities", c.Name)
		assert.Contains(t, sc.Capabilities.Drop, corev1.Capability("ALL"), "container %s drops ALL", c.Name)
		for _, a := range sc.Capabilities.Add {
			assert.Equal(t, corev1.Capability("NET_BIND_SERVICE"), a, "container %s adds a capability", c.Name)
		}
		// Restricted: a container may not turn runAsNonRoot off or run as UID 0.
		assert.True(t, sc.RunAsNonRoot == nil || *sc.RunAsNonRoot, "container %s runAsNonRoot", c.Name)
		assert.True(t, sc.RunAsUser == nil || *sc.RunAsUser != 0, "container %s runAsUser", c.Name)
		// Restricted: a container seccomp profile, when set, is not Unconfined.
		assert.True(t, sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeUnconfined, "container %s seccomp", c.Name)
		if sc.SELinuxOptions != nil {
			assert.Empty(t, sc.SELinuxOptions.User)
			assert.Empty(t, sc.SELinuxOptions.Role)
		}
		assert.True(t, sc.AppArmorProfile == nil || sc.AppArmorProfile.Type != corev1.AppArmorProfileTypeUnconfined, "container %s appArmor", c.Name)
	}
}

func TestPodMeetsRestrictedSecurityStandard(t *testing.T) {
	for _, run := range []*runsv1alpha1.Run{newTestRun("psa", "test-ns", ""), volumeRun()} {
		for name, spec := range allWorkloadPods(run) {
			t.Run(run.Name+"/"+name, func(t *testing.T) {
				assertRestricted(t, spec)
				// The Marmot image names its user rather than giving a number, so the pod states the number for the kubelet to check.
				assert.Equal(t, int64(10001), *spec.SecurityContext.RunAsUser)
				assert.Equal(t, int64(10001), *spec.SecurityContext.RunAsGroup)
			})
		}
	}
	spec := buildJob(newTestRun("psa", "test-ns", ""), testConfig()).Spec.Template.Spec
	assert.Nil(t, spec.SecurityContext.FSGroup, "no fsGroup without Secrets, so the kubelet changes no volume ownership")
	assert.Nil(t, spec.Containers[0].SecurityContext.ReadOnlyRootFilesystem, "plugins are downloaded into the home directory, so the root filesystem stays writable")
	assert.Equal(t, []string{"marmot", "ingest", "-c", "/config/pipeline.yaml", "--host", "$(MARMOT_HOST)"}, spec.Containers[0].Command)
}

func TestContainerSecurityCoversInitContainers(t *testing.T) {
	spec := corev1.PodSpec{
		InitContainers: []corev1.Container{{Name: "init"}},
		Containers:     []corev1.Container{{Name: "main"}, {Name: "sidecar"}},
	}
	applyContainerSecurity(&spec, newTestRun("psa", "test-ns", ""))
	for _, c := range append(spec.InitContainers, spec.Containers...) {
		assert.Equal(t, defaultContainerSecurityContext(), c.SecurityContext, c.Name)
	}
}

func TestSecurityContextOverridesMerge(t *testing.T) {
	run := volumeRun()
	run.Spec.PodSecurityContext = &corev1.PodSecurityContext{RunAsUser: ptr(int64(65532)), RunAsGroup: ptr(int64(65532)), SupplementalGroups: []int64{2000}}
	run.Spec.SecurityContext = &corev1.SecurityContext{ReadOnlyRootFilesystem: ptr(true), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: []corev1.Capability{"NET_BIND_SERVICE"}}}
	for name, spec := range allWorkloadPods(run) {
		t.Run(name, func(t *testing.T) {
			assertRestricted(t, spec)
			psc := spec.SecurityContext
			assert.Equal(t, int64(65532), *psc.RunAsUser)
			assert.Equal(t, int64(65532), *psc.RunAsGroup)
			assert.Equal(t, []int64{2000}, psc.SupplementalGroups)
			assert.True(t, *psc.RunAsNonRoot, "unset fields keep their defaults")
			assert.Equal(t, corev1.SeccompProfileTypeRuntimeDefault, psc.SeccompProfile.Type)
			assert.Equal(t, int64(10001), *psc.FSGroup)

			sc := spec.Containers[0].SecurityContext
			assert.True(t, *sc.ReadOnlyRootFilesystem)
			assert.False(t, *sc.AllowPrivilegeEscalation, "unset fields keep their defaults")
			assert.Equal(t, []corev1.Capability{"NET_BIND_SERVICE"}, sc.Capabilities.Add)
		})
	}

	// A field set to false counts as set and replaces the default; a namespace enforcing restricted refuses such a pod, as it should.
	run.Spec.PodSecurityContext = &corev1.PodSecurityContext{RunAsNonRoot: ptr(false)}
	assert.False(t, *buildJob(run, testConfig()).Spec.Template.Spec.SecurityContext.RunAsNonRoot)
}

func TestNodePlacementOnAllWorkloads(t *testing.T) {
	sel := map[string]string{"kubernetes.io/arch": "arm64"}
	tol := []corev1.Toleration{{Key: "arch", Operator: corev1.TolerationOpEqual, Value: "arm64", Effect: corev1.TaintEffectNoSchedule}}
	aff := &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "topology.kubernetes.io/zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"eu-a", "eu-b"}}},
		}}},
	}}
	run := newTestRun("place", "test-ns", "")
	run.Spec.NodeSelector, run.Spec.Tolerations, run.Spec.Affinity = sel, tol, aff
	for name, spec := range allWorkloadPods(run) {
		assert.Equal(t, sel, spec.NodeSelector, name)
		assert.Equal(t, tol, spec.Tolerations, name)
		assert.Equal(t, aff, spec.Affinity, name)
	}

	spec := buildJob(newTestRun("anywhere", "test-ns", ""), testConfig()).Spec.Template.Spec
	assert.Nil(t, spec.NodeSelector)
	assert.Nil(t, spec.Tolerations)
	assert.Nil(t, spec.Affinity)
}
