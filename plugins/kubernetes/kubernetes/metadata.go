package kubernetes

// ClusterFields represents Kubernetes cluster metadata fields
// +marmot:metadata
type ClusterFields struct {
	Cluster           string `json:"cluster" metadata:"cluster" description:"Configured cluster name"`
	KubernetesVersion string `json:"kubernetes_version" metadata:"kubernetes_version" description:"Kubernetes server version"`
	Platform          string `json:"platform" metadata:"platform" description:"Server platform (e.g. linux/amd64)"`
}

// NamespaceFields represents Kubernetes namespace metadata fields
// +marmot:metadata
type NamespaceFields struct {
	Namespace   string            `json:"namespace" metadata:"namespace" description:"Namespace name"`
	Phase       string            `json:"phase" metadata:"phase" description:"Namespace lifecycle phase (Active, Terminating)"`
	Cluster     string            `json:"cluster" metadata:"cluster" description:"Configured cluster name"`
	CreatedAt   string            `json:"created_at" metadata:"created_at" description:"Resource creation timestamp"`
	Labels      map[string]string `json:"labels" metadata:"labels" description:"Resource labels"`
	Annotations map[string]string `json:"annotations" metadata:"annotations" description:"Resource annotations"`
}

// ServiceFields represents Kubernetes service metadata fields
// +marmot:metadata
type ServiceFields struct {
	Namespace         string `json:"namespace" metadata:"namespace" description:"Namespace the service lives in"`
	ServiceType       string `json:"service_type" metadata:"service_type" description:"Service type (ClusterIP, NodePort, LoadBalancer, ExternalName)"`
	ClusterIP         string `json:"cluster_ip" metadata:"cluster_ip" description:"Cluster IP address (None for headless services)"`
	ExternalName      string `json:"external_name" metadata:"external_name" description:"External DNS name for ExternalName services"`
	Ports             string `json:"ports" metadata:"ports" description:"Exposed ports (name:port/protocol, comma-separated)"`
	Selector          string `json:"selector" metadata:"selector" description:"Pod selector labels (key=value, comma-separated)"`
	LoadBalancerHosts string `json:"load_balancer_hosts" metadata:"load_balancer_hosts" description:"Load balancer ingress hostnames and IPs"`
}

// DeploymentFields represents Kubernetes deployment metadata fields
// +marmot:metadata
type DeploymentFields struct {
	Namespace         string              `json:"namespace" metadata:"namespace" description:"Namespace the deployment lives in"`
	Replicas          int32               `json:"replicas" metadata:"replicas" description:"Desired replica count"`
	ReadyReplicas     int32               `json:"ready_replicas" metadata:"ready_replicas" description:"Number of ready replicas"`
	AvailableReplicas int32               `json:"available_replicas" metadata:"available_replicas" description:"Number of available replicas"`
	UpdatedReplicas   int32               `json:"updated_replicas" metadata:"updated_replicas" description:"Number of replicas updated to the latest pod template"`
	Strategy          string              `json:"strategy" metadata:"strategy" description:"Rollout strategy (RollingUpdate, Recreate)"`
	Paused            bool                `json:"paused" metadata:"paused" description:"Whether rollouts are paused"`
	Images            string              `json:"images" metadata:"images" description:"Container images (comma-separated)"`
	ContainerCount    int                 `json:"container_count" metadata:"container_count" description:"Number of containers in the pod template"`
	ServiceAccount    string              `json:"service_account" metadata:"service_account" description:"Service account the pods run as"`
	ManagedBy         []map[string]string `json:"managed_by" metadata:"managed_by" description:"What defines the workload and would undo a direct change (manager, kind, name, namespace and the key it was read from). Empty when nothing on the workload names a manager"`
}

// StatefulSetFields represents Kubernetes stateful set metadata fields
// +marmot:metadata
type StatefulSetFields struct {
	Namespace       string              `json:"namespace" metadata:"namespace" description:"Namespace the stateful set lives in"`
	Replicas        int32               `json:"replicas" metadata:"replicas" description:"Desired replica count"`
	ReadyReplicas   int32               `json:"ready_replicas" metadata:"ready_replicas" description:"Number of ready replicas"`
	UpdatedReplicas int32               `json:"updated_replicas" metadata:"updated_replicas" description:"Number of replicas updated to the latest pod template"`
	Strategy        string              `json:"strategy" metadata:"strategy" description:"Update strategy (RollingUpdate, OnDelete)"`
	HeadlessService string              `json:"headless_service" metadata:"headless_service" description:"Headless service governing the stateful set"`
	Images          string              `json:"images" metadata:"images" description:"Container images (comma-separated)"`
	ContainerCount  int                 `json:"container_count" metadata:"container_count" description:"Number of containers in the pod template"`
	ServiceAccount  string              `json:"service_account" metadata:"service_account" description:"Service account the pods run as"`
	VolumeClaims    string              `json:"volume_claims" metadata:"volume_claims" description:"Volume claim templates (name:size/storageClass, comma-separated)"`
	ManagedBy       []map[string]string `json:"managed_by" metadata:"managed_by" description:"What defines the workload and would undo a direct change (manager, kind, name, namespace and the key it was read from). Empty when nothing on the workload names a manager"`
}

// CronJobFields represents Kubernetes cron job metadata fields
// +marmot:metadata
type CronJobFields struct {
	Namespace          string              `json:"namespace" metadata:"namespace" description:"Namespace the cron job lives in"`
	Schedule           string              `json:"schedule" metadata:"schedule" description:"Cron schedule expression"`
	Timezone           string              `json:"timezone" metadata:"timezone" description:"Time zone the schedule is evaluated in"`
	Suspended          bool                `json:"suspended" metadata:"suspended" description:"Whether the cron job is suspended"`
	ConcurrencyPolicy  string              `json:"concurrency_policy" metadata:"concurrency_policy" description:"Concurrency policy (Allow, Forbid, Replace)"`
	Images             string              `json:"images" metadata:"images" description:"Container images (comma-separated)"`
	LastScheduleTime   string              `json:"last_schedule_time" metadata:"last_schedule_time" description:"When the cron job last fired"`
	LastSuccessfulTime string              `json:"last_successful_time" metadata:"last_successful_time" description:"When the cron job last completed successfully"`
	ManagedBy          []map[string]string `json:"managed_by" metadata:"managed_by" description:"What defines the workload and would undo a direct change (manager, kind, name, namespace and the key it was read from). Empty when nothing on the workload names a manager"`
}

// PodFields represents Kubernetes pod metadata fields
// +marmot:metadata
type PodFields struct {
	Namespace      string              `json:"namespace" metadata:"namespace" description:"Namespace the pod lives in"`
	Phase          string              `json:"phase" metadata:"phase" description:"Pod lifecycle phase (Pending, Running, Succeeded, Failed)"`
	Node           string              `json:"node" metadata:"node" description:"Node the pod is scheduled on"`
	Images         string              `json:"images" metadata:"images" description:"Container images (comma-separated)"`
	QOSClass       string              `json:"qos_class" metadata:"qos_class" description:"Quality of service class (Guaranteed, Burstable, BestEffort)"`
	ServiceAccount string              `json:"service_account" metadata:"service_account" description:"Service account the pod runs as"`
	RestartCount   int32               `json:"restart_count" metadata:"restart_count" description:"Total container restarts"`
	OwnerKind      string              `json:"owner_kind" metadata:"owner_kind" description:"Kind of the controlling owner (ReplicaSet, StatefulSet, DaemonSet, Job)"`
	OwnerName      string              `json:"owner_name" metadata:"owner_name" description:"Name of the controlling owner"`
	ManagedBy      []map[string]string `json:"managed_by" metadata:"managed_by" description:"What manages the workload the pod belongs to (manager, kind, name, namespace and the key it was read from). Empty when nothing names a manager, absent when the workload could not be read"`
}

// CustomResourceFields represents the metadata fields of any catalogued custom resource
// +marmot:metadata
type CustomResourceFields struct {
	Namespace          string `json:"namespace" metadata:"namespace" description:"Namespace the object lives in, unless it is cluster-scoped"`
	APIVersion         string `json:"api_version" metadata:"api_version" description:"API version the object was read at"`
	Kind               string `json:"kind" metadata:"kind" description:"Object kind"`
	Status             string `json:"status" metadata:"status" description:"Health in the kstatus style (Current, InProgress, Failed, Terminating)"`
	Ready              string `json:"ready" metadata:"ready" description:"Status of the Ready condition (True, False, Unknown)"`
	StatusReason       string `json:"status_reason" metadata:"status_reason" description:"Reason of the condition that decided the status"`
	StatusMessage      string `json:"status_message" metadata:"status_message" description:"Message of the condition that decided the status"`
	Reconciling        bool   `json:"reconciling" metadata:"reconciling" description:"Whether the Reconciling condition is True"`
	Stalled            bool   `json:"stalled" metadata:"stalled" description:"Whether the Stalled condition is True"`
	Generation         int64  `json:"generation" metadata:"generation" description:"Generation of the object's spec"`
	ObservedGeneration int64  `json:"observed_generation" metadata:"observed_generation" description:"Generation the controller last acted on"`
	Suspended          bool   `json:"suspended" metadata:"suspended" description:"Whether spec.suspend is set"`
}

// FluxSourceFields represents the metadata fields the flux profile adds to sources
// +marmot:metadata
type FluxSourceFields struct {
	Interval           string `json:"interval" metadata:"interval" description:"How often the source is checked"`
	URL                string `json:"url" metadata:"url" description:"Repository, registry or chart URL"`
	Ref                string `json:"ref" metadata:"ref" description:"Git or OCI reference followed (e.g. branch:main, tag:v1.2.0)"`
	Provider           string `json:"provider" metadata:"provider" description:"Authentication provider"`
	SourceType         string `json:"source_type" metadata:"source_type" description:"HelmRepository type (default, oci)"`
	BucketName         string `json:"bucket_name" metadata:"bucket_name" description:"Bucket name"`
	Endpoint           string `json:"endpoint" metadata:"endpoint" description:"Bucket endpoint"`
	Chart              string `json:"chart" metadata:"chart" description:"HelmChart chart name"`
	ChartVersion       string `json:"chart_version" metadata:"chart_version" description:"HelmChart version constraint"`
	SourceRef          string `json:"source_ref" metadata:"source_ref" description:"HelmChart source (Kind/namespace/name)"`
	ArtifactRevision   string `json:"artifact_revision" metadata:"artifact_revision" description:"Revision of the last fetched artifact"`
	ArtifactDigest     string `json:"artifact_digest" metadata:"artifact_digest" description:"Digest of the last fetched artifact"`
	ArtifactLastUpdate string `json:"artifact_last_update" metadata:"artifact_last_update" description:"When the artifact last changed"`
}

// FluxKustomizationFields represents the metadata fields the flux profile adds to Kustomizations
// +marmot:metadata
type FluxKustomizationFields struct {
	Interval              string `json:"interval" metadata:"interval" description:"Reconcile interval"`
	Path                  string `json:"path" metadata:"path" description:"Path within the source"`
	SourceRef             string `json:"source_ref" metadata:"source_ref" description:"Source read from (Kind/namespace/name)"`
	DependsOn             string `json:"depends_on" metadata:"depends_on" description:"Kustomizations this one waits for (namespace/name, comma-separated)"`
	Prune                 bool   `json:"prune" metadata:"prune" description:"Whether objects removed from Git are deleted"`
	Wait                  bool   `json:"wait" metadata:"wait" description:"Whether every applied object must become ready"`
	Timeout               string `json:"timeout" metadata:"timeout" description:"Timeout for apply and health checks"`
	TargetNamespace       string `json:"target_namespace" metadata:"target_namespace" description:"Namespace objects are applied to"`
	ServiceAccount        string `json:"service_account" metadata:"service_account" description:"Service account applies run as"`
	LastAppliedRevision   string `json:"last_applied_revision" metadata:"last_applied_revision" description:"Revision last applied successfully"`
	LastAttemptedRevision string `json:"last_attempted_revision" metadata:"last_attempted_revision" description:"Revision last attempted"`
	InventorySize         int    `json:"inventory_size" metadata:"inventory_size" description:"Number of objects in the inventory"`
}

// FluxHelmReleaseFields represents the metadata fields the flux profile adds to HelmReleases
// +marmot:metadata
type FluxHelmReleaseFields struct {
	Interval              string `json:"interval" metadata:"interval" description:"Reconcile interval"`
	Chart                 string `json:"chart" metadata:"chart" description:"Chart name"`
	ChartVersion          string `json:"chart_version" metadata:"chart_version" description:"Chart version constraint"`
	InstalledChartVersion string `json:"installed_chart_version" metadata:"installed_chart_version" description:"Chart version of the newest release"`
	AppVersion            string `json:"app_version" metadata:"app_version" description:"App version of the newest release"`
	ReleaseName           string `json:"release_name" metadata:"release_name" description:"Helm release name"`
	ReleaseStatus         string `json:"release_status" metadata:"release_status" description:"Helm status of the newest release"`
	SourceRef             string `json:"source_ref" metadata:"source_ref" description:"Chart source (Kind/namespace/name)"`
	HelmChart             string `json:"helm_chart" metadata:"helm_chart" description:"HelmChart object built for the release (namespace/name)"`
	DependsOn             string `json:"depends_on" metadata:"depends_on" description:"HelmReleases this one waits for (namespace/name, comma-separated)"`
	TargetNamespace       string `json:"target_namespace" metadata:"target_namespace" description:"Namespace the release is installed to"`
	Timeout               string `json:"timeout" metadata:"timeout" description:"Timeout for Helm actions"`
	LastAttemptedRevision string `json:"last_attempted_revision" metadata:"last_attempted_revision" description:"Chart revision last attempted"`
}
