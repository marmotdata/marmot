package controller

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"

	runsv1alpha1 "github.com/marmotdata/marmot/internal/operator/api/v1alpha1"
)

const (
	// configMountPath is where the pipeline ConfigMap is mounted.
	configMountPath = "/config"
	// serviceAccountMountRoot is the kubelet's own location for ServiceAccount credentials, which a Run's files must never shadow.
	serviceAccountMountRoot = "/var/run/secrets/kubernetes.io"
	// secretVolumePrefix and claimVolumePrefix keep a Run's volume names clear of the operator's own volumes and of each other.
	secretVolumePrefix = "secret-"
	claimVolumePrefix  = "pvc-"
	// secretVolumeMode is group-readable only; the pod's fsGroup lets the non-root ingestion user read it.
	secretVolumeMode int32 = 0o440
	// maxVolumes and maxVolumeItems match the CRD's MaxItems.
	maxVolumes     = 16
	maxVolumeItems = 32
	// maxVolumeNameLength leaves room for secretVolumePrefix within a 63 character volume name.
	maxVolumeNameLength = 56
	// maxObjectNameLength is the longest Secret or PersistentVolumeClaim name, as the CRD allows.
	maxObjectNameLength = 253
)

// volumeNamePattern is a lowercase DNS label, as the CRD requires.
var volumeNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// reservedMountPaths are the paths a Run's volumes may not equal, sit under or contain.
var reservedMountPaths = []string{configMountPath, marmotTokenDir, serviceAccountMountRoot}

// claimRoots are the only directories a claim may be mounted at or under, so a claim the plugin may write to never stands in for the image's programs, libraries or settings.
var claimRoots = []string{"/data", "/mnt"}

// underClaimRoot reports whether p is one of claimRoots or a path under one.
func underClaimRoot(p string) bool {
	for _, r := range claimRoots {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

// validateVolumes repeats the CRD's CEL rules so a Run created with admission validation bypassed or an older CRD still cannot mount over the operator's paths.
func validateVolumes(vols []runsv1alpha1.RunVolume) error {
	names := make(map[string]struct{}, len(vols))
	paths := make(map[string]struct{}, len(vols))
	var errs []error
	if len(vols) > maxVolumes {
		errs = append(errs, fmt.Errorf("at most %d volumes are allowed, got %d", maxVolumes, len(vols)))
	}
	for _, v := range vols {
		claim := v.PersistentVolumeClaim
		switch {
		case v.SecretName == "" && claim == nil:
			errs = append(errs, fmt.Errorf("volume %q names neither a secretName nor a persistentVolumeClaim; no other volume type, hostPath included, can be mounted", v.Name))
		case v.SecretName != "" && claim != nil:
			errs = append(errs, fmt.Errorf("volume %q names both a secretName and a persistentVolumeClaim; name exactly one", v.Name))
		case claim != nil && (claim.ClaimName == "" || len(claim.ClaimName) > maxObjectNameLength):
			errs = append(errs, fmt.Errorf("volume %q needs a persistentVolumeClaim claimName of at most %d characters", v.Name, maxObjectNameLength))
		case len(v.SecretName) > maxObjectNameLength:
			errs = append(errs, fmt.Errorf("volume %q: secretName is longer than %d characters", v.Name, maxObjectNameLength))
		}
		if claim != nil && len(v.Items) > 0 {
			errs = append(errs, fmt.Errorf("volume %q: items apply only to a Secret volume", v.Name))
		}
		if len(v.Name) > maxVolumeNameLength || !volumeNamePattern.MatchString(v.Name) {
			errs = append(errs, fmt.Errorf("volume name %q must be a lowercase DNS label of at most %d characters", v.Name, maxVolumeNameLength))
		}
		if len(v.Items) > maxVolumeItems {
			errs = append(errs, fmt.Errorf("volume %q: at most %d items are allowed", v.Name, maxVolumeItems))
		}
		if _, dup := names[v.Name]; dup {
			errs = append(errs, fmt.Errorf("duplicate volume name %q", v.Name))
		}
		names[v.Name] = struct{}{}

		if err := validateMountPath(v.MountPath); err != nil {
			errs = append(errs, fmt.Errorf("volume %q: %w", v.Name, err))
		} else if claim != nil && !underClaimRoot(v.MountPath) {
			errs = append(errs, fmt.Errorf("volume %q: a persistentVolumeClaim mountPath must be /data, /mnt or a path under one of them, not %q", v.Name, v.MountPath))
		}
		if _, dup := paths[v.MountPath]; dup {
			errs = append(errs, fmt.Errorf("duplicate mountPath %q", v.MountPath))
		}
		paths[v.MountPath] = struct{}{}

		for _, it := range v.Items {
			if it.Key == "" || it.Path == "" || strings.HasPrefix(it.Path, "/") || hasDotSegment(it.Path) {
				errs = append(errs, fmt.Errorf("volume %q: item %q must map to a relative path without . or .. segments", v.Name, it.Key))
			}
		}
	}
	return errors.Join(errs...)
}

func validateMountPath(p string) error {
	if !strings.HasPrefix(p, "/") || p == "/" || strings.HasSuffix(p, "/") || strings.Contains(p, "//") || hasDotSegment(p) || path.Clean(p) != p {
		return fmt.Errorf("mountPath %q must be an absolute, clean path below /", p)
	}
	if r := overlapping(p, reservedMountPaths); r != "" {
		return fmt.Errorf("mountPath %q overlaps %s, which the operator uses", p, r)
	}
	return nil
}

// overlapping returns the first of reserved that p equals, sits under or contains, or "".
func overlapping(p string, reserved []string) string {
	for _, r := range reserved {
		if p == r || strings.HasPrefix(p, r+"/") || strings.HasPrefix(r, p+"/") {
			return r
		}
	}
	return ""
}

func hasDotSegment(p string) bool {
	for _, s := range strings.Split(p, "/") {
		if s == "." || s == ".." {
			return true
		}
	}
	return false
}

// runVolumes returns the pod volumes and mounts for the Run's Secrets and claims, or nothing when they do not validate; the reconciler reports that case and builds no workload. Secrets are always mounted read-only and claims read-only unless the Run sets readOnly to false.
func runVolumes(run *runsv1alpha1.Run) ([]corev1.Volume, []corev1.VolumeMount) {
	if len(run.Spec.Volumes) == 0 || validateVolumes(run.Spec.Volumes) != nil {
		return nil, nil
	}
	mode := secretVolumeMode
	vols := make([]corev1.Volume, 0, len(run.Spec.Volumes))
	mounts := make([]corev1.VolumeMount, 0, len(run.Spec.Volumes))
	for _, v := range run.Spec.Volumes {
		if claim := v.PersistentVolumeClaim; claim != nil {
			readOnly := claim.ReadOnly == nil || *claim.ReadOnly
			name := claimVolumePrefix + v.Name
			vols = append(vols, corev1.Volume{
				Name: name,
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim.ClaimName, ReadOnly: readOnly},
				},
			})
			mounts = append(mounts, corev1.VolumeMount{Name: name, MountPath: v.MountPath, ReadOnly: readOnly})
			continue
		}
		var items []corev1.KeyToPath
		for _, it := range v.Items {
			items = append(items, corev1.KeyToPath{Key: it.Key, Path: it.Path})
		}
		name := secretVolumePrefix + v.Name
		vols = append(vols, corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{SecretName: v.SecretName, Items: items, DefaultMode: &mode},
			},
		})
		mounts = append(mounts, corev1.VolumeMount{Name: name, MountPath: v.MountPath, ReadOnly: true})
	}
	return vols, mounts
}

// mountsClaim reports whether the Run mounts a PersistentVolumeClaim.
func mountsClaim(run *runsv1alpha1.Run) bool {
	for _, v := range run.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			return true
		}
	}
	return false
}
