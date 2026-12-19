package controller

import (
	"encoding/json"

	corev1 "k8s.io/api/core/v1"

	runsv1alpha1 "github.com/marmotdata/marmot/internal/operator/api/v1alpha1"
)

const (
	// ingestUID is the numeric ID of the marmot user the Marmot image runs as. The Dockerfile names the user rather than giving a number, so the pod states the number for the kubelet to check it is not root.
	ingestUID int64 = 10001
	// ingestGID is the primary group of the marmot user in the Marmot image, and the pod's fsGroup when volumes are mounted.
	ingestGID int64 = 10001
)

// defaultPodSecurityContext meets the restricted Pod Security Standard with no configuration; the fsGroup is only needed so the non-root user can read mounted volumes, and a claim's ownership is changed only when its root does not match already, so a large claim is not walked at every start.
func defaultPodSecurityContext(mountsVolumes, mountsClaim bool) *corev1.PodSecurityContext {
	sc := &corev1.PodSecurityContext{
		RunAsNonRoot:   ptr(true),
		RunAsUser:      ptr(ingestUID),
		RunAsGroup:     ptr(ingestGID),
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
	if mountsVolumes {
		sc.FSGroup = ptr(ingestGID)
	}
	if mountsClaim {
		sc.FSGroupChangePolicy = ptr(corev1.FSGroupChangeOnRootMismatch)
	}
	return sc
}

// defaultContainerSecurityContext is what every container in an ingestion pod gets unless the Run overrides it. The root filesystem stays writable because ingestion downloads its plugins into the image user's home directory and plugins write temporary files.
func defaultContainerSecurityContext() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: ptr(false),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
}

// podSecurityContext returns the defaults with the Run's podSecurityContext merged over them.
func podSecurityContext(run *runsv1alpha1.Run, mountsVolumes, mountsClaim bool) *corev1.PodSecurityContext {
	return mergeOver(defaultPodSecurityContext(mountsVolumes, mountsClaim), run.Spec.PodSecurityContext)
}

// applyContainerSecurity gives every container and init container in spec the defaults with the Run's securityContext merged over them.
func applyContainerSecurity(spec *corev1.PodSpec, run *runsv1alpha1.Run) {
	for i := range spec.InitContainers {
		spec.InitContainers[i].SecurityContext = mergeOver(defaultContainerSecurityContext(), run.Spec.SecurityContext)
	}
	for i := range spec.Containers {
		spec.Containers[i].SecurityContext = mergeOver(defaultContainerSecurityContext(), run.Spec.SecurityContext)
	}
}

// mergeOver replaces each top-level field of def that override sets, comparing their JSON forms so a pointer set to false or zero still counts as set; nested objects such as seccompProfile or capabilities are replaced whole.
func mergeOver[T any](def, override *T) *T {
	if override == nil {
		return def
	}
	var base, over map[string]json.RawMessage
	defJSON, err := json.Marshal(def)
	if err != nil {
		return def
	}
	overJSON, err := json.Marshal(override)
	if err != nil {
		return def
	}
	if json.Unmarshal(defJSON, &base) != nil || json.Unmarshal(overJSON, &over) != nil {
		return def
	}
	for k, v := range over {
		base[k] = v
	}
	merged, err := json.Marshal(base)
	if err != nil {
		return def
	}
	out := new(T)
	if json.Unmarshal(merged, out) != nil {
		return def
	}
	return out
}
