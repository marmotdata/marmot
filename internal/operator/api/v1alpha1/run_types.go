package v1alpha1

import (
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RunSpec defines the desired state of a Run.
// +kubebuilder:validation:XValidation:rule="!(has(self.serve) && self.serve) || !has(self.schedule) || size(self.schedule) == 0",message="a serving Run cannot have a schedule"
type RunSpec struct {
	// Runs is the list of source configurations, identical to CLI YAML format.
	// Each entry maps a source name to its raw configuration.
	// +kubebuilder:validation:Required
	Runs []apiextensionsv1.JSON `json:"runs"`

	// Serve runs the pipeline as a Deployment that ingests when it starts and then stays up answering Marmot's queries for the run marked queryable: true. It dials out to Marmot and listens on no port.
	// +optional
	Serve bool `json:"serve,omitempty"`

	// Schedule is a cron expression. When set, a CronJob is created instead of a one-shot Job.
	// +optional
	Schedule string `json:"schedule,omitempty"`

	// Suspend tells the controller to suspend subsequent executions.
	// Applies only when Schedule is set.
	// +optional
	Suspend *bool `json:"suspend,omitempty"`

	// ConcurrencyPolicy specifies how to treat concurrent executions of a Job.
	// Valid values are Allow, Forbid, Replace.
	// +kubebuilder:validation:Enum=Allow;Forbid;Replace
	// +kubebuilder:default=Forbid
	// +optional
	ConcurrencyPolicy batchv1.ConcurrencyPolicy `json:"concurrencyPolicy,omitempty"`

	// BackoffLimit specifies the number of retries before marking a Job as failed.
	// +kubebuilder:default=3
	// +optional
	BackoffLimit *int32 `json:"backoffLimit,omitempty"`

	// ActiveDeadlineSeconds specifies the duration in seconds relative to the
	// startTime that the Job may be active before the system tries to terminate it.
	// +optional
	ActiveDeadlineSeconds *int64 `json:"activeDeadlineSeconds,omitempty"`

	// SuccessfulJobsHistoryLimit is the number of successful finished CronJobs to retain.
	// +kubebuilder:default=3
	// +optional
	SuccessfulJobsHistoryLimit *int32 `json:"successfulJobsHistoryLimit,omitempty"`

	// FailedJobsHistoryLimit is the number of failed finished CronJobs to retain.
	// +kubebuilder:default=1
	// +optional
	FailedJobsHistoryLimit *int32 `json:"failedJobsHistoryLimit,omitempty"`

	// Env sets environment variables on the ingestion container. Reference credentials from a Secret with valueFrom.secretKeyRef and use them in runs as ${NAME}, so they never appear in the Run or its rendered config.
	// +kubebuilder:validation:XValidation:rule="self.all(e, !e.name.startsWith('MARMOT_'))",message="env must not set MARMOT_ variables; the operator owns them"
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// Volumes mounts Secrets and PersistentVolumeClaims from the Run's namespace into the ingestion container. A Secret is always read-only, for example a client certificate, key and CA; a claim is read-only unless its readOnly is false, for example a database file a plugin reads. No other volume type can be mounted. The kubelet mounts them, so the operator needs no access to Secrets or claims. A community plugin reaches a mounted path only when spec.allow or the pipeline's saved allowances name it.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:XValidation:rule="self.all(a, self.exists_one(b, b.name == a.name))",message="volume names must be unique"
	// +kubebuilder:validation:XValidation:rule="self.all(a, self.exists_one(b, b.mountPath == a.mountPath))",message="volume mountPaths must be unique"
	// +kubebuilder:validation:XValidation:rule="self.all(v, ['/config', '/var/run/secrets/marmot', '/var/run/secrets/kubernetes.io'].all(r, !(v.mountPath == r || v.mountPath.startsWith(r + '/') || r.startsWith(v.mountPath + '/'))))",message="volume mountPath must not overlap /config, /var/run/secrets/marmot or /var/run/secrets/kubernetes.io"
	// +kubebuilder:validation:XValidation:rule="self.all(v, !has(v.persistentVolumeClaim) || ['/config', '/var/run/secrets', '/run/secrets', '/proc', '/sys', '/dev'].all(r, !(v.mountPath == r || v.mountPath.startsWith(r + '/') || r.startsWith(v.mountPath + '/'))))",message="a persistentVolumeClaim mountPath must not overlap /config, /var/run/secrets, /run/secrets, /proc, /sys or /dev"
	// +listType=map
	// +listMapKey=name
	// +optional
	Volumes []RunVolume `json:"volumes,omitempty"`

	// Resources overrides the container resource requirements for the ingestion Job pod.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// PodSecurityContext is merged over the operator's pod security defaults (runAsNonRoot, runAsUser and runAsGroup 10001, a RuntimeDefault seccomp profile and, when volumes are mounted, fsGroup 10001). Each field set here replaces that field's default and unset fields keep theirs.
	// +optional
	PodSecurityContext *corev1.PodSecurityContext `json:"podSecurityContext,omitempty"`

	// SecurityContext is merged over the operator's defaults for every container in the pod (allowPrivilegeEscalation false and capabilities dropping ALL). Each field set here replaces that field's default, so setting capabilities replaces the whole default capabilities.
	// +optional
	SecurityContext *corev1.SecurityContext `json:"securityContext,omitempty"`

	// NodeSelector constrains the nodes the ingestion pod can run on, for example to match the architectures the image is built for.
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Tolerations lets the ingestion pod schedule onto tainted nodes.
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// Affinity sets node affinity, pod affinity and pod anti-affinity rules for the ingestion pod.
	// +optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// PodLabels are additional labels applied to the pod template of the Job or CronJob.
	// +optional
	PodLabels map[string]string `json:"podLabels,omitempty"`

	// PodAnnotations are additional annotations applied to the pod template of the Job or CronJob.
	// +optional
	PodAnnotations map[string]string `json:"podAnnotations,omitempty"`

	// Allow is what the pipeline's owner allows its community plugins beyond what their settings name: private or local endpoints, Unix sockets and local paths. It adds to the allowances saved on the Marmot server and never takes any away. Core plugins ignore it.
	// +optional
	Allow *RunAllow `json:"allow,omitempty"`

	// TeardownOnDelete controls whether all assets created by this pipeline are
	// destroyed when the Run resource is deleted. Defaults to true.
	// +kubebuilder:default=true
	// +optional
	TeardownOnDelete *bool `json:"teardownOnDelete,omitempty"`
}

// RunAllow is what a pipeline's owner allows its community plugins: the same as the allow block of a pipeline file.
type RunAllow struct {
	// Hosts are endpoints as host:port, such as db.internal:5432.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=261
	// +kubebuilder:validation:items:Pattern=`^[^\s/]+:[0-9]{1,5}$`
	// +optional
	Hosts []string `json:"hosts,omitempty"`

	// UnixSockets are absolute paths of Unix sockets a plugin may connect to.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=255
	// +kubebuilder:validation:items:Pattern=`^(/[A-Za-z0-9._-]+)+$`
	// +kubebuilder:validation:XValidation:rule="self.all(p, !p.split('/').exists(s, s == '.' || s == '..') && ['/config', '/var/run/secrets', '/run/secrets'].all(r, !(p == r || p.startsWith(r + '/'))))",message="unixSockets must not contain . or .. segments or be under /config or /var/run/secrets"
	// +optional
	UnixSockets []string `json:"unixSockets,omitempty"`

	// Paths are absolute local files or directories a plugin may open, such as a file mounted from volumes. The plugin reads or changes them as its permissions declare; changing one needs a volume mounted with readOnly false.
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=255
	// +kubebuilder:validation:items:Pattern=`^(/[A-Za-z0-9._-]+)+$`
	// +kubebuilder:validation:XValidation:rule="self.all(p, !p.split('/').exists(s, s == '.' || s == '..') && ['/config', '/var/run/secrets', '/run/secrets'].all(r, !(p == r || p.startsWith(r + '/') || r.startsWith(p + '/'))))",message="paths must not contain . or .. segments or overlap /config or /var/run/secrets"
	// +optional
	Paths []string `json:"paths,omitempty"`
}

// RunVolume mounts a Secret, read-only, or a PersistentVolumeClaim from the Run's namespace into the ingestion container. It names exactly one of the two.
// +kubebuilder:validation:XValidation:rule="self.mountPath.matches('^(/[A-Za-z0-9._-]+)+$')",message="mountPath must be an absolute path below /"
// +kubebuilder:validation:XValidation:rule="self.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="name must be a lowercase DNS label"
// +kubebuilder:validation:XValidation:rule="!self.mountPath.split('/').exists(s, s == '.' || s == '..')",message="mountPath must not contain . or .. segments"
// +kubebuilder:validation:XValidation:rule="has(self.secretName) != has(self.persistentVolumeClaim)",message="a volume names exactly one of secretName or persistentVolumeClaim; no other volume type, hostPath included, can be mounted"
// +kubebuilder:validation:XValidation:rule="!has(self.items) || has(self.secretName)",message="items apply only to a Secret volume"
type RunVolume struct {
	// Name identifies the volume within the Run. It is prefixed with secret- or pvc- on the pod, so it cannot collide with the operator's own volumes.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=56
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// SecretName is the Secret to mount, in the Run's namespace. Its files are always read-only.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// PersistentVolumeClaim is the claim to mount, in the Run's namespace.
	// +optional
	PersistentVolumeClaim *ClaimVolume `json:"persistentVolumeClaim,omitempty"`

	// Items selects keys of the Secret and the file each one is written to. When empty, every key becomes a file named after it.
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Items []SecretKeyPath `json:"items,omitempty"`

	// MountPath is the absolute directory the files appear in. It must not overlap the operator's own mounts (/config, /var/run/secrets/marmot) or /var/run/secrets/kubernetes.io, and a claim's must not overlap /var/run/secrets, /run/secrets, /proc, /sys or /dev either, which the plugin sandbox never opens.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^(/[A-Za-z0-9._-]+)+$`
	MountPath string `json:"mountPath"`
}

// ClaimVolume names a PersistentVolumeClaim to mount.
type ClaimVolume struct {
	// ClaimName is the PersistentVolumeClaim to mount, in the Run's namespace.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ClaimName string `json:"claimName"`

	// ReadOnly mounts the claim read-only. Defaults to true; set it to false only for a plugin whose permissions ask to change files there, and allow the path for that pipeline too.
	// +kubebuilder:default=true
	// +optional
	ReadOnly *bool `json:"readOnly,omitempty"`
}

// SecretKeyPath maps one key of a Secret to a file path inside the mount.
// +kubebuilder:validation:XValidation:rule="self.path.matches('^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$')",message="path must be relative"
// +kubebuilder:validation:XValidation:rule="!self.path.split('/').exists(s, s == '.' || s == '..')",message="path must not contain . or .. segments"
type SecretKeyPath struct {
	// Key is the key in the Secret.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key"`

	// Path is the file path relative to the mount.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`
	Path string `json:"path"`
}

// RunPhase describes the high-level state of a Run.
// +kubebuilder:validation:Enum=Idle;Scheduled;Running;Succeeded;Failed;Suspended
type RunPhase string

const (
	RunPhaseIdle      RunPhase = "Idle"
	RunPhaseScheduled RunPhase = "Scheduled"
	RunPhaseRunning   RunPhase = "Running"
	RunPhaseSucceeded RunPhase = "Succeeded"
	RunPhaseFailed    RunPhase = "Failed"
	RunPhaseSuspended RunPhase = "Suspended"
)

// RunStatus defines the observed state of a Run.
type RunStatus struct {
	// ObservedGeneration reflects the generation of the most recently observed Run spec.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Phase is the high-level summary of the Run state.
	// +optional
	Phase RunPhase `json:"phase,omitempty"`

	// LastRunTime is the last time a Job was started (scheduled or manually triggered).
	// +optional
	LastRunTime *metav1.Time `json:"lastRunTime,omitempty"`

	// LastSuccessfulTime is the last time a Job completed successfully.
	// +optional
	LastSuccessfulTime *metav1.Time `json:"lastSuccessfulTime,omitempty"`

	// Active is the number of currently running Jobs.
	// +optional
	Active int32 `json:"active,omitempty"`

	// Conditions represent the latest available observations of the Run's state.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Schedule",type=string,JSONPath=`.spec.schedule`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Last Run",type=date,JSONPath=`.status.lastRunTime`
// +kubebuilder:printcolumn:name="Teardown",type=boolean,JSONPath=`.spec.teardownOnDelete`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Run is the Schema for the runs API. It declares an ingestion pipeline
// that the operator reconciles into K8s Jobs or CronJobs running `marmot ingest`.
type Run struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RunSpec   `json:"spec,omitempty"`
	Status RunStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RunList contains a list of Run.
type RunList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Run `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Run{}, &RunList{})
}
