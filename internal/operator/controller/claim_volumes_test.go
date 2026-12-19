package controller

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	sigsyaml "sigs.k8s.io/yaml"

	runsv1alpha1 "github.com/marmotdata/marmot/internal/operator/api/v1alpha1"
)

func claimVolume(name, claimName, mountPath string, readOnly *bool) runsv1alpha1.RunVolume {
	return runsv1alpha1.RunVolume{Name: name, MountPath: mountPath, PersistentVolumeClaim: &runsv1alpha1.ClaimVolume{ClaimName: claimName, ReadOnly: readOnly}}
}

func findVolume(spec corev1.PodSpec, name string) *corev1.Volume {
	for i := range spec.Volumes {
		if spec.Volumes[i].Name == name {
			return &spec.Volumes[i]
		}
	}
	return nil
}

// A claim is mounted in every workload the operator builds, read-only unless the Run says otherwise, beside the Run's Secrets.
func TestClaimVolumesOnAllWorkloads(t *testing.T) {
	run := communityRun("lakehouse", "")
	run.Spec.Volumes = []runsv1alpha1.RunVolume{
		claimVolume("lakehouse", "kelp-lakehouse", "/data", nil),
		claimVolume("scratch", "kelp-scratch", "/mnt/scratch", ptr(false)),
		claimVolume("archive", "kelp-archive", "/mnt/archive", ptr(true)),
		{Name: "tls", SecretName: "kelp-tls", MountPath: "/etc/kelp"},
	}
	for name, spec := range allWorkloadPods(run) {
		t.Run(name, func(t *testing.T) {
			for _, want := range []struct {
				volume, claim, path string
				readOnly            bool
			}{
				{"pvc-lakehouse", "kelp-lakehouse", "/data", true},
				{"pvc-scratch", "kelp-scratch", "/mnt/scratch", false},
				{"pvc-archive", "kelp-archive", "/mnt/archive", true},
			} {
				v := findVolume(spec, want.volume)
				require.NotNil(t, v, want.volume)
				require.NotNil(t, v.PersistentVolumeClaim, want.volume)
				assert.Nil(t, v.Secret, want.volume)
				assert.Equal(t, corev1.PersistentVolumeClaimVolumeSource{ClaimName: want.claim, ReadOnly: want.readOnly}, *v.PersistentVolumeClaim)
				assert.Contains(t, spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: want.volume, MountPath: want.path, ReadOnly: want.readOnly})
			}
			secret := findVolume(spec, "secret-tls")
			require.NotNil(t, secret)
			require.NotNil(t, secret.Secret)
			assert.Contains(t, spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "secret-tls", MountPath: "/etc/kelp", ReadOnly: true})

			assert.Equal(t, int64(10001), *spec.SecurityContext.FSGroup)
			require.NotNil(t, spec.SecurityContext.FSGroupChangePolicy)
			assert.Equal(t, corev1.FSGroupChangeOnRootMismatch, *spec.SecurityContext.FSGroupChangePolicy)
			assertRestricted(t, spec)
		})
	}
}

// A Run with only Secrets keeps the pod security it had before claims existed.
func TestSecretOnlyRunHasNoFSGroupChangePolicy(t *testing.T) {
	spec := buildJob(volumeRun(), testConfig()).Spec.Template.Spec
	assert.Equal(t, int64(10001), *spec.SecurityContext.FSGroup)
	assert.Nil(t, spec.SecurityContext.FSGroupChangePolicy)
}

// The controller repeats the CRD's rules for claims, so a Run that reached the API without them gets no pod.
func TestValidateClaimVolumesMatchesCRD(t *testing.T) {
	require.NoError(t, validateVolumes([]runsv1alpha1.RunVolume{
		claimVolume("lakehouse", "kelp-lakehouse", "/data", nil),
		claimVolume("scratch", "kelp-scratch", "/mnt/scratch", ptr(false)),
		{Name: "tls", SecretName: "kelp-tls", MountPath: "/var/run/secrets/tls"},
	}))

	withItems := claimVolume("a", "c", "/data", nil)
	withItems.Items = []runsv1alpha1.SecretKeyPath{{Key: "k", Path: "f"}}
	both := claimVolume("a", "c", "/data", nil)
	both.SecretName = "s"
	for name, vols := range map[string][]runsv1alpha1.RunVolume{
		"no source, as a hostPath volume arrives": {{Name: "a", MountPath: "/data"}},
		"secret and claim":                        {both},
		"claim without a name":                    {claimVolume("a", "", "/data", nil)},
		"claim name too long":                     {claimVolume("a", strings.Repeat("c", 254), "/data", nil)},
		"claim with items":                        {withItems},
		"config":                                  {claimVolume("a", "c", "/config", nil)},
		"under config":                            {claimVolume("a", "c", "/config/x", nil)},
		"token":                                   {claimVolume("a", "c", "/var/run/secrets/marmot", nil)},
		"var run secrets":                         {claimVolume("a", "c", "/var/run/secrets", nil)},
		"under var run secrets":                   {claimVolume("a", "c", "/var/run/secrets/tls", nil)},
		"run secrets":                             {claimVolume("a", "c", "/run/secrets", nil)},
		"under run secrets":                       {claimVolume("a", "c", "/run/secrets/db", nil)},
		"parent of run secrets":                   {claimVolume("a", "c", "/run", nil)},
		"proc":                                    {claimVolume("a", "c", "/proc", nil)},
		"under sys":                               {claimVolume("a", "c", "/sys/fs", nil)},
		"dev":                                     {claimVolume("a", "c", "/dev", nil)},
		"root":                                    {claimVolume("a", "c", "/", nil)},
		"relative":                                {claimVolume("a", "c", "data", nil)},
		"dotdot":                                  {claimVolume("a", "c", "/data/../config", nil)},
		"duplicate path":                          {claimVolume("a", "c", "/data", nil), {Name: "b", SecretName: "s", MountPath: "/data"}},
		"outside the roots":                       {claimVolume("a", "c", "/scratch", nil)},
		"binaries":                                {claimVolume("a", "c", "/usr/local/bin", nil)},
		"libraries":                               {claimVolume("a", "c", "/usr/lib", nil)},
		"lib":                                     {claimVolume("a", "c", "/lib/x86_64-linux-gnu", nil)},
		"settings":                                {claimVolume("a", "c", "/etc/ssl", nil)},
		"home":                                    {claimVolume("a", "c", "/home/marmot", nil)},
		"tmp":                                     {claimVolume("a", "c", "/tmp", nil)},
		"root prefix":                             {claimVolume("a", "c", "/database", nil)},
		"mnt prefix":                              {claimVolume("a", "c", "/mntx", nil)},
	} {
		assert.Error(t, validateVolumes(vols), name)
	}
}

// With CEL bypassed, a volume of another type reaches the controller with no source it knows, which it reports on the Run without building anything.
func TestReconcile_RefusesVolumesOfOtherTypes(t *testing.T) {
	scheme := testScheme()
	run := communityRun("host-path", "")
	run.Spec.Volumes = []runsv1alpha1.RunVolume{{Name: "host", MountPath: "/data"}}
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
	assert.Equal(t, "InvalidVolumes", cond.Reason)
	assert.Contains(t, cond.Message, "hostPath included")
	assert.True(t, apierrors.IsNotFound(k8sClient.Get(ctx, req.NamespacedName, &batchv1.Job{})), "no Job is built")
}

// A mounted claim gives a community plugin nothing by itself: the pipeline file carries only the paths spec.allow names, and the sandbox in the pod opens only those, read or read-write as the plugin's permissions declare and the mount allows.
func TestClaimMountAndAllowRenderTogether(t *testing.T) {
	run := communityRun("lakehouse", "")
	run.Spec.Volumes = []runsv1alpha1.RunVolume{claimVolume("lakehouse", "kelp-lakehouse", "/data", nil)}

	var rendered struct {
		Allow *struct {
			Paths []string `json:"paths"`
		} `json:"allow"`
	}
	require.NoError(t, sigsyaml.Unmarshal([]byte(renderPipelineYAML(run)), &rendered))
	assert.Nil(t, rendered.Allow, "mounting a claim allows no path")

	run.Spec.Allow = &runsv1alpha1.RunAllow{Paths: []string{"/data/kelp.duckdb"}}
	require.NoError(t, validateAllow(run.Spec.Allow))
	require.NoError(t, sigsyaml.Unmarshal([]byte(renderPipelineYAML(run)), &rendered))
	require.NotNil(t, rendered.Allow)
	assert.Equal(t, []string{"/data/kelp.duckdb"}, rendered.Allow.Paths)

	spec := buildJob(run, testConfig()).Spec.Template.Spec
	assert.Contains(t, spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "pvc-lakehouse", MountPath: "/data", ReadOnly: true}, "the allowed path stays on a read-only mount unless the Run sets readOnly to false")
}
