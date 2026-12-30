// Package kubernetes discovers namespaces, services, workloads, and
// cron jobs from Kubernetes clusters. Its Discoverer and DiscoveryConfig
// are exported so cloud-specific plugins (eks, gke) can reuse the
// discovery engine and supply their own authentication.
package kubernetes

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/dynamic"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// listPageSize is the page size for Kubernetes list calls.
const listPageSize = 500

// DiscoveryConfig holds the resource-selection and enrichment options
// shared by every Kubernetes-based plugin. Embed it inline in a plugin
// Config alongside that plugin's connection or auth fields.
type DiscoveryConfig struct {
	pluginsdk.BaseConfig `json:",inline"`

	ClusterName string `json:"cluster_name,omitempty" description:"Cluster name to prefix asset names with. When set, a cluster asset is the root of the tree"`

	Namespaces        []string `json:"namespaces,omitempty" group:"Discovery" description:"Namespaces to discover. Empty or [\"*\"] means all namespaces"`
	ExcludeNamespaces []string `json:"exclude_namespaces,omitempty" group:"Discovery" description:"Namespaces to skip when discovering all namespaces" default:"[\"kube-system\",\"kube-public\",\"kube-node-lease\"]"`
	LabelSelector     string   `json:"label_selector,omitempty" group:"Discovery" description:"Only discover namespaced resources matching this label selector (e.g. team=data)"`

	DiscoverNamespaces   bool `json:"discover_namespaces" group:"Discovery" description:"Discover namespaces" default:"true"`
	DiscoverServices     bool `json:"discover_services" group:"Discovery" description:"Discover services" default:"true"`
	DiscoverDeployments  bool `json:"discover_deployments" group:"Discovery" description:"Discover deployments" default:"true"`
	DiscoverStatefulSets bool `json:"discover_statefulsets" group:"Discovery" label:"Discover StatefulSets" description:"Discover stateful sets" default:"true"`
	DiscoverCronJobs     bool `json:"discover_cronjobs" group:"Discovery" label:"Discover CronJobs" description:"Discover cron jobs, with their recent job runs as run history" default:"true"`
	DiscoverPods         bool `json:"discover_pods" group:"Discovery" description:"Discover pods. Off by default because pods are short-lived and can flood the catalog" default:"false"`

	LabelsToMetadata      bool `json:"labels_to_metadata" group:"Discovery" description:"Include resource labels in asset metadata" default:"true"`
	AnnotationsToMetadata bool `json:"annotations_to_metadata" group:"Discovery" description:"Include resource annotations in asset metadata" default:"false"`
}

// Validate checks the discovery options: at least one resource kind must
// be enabled and the label selector must parse.
func (c *DiscoveryConfig) Validate() error {
	if !c.DiscoverNamespaces && !c.DiscoverServices && !c.DiscoverDeployments &&
		!c.DiscoverStatefulSets && !c.DiscoverCronJobs && !c.DiscoverPods {
		return fmt.Errorf("nothing to discover: enable at least one of discover_namespaces, discover_services, discover_deployments, discover_statefulsets, discover_cronjobs, discover_pods")
	}

	if c.LabelSelector != "" {
		if _, err := labels.Parse(c.LabelSelector); err != nil {
			return fmt.Errorf("invalid label_selector %q: %w", c.LabelSelector, err)
		}
	}

	return nil
}

// Discoverer runs asset discovery against a Kubernetes cluster. Build one
// with a ready client and a DiscoveryConfig, then call Discover.
type Discoverer struct {
	client               k8s.Interface
	config               *DiscoveryConfig
	extraMetadata        map[string]interface{}
	clusterMetadata      map[string]interface{}
	clusterExternalLinks []pluginsdk.AssetExternalLink
	custom               *CustomResources
	// catalogue is what the current run has catalogued, for lineage.
	catalogue *catalogue
	// scope is the cluster by its own id, or empty when that could not be read.
	scope string
	// listed is whether the current run could list anything, and unread and unreadNamespaces are what it could not read.
	listed           bool
	unread           []*unreadGroup
	unreadNamespaces []string
}

// NewDiscoverer returns a Discoverer for the given client and config.
func NewDiscoverer(client k8s.Interface, config *DiscoveryConfig) *Discoverer {
	return &Discoverer{client: client, config: config}
}

// WithMetadata stamps the given key/values onto every discovered asset,
// including the cluster asset. Cloud plugins use it to record where the
// cluster lives (provider, project or account, region), so that context
// is on each asset directly and does not depend on lineage traversal.
func (d *Discoverer) WithMetadata(metadata map[string]interface{}) *Discoverer {
	d.extraMetadata = metadata
	return d
}

// WithClusterMetadata adds metadata to the cluster asset only. Cloud
// plugins use it for cluster-scoped identifiers like the cluster ARN.
// Ignored when no cluster asset is produced (no cluster_name set).
func (d *Discoverer) WithClusterMetadata(metadata map[string]interface{}) *Discoverer {
	d.clusterMetadata = metadata
	return d
}

// WithClusterExternalLinks attaches external links to the cluster asset.
// Cloud plugins use it to link to the cluster in the cloud console.
// Ignored when no cluster asset is produced (no cluster_name set).
func (d *Discoverer) WithClusterExternalLinks(links []pluginsdk.AssetExternalLink) *Discoverer {
	d.clusterExternalLinks = links
	return d
}

// WithCustomResources also catalogues the custom resource types and
// profiles cr holds, and links everything catalogued by owner references
// and by what the profiles know.
func (d *Discoverer) WithCustomResources(cr *CustomResources) *Discoverer {
	d.custom = cr
	return d
}

// Discover discovers namespaces, services, workloads, cron jobs and any
// configured custom resources, and the lineage and run history between
// them.
func (d *Discoverer) Discover(ctx context.Context) (*pluginsdk.DiscoveryResult, error) {
	d.catalogue = newCatalogue(d.assetMRN)
	d.listed, d.unread, d.unreadNamespaces = false, nil, nil
	// The API server must answer before anything is read, since an endpoint that answers 404 to everything would make every configured namespace look missing and the run would withdraw every asset.
	if _, err := d.client.Discovery().ServerVersion(); err != nil {
		return nil, fmt.Errorf("reaching the Kubernetes API server: %w", err)
	}
	namespaces, err := d.listNamespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing namespaces: %w", err)
	}

	if d.scope, err = d.clusterScope(ctx); err != nil {
		return nil, err
	}

	var assets []pluginsdk.Asset
	var lineage []pluginsdk.LineageEdge
	var runHistory []pluginsdk.AssetRunHistory

	// The cluster itself is an asset when it has a name; there is no
	// reliable way to identify a cluster from inside the API, so an
	// unnamed cluster stays implicit.
	if d.config.ClusterName != "" {
		assets = append(assets, d.createClusterAsset())
	}

	if d.config.DiscoverNamespaces {
		for _, ns := range namespaces {
			assets = append(assets, d.createNamespaceAsset(ns))
			d.catalogue.add(&record{kind: "Namespace", assetType: "Namespace", name: ns.Name, labels: ns.Labels})
			if d.config.ClusterName != "" {
				lineage = append(lineage, pluginsdk.LineageEdge{
					Source: d.clusterMRN(),
					Target: d.assetMRN("Namespace", ns.Name),
					Type:   "CONTAINS",
				})
			}
		}
	}

	for _, ns := range namespaces {
		nsAssets, nsLineage, nsRunHistory := d.discoverNamespace(ctx, ns.Name)
		assets = append(assets, nsAssets...)
		lineage = append(lineage, nsLineage...)
		runHistory = append(runHistory, nsRunHistory...)
	}

	if d.custom != nil {
		names := make([]string, 0, len(namespaces))
		for _, ns := range namespaces {
			names = append(names, ns.Name)
		}
		crAssets, crLineage, err := d.discoverCustom(ctx, names)
		if err != nil {
			return nil, err
		}
		assets = append(assets, crAssets...)
		lineage = append(lineage, crLineage...)
		for _, p := range d.custom.profiles {
			lineage = append(lineage, p.lineage(d.catalogue)...)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(d.unread) > 0 && !d.listed && !d.config.DiscoverNamespaces {
		return nil, fmt.Errorf("nothing could be read: %w", d.unread[0].err)
	}
	lineage = append(lineage, d.catalogue.ownerLineage()...)
	lineage = dedupeLineage(lineage)

	log.Info().
		Int("assets", len(assets)).
		Int("lineage", len(lineage)).
		Int("run_history", len(runHistory)).
		Msg("Kubernetes discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:     assets,
		Lineage:    lineage,
		RunHistory: runHistory,
		NotRead:    d.notReadParts(),
	}, nil
}

// workloadRef is a discovered workload that services can select.
type workloadRef struct {
	assetType string
	name      string
	podLabels map[string]string
}

// discoverNamespace discovers the configured resource kinds within a
// single namespace and links them together. A kind that cannot be listed
// is noted as not read and does not stop the others.
func (d *Discoverer) discoverNamespace(ctx context.Context, namespace string) ([]pluginsdk.Asset, []pluginsdk.LineageEdge, []pluginsdk.AssetRunHistory) {
	var assets []pluginsdk.Asset
	var lineage []pluginsdk.LineageEdge
	var runHistory []pluginsdk.AssetRunHistory
	var workloads []workloadRef

	if d.config.DiscoverDeployments {
		deployments, err := d.listDeployments(ctx, namespace)
		d.sawList("deployments.apps", "Deployment", namespace, err)
		for _, dep := range deployments {
			assets = append(assets, d.createDeploymentAsset(dep))
			d.catalogue.addObject("apps", "Deployment", dep.ObjectMeta)
			lineage = append(lineage, d.namespaceEdge("Deployment", namespace, dep.Name)...)
			workloads = append(workloads, workloadRef{"Deployment", dep.Name, dep.Spec.Template.Labels})
		}
	}

	if d.config.DiscoverStatefulSets {
		statefulSets, err := d.listStatefulSets(ctx, namespace)
		d.sawList("statefulsets.apps", "StatefulSet", namespace, err)
		for _, sts := range statefulSets {
			assets = append(assets, d.createStatefulSetAsset(sts))
			d.catalogue.addObject("apps", "StatefulSet", sts.ObjectMeta)
			lineage = append(lineage, d.namespaceEdge("StatefulSet", namespace, sts.Name)...)
			workloads = append(workloads, workloadRef{"StatefulSet", sts.Name, sts.Spec.Template.Labels})
		}
	}

	if d.config.DiscoverServices {
		services, err := d.listServices(ctx, namespace)
		d.sawList("services", "Service", namespace, err)
		for _, svc := range services {
			assets = append(assets, d.createServiceAsset(svc))
			d.catalogue.addObject("", "Service", svc.ObjectMeta)
			lineage = append(lineage, d.namespaceEdge("Service", namespace, svc.Name)...)

			for _, w := range workloads {
				if serviceSelects(svc, w.podLabels) {
					lineage = append(lineage, pluginsdk.LineageEdge{
						Source: d.assetMRN("Service", namespace, svc.Name),
						Target: d.assetMRN(w.assetType, namespace, w.name),
						Type:   "EXPOSES",
					})
				}
			}
		}
	}

	if d.config.DiscoverCronJobs {
		cronJobs, err := d.listCronJobs(ctx, namespace)
		d.sawList("cronjobs.batch", "CronJob", namespace, err)

		jobsByCronJob := map[string][]batchv1.Job{}
		if len(cronJobs) > 0 {
			jobsByCronJob, err = d.mapJobsToCronJobs(ctx, namespace)
			if err != nil {
				log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to list jobs; skipping cron job run history")
			}
		}

		for _, cj := range cronJobs {
			assets = append(assets, d.createCronJobAsset(cj))
			d.catalogue.addObject("batch", "CronJob", cj.ObjectMeta)
			lineage = append(lineage, d.namespaceEdge("CronJob", namespace, cj.Name)...)

			if runs := cronJobRunHistory(d.assetMRN("CronJob", namespace, cj.Name), namespace, cj.Name, jobsByCronJob[cj.Name]); len(runs.Runs) > 0 {
				runHistory = append(runHistory, runs)
			}
		}
	}

	if d.config.DiscoverPods {
		pods, err := d.listPods(ctx, namespace)
		d.sawList("pods", "Pod", namespace, err)

		owners := newOwnerIndex(d, namespace)
		for _, pod := range pods {
			asset := d.createPodAsset(pod)
			if managers, ok := owners.managers(ctx, "Pod", &pod.ObjectMeta); ok {
				asset.Metadata["managed_by"] = managedByMetadata(managers)
			}
			assets = append(assets, asset)
			d.catalogue.addObject("", "Pod", pod.ObjectMeta)
			lineage = append(lineage, d.namespaceEdge("Pod", namespace, pod.Name)...)

			ownerKind, ownerName := podController(pod)
			switch ownerKind {
			case "ReplicaSet":
				if deployment := owners.deploymentOf(ctx, ownerName); deployment != "" && d.config.DiscoverDeployments {
					lineage = append(lineage, pluginsdk.LineageEdge{
						Source: d.assetMRN("Deployment", namespace, deployment),
						Target: d.assetMRN("Pod", namespace, pod.Name),
						Type:   "CONTAINS",
					})
				}
			case "StatefulSet":
				if d.config.DiscoverStatefulSets {
					lineage = append(lineage, pluginsdk.LineageEdge{
						Source: d.assetMRN("StatefulSet", namespace, ownerName),
						Target: d.assetMRN("Pod", namespace, pod.Name),
						Type:   "CONTAINS",
					})
				}
			}
		}
	}

	return assets, lineage, runHistory
}

// listNamespaces resolves the namespaces to discover: the configured
// list when set, otherwise all namespaces minus the excluded ones.
// A "*" entry means all namespaces, same as leaving the list empty.
func (d *Discoverer) listNamespaces(ctx context.Context) ([]corev1.Namespace, error) {
	if len(d.config.Namespaces) > 0 && !slices.Contains(d.config.Namespaces, "*") {
		var namespaces []corev1.Namespace
		var forbidden error
		for i, name := range d.config.Namespaces {
			if slices.Contains(d.config.Namespaces[:i], name) {
				continue
			}
			ns, err := d.client.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				log.Warn().Str("namespace", name).Msg("Configured namespace does not exist; skipping it")
				continue
			}
			if apierrors.IsForbidden(err) {
				// Without namespace assets only the name is needed, and the role may still allow the lists in the namespace.
				if !d.config.DiscoverNamespaces {
					namespaces = append(namespaces, corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
					continue
				}
				log.Warn().Err(err).Str("namespace", name).Msg("Configured namespace may not be read")
				d.unreadNamespaces = append(d.unreadNamespaces, name)
				forbidden = fmt.Errorf("getting configured namespace %q: %w", name, err)
				continue
			}
			// Any other error fails the run, since succeeding without the namespace would withdraw every asset an earlier run found in it.
			if err != nil {
				return nil, fmt.Errorf("getting configured namespace %q: %w", name, err)
			}
			namespaces = append(namespaces, *ns)
		}
		if len(namespaces) == 0 && forbidden != nil {
			return nil, forbidden
		}
		return namespaces, nil
	}

	excluded := make(map[string]bool, len(d.config.ExcludeNamespaces))
	for _, name := range d.config.ExcludeNamespaces {
		excluded[name] = true
	}

	var namespaces []corev1.Namespace
	opts := metav1.ListOptions{Limit: listPageSize}
	for {
		page, err := d.client.CoreV1().Namespaces().List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, ns := range page.Items {
			if !excluded[ns.Name] {
				namespaces = append(namespaces, ns)
			}
		}
		if page.Continue == "" {
			return namespaces, nil
		}
		opts.Continue = page.Continue
	}
}

func (d *Discoverer) listServices(ctx context.Context, namespace string) ([]corev1.Service, error) {
	var services []corev1.Service
	opts := metav1.ListOptions{LabelSelector: d.config.LabelSelector, Limit: listPageSize}
	for {
		page, err := d.client.CoreV1().Services(namespace).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		services = append(services, page.Items...)
		if page.Continue == "" {
			return services, nil
		}
		opts.Continue = page.Continue
	}
}

func (d *Discoverer) listDeployments(ctx context.Context, namespace string) ([]appsv1.Deployment, error) {
	var deployments []appsv1.Deployment
	opts := metav1.ListOptions{LabelSelector: d.config.LabelSelector, Limit: listPageSize}
	for {
		page, err := d.client.AppsV1().Deployments(namespace).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		deployments = append(deployments, page.Items...)
		if page.Continue == "" {
			return deployments, nil
		}
		opts.Continue = page.Continue
	}
}

func (d *Discoverer) listStatefulSets(ctx context.Context, namespace string) ([]appsv1.StatefulSet, error) {
	var statefulSets []appsv1.StatefulSet
	opts := metav1.ListOptions{LabelSelector: d.config.LabelSelector, Limit: listPageSize}
	for {
		page, err := d.client.AppsV1().StatefulSets(namespace).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		statefulSets = append(statefulSets, page.Items...)
		if page.Continue == "" {
			return statefulSets, nil
		}
		opts.Continue = page.Continue
	}
}

func (d *Discoverer) listCronJobs(ctx context.Context, namespace string) ([]batchv1.CronJob, error) {
	var cronJobs []batchv1.CronJob
	opts := metav1.ListOptions{LabelSelector: d.config.LabelSelector, Limit: listPageSize}
	for {
		page, err := d.client.BatchV1().CronJobs(namespace).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		cronJobs = append(cronJobs, page.Items...)
		if page.Continue == "" {
			return cronJobs, nil
		}
		opts.Continue = page.Continue
	}
}

func (d *Discoverer) listPods(ctx context.Context, namespace string) ([]corev1.Pod, error) {
	var pods []corev1.Pod
	opts := metav1.ListOptions{LabelSelector: d.config.LabelSelector, Limit: listPageSize}
	for {
		page, err := d.client.CoreV1().Pods(namespace).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		pods = append(pods, page.Items...)
		if page.Continue == "" {
			return pods, nil
		}
		opts.Continue = page.Continue
	}
}

// mapJobsToCronJobs groups jobs by the cron job that owns them, for
// run history. Jobs without a cron job owner (one-off jobs) are skipped.
func (d *Discoverer) mapJobsToCronJobs(ctx context.Context, namespace string) (map[string][]batchv1.Job, error) {
	result := make(map[string][]batchv1.Job)
	opts := metav1.ListOptions{Limit: listPageSize}
	for {
		page, err := d.client.BatchV1().Jobs(namespace).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, job := range page.Items {
			for _, ref := range job.OwnerReferences {
				if ref.Controller != nil && *ref.Controller && ref.Kind == "CronJob" {
					result[ref.Name] = append(result[ref.Name], job)
				}
			}
		}
		if page.Continue == "" {
			return result, nil
		}
		opts.Continue = page.Continue
	}
}

// namespaceEdge links a namespaced resource to its namespace asset.
// Skipped when namespaces are not discovered, to avoid dangling edges.
func (d *Discoverer) namespaceEdge(assetType, namespace, name string) []pluginsdk.LineageEdge {
	if !d.config.DiscoverNamespaces {
		return nil
	}
	return []pluginsdk.LineageEdge{{
		Source: d.assetMRN("Namespace", namespace),
		Target: d.assetMRN(assetType, namespace, name),
		Type:   "CONTAINS",
	}}
}

// serviceSelects reports whether the service's selector matches a
// workload's pod template labels.
func serviceSelects(svc corev1.Service, podLabels map[string]string) bool {
	if len(svc.Spec.Selector) == 0 {
		return false
	}
	return labels.SelectorFromSet(svc.Spec.Selector).Matches(labels.Set(podLabels))
}

// podController returns the kind and name of the pod's controlling owner.
func podController(pod corev1.Pod) (kind, name string) {
	for _, ref := range pod.OwnerReferences {
		if ref.Controller != nil && *ref.Controller {
			return ref.Kind, ref.Name
		}
	}
	return "", ""
}

// Config for the standalone Kubernetes plugin: discovery options plus a
// kubeconfig or direct host/token connection.
type Config struct {
	DiscoveryConfig `json:",inline"`

	KubeconfigPath string `json:"kubeconfig_path,omitempty" file:"true" label:"Kubeconfig path" description:"Path to a kubeconfig file on the machine the plugin runs on"`
	Context        string `json:"context,omitempty" label:"Context" description:"Kubeconfig context. Defaults to the current context"`

	Host          string `json:"host,omitempty" label:"API server URL" description:"Address of the cluster's API server" validate:"omitempty,url"`
	Token         string `json:"token,omitempty" label:"Token" description:"Bearer token, typically a service account token" sensitive:"true"`
	CACertificate string `json:"ca_certificate,omitempty" label:"CA certificate" description:"PEM certificate of the API server's CA"`

	// Federation signs in to the API server at Host with Marmot's own
	// identity: the host mints a token bound to that API server on every
	// call, which the API server's JWT authenticator verifies against
	// Marmot's published keys.
	pluginsdk.Federation `json:",inline"`

	// identityTokenFile is the Marmot identity token the host keeps fresh
	// for this call, set by attachIdentity.
	identityTokenFile string

	// Resources and Profiles live here rather than in DiscoveryConfig for
	// the reason Tools does: the cloud plugins do not build a dynamic
	// client, so they would silently ignore them.
	Resources []ResourceType `json:"resources,omitempty" group:"Custom resources" description:"Extra resource types to catalog, such as CRDs, read through the dynamic client"`
	Profiles  []string       `json:"profiles,omitempty" group:"Custom resources" description:"Built-in profiles whose objects to catalog and watch, such as flux, each adding resource types and lineage for one family of CRDs. Their tools are on whenever the cluster serves their types"`

	// Tools lives here rather than in DiscoveryConfig so the cloud
	// plugins, which embed that, gain no tool settings until they
	// implement tools themselves.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner"`
}

// Example configuration for the plugin
var _ = `
cluster_name: "prod"
namespaces:
  - "payments"
  - "orders"
discover_pods: false
tags:
  - "kubernetes"
  - "${labels.team}"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "kubernetes",
		MarmotVersion: ">=0.17.0",
		Name:          "Kubernetes",
		Description:   "Discover namespaces, services, workloads, cron jobs and custom resources, such as Flux's, from Kubernetes clusters",
		Icon:          "kubernetes",
		Category:      "compute",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Run History", "Unread Parts"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		// Marmot's own identity, where the API server trusts its issuer,
		// leaves no token to create or rotate. With none of these settings
		// the plugin signs in as the service account of the cluster it runs
		// in. That needs nothing set up, so it is recommended wherever the
		// host runs in a cluster, and Marmot's identity everywhere else.
		SignIn: []pluginsdk.SignInMethod{
			{ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot, Fields: []string{"host", "ca_certificate"}, Required: []string{"host"},
				Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "host", Trust: apiServerTrust}, Recommended: 2},
			{ID: "in-cluster", Identity: pluginsdk.SignInIdentityKubernetes, Recommended: 1},
			{ID: "token", Label: "API server and token", Description: "Paste a server URL and a token.", Fields: []string{"host", "token", "ca_certificate"}, Required: []string{"host", "token"}},
			{ID: "kubeconfig", Label: "Kubeconfig file", Description: "Point to a kubeconfig on the server.", Fields: []string{"kubeconfig_path", "context"}, Required: []string{"kubeconfig_path"}},
		},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ClusterFields{}, "Cluster",
				"Kubernetes cluster metadata fields"),
			pluginsdk.AssetSchemaOf(NamespaceFields{}, "Namespace",
				"Kubernetes namespace metadata fields"),
			pluginsdk.AssetSchemaOf(ServiceFields{}, "Service",
				"Kubernetes service metadata fields"),
			pluginsdk.AssetSchemaOf(DeploymentFields{}, "Deployment",
				"Kubernetes deployment metadata fields"),
			pluginsdk.AssetSchemaOf(StatefulSetFields{}, "Stateful Set",
				"Kubernetes stateful set metadata fields"),
			pluginsdk.AssetSchemaOf(CronJobFields{}, "Cron Job",
				"Kubernetes cron job metadata fields"),
			pluginsdk.AssetSchemaOf(PodFields{}, "Pod",
				"Kubernetes pod metadata fields"),
			pluginsdk.AssetSchemaOf(CustomResourceFields{}, "Custom Resource",
				"Fields every catalogued custom resource carries, read from its conditions and generations"),
			pluginsdk.AssetSchemaOf(FluxSourceFields{}, "Flux Source",
				"Extra fields the flux profile adds to GitRepository, OCIRepository, HelmRepository, HelmChart and Bucket assets"),
			pluginsdk.AssetSchemaOf(FluxKustomizationFields{}, "Flux Kustomization",
				"Extra fields the flux profile adds to Kustomization assets"),
			pluginsdk.AssetSchemaOf(FluxHelmReleaseFields{}, "Flux HelmRelease",
				"Extra fields the flux profile adds to HelmRelease assets"),
		},
	}
}

// Source implements the standalone Kubernetes plugin.
type Source struct {
	config  *Config
	client  k8s.Interface
	dynamic dynamic.Interface
}

// Validate validates the plugin configuration.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	if err := config.DiscoveryConfig.Validate(); err != nil && !config.hasCustomResources() {
		return nil, err
	}
	if err := config.validateCustomResources(); err != nil {
		return nil, err
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}

	if config.Audience != "" {
		// Field by field, so the form highlights the setting.
		if config.Host == "" {
			return nil, pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: "host", Message: "host is required to sign in with Marmot's identity"}}}
		}
		if config.Token != "" {
			return nil, pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: "token", Message: "token and Marmot's identity are separate authentication methods: set one or the other"}}}
		}
		// The audience is bound to the API server the token goes to, never
		// taken from the config: the host derives it the same way.
		audience, _, err := pluginsdk.DeriveAudience(Meta().SignIn, rawConfig)
		if err != nil {
			return nil, err
		}
		pluginsdk.SetAudience(rawConfig, audience)
	}
	if config.Host != "" && config.Token == "" && config.Audience == "" {
		return nil, fmt.Errorf("token is required when host is set")
	}
	if config.Token != "" && config.Host == "" {
		return nil, fmt.Errorf("host is required when token is set")
	}
	if config.Host != "" && (config.KubeconfigPath != "" || config.Context != "") {
		return nil, fmt.Errorf("host/token and kubeconfig_path/context are separate authentication methods: set one or the other")
	}

	s.config = config
	return rawConfig, nil
}

// Discover builds a client from the plugin config and runs discovery.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	s.config = config
	if err := config.attachIdentity(ctx); err != nil {
		return nil, err
	}

	if s.client == nil {
		client, err := newClient(config)
		if err != nil {
			return nil, fmt.Errorf("creating Kubernetes client: %w", err)
		}
		s.client = client
	}

	d := NewDiscoverer(s.client, &config.DiscoveryConfig)
	if config.hasCustomResources() {
		dyn := s.dynamic
		if dyn == nil {
			if dyn, err = newDynamicClient(config, "marmot-plugin-kubernetes/discovery", "discovery"); err != nil {
				return nil, fmt.Errorf("creating Kubernetes dynamic client: %w", err)
			}
		}
		d.WithCustomResources(NewCustomResources(dyn, s.client.Discovery(), config.Resources, config.Profiles))
	}
	result, err := d.Discover(ctx)
	if err != nil {
		return nil, err
	}
	if binding, ok := apiServerBinding(config); ok {
		result.ZoneBindings = append(result.ZoneBindings, binding)
	}
	return result, nil
}

// apiServerBinding binds the API server of a direct host and token connection to the configured zone. A kubeconfig or in-cluster connection names no host the plugin controls, so it gets no binding.
func apiServerBinding(config *Config) (pluginsdk.ZoneBinding, bool) {
	if config.Host == "" {
		return pluginsdk.ZoneBinding{}, false
	}
	u, err := url.Parse(config.Host)
	if err != nil || u.Hostname() == "" {
		return pluginsdk.ZoneBinding{}, false
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	return pluginsdk.ZoneBinding{
		Provider: "Kubernetes",
		Host:     net.JoinHostPort(strings.ToLower(u.Hostname()), port),
		Zone:     config.Zone,
	}, true
}

// newClient builds a Kubernetes client from the plugin configuration.
// A host/token pair connects directly; otherwise it prefers in-cluster
// config, then falls back to the default kubeconfig loading rules.
func newClient(config *Config) (k8s.Interface, error) {
	restConfig, err := buildRestConfig(config)
	if err != nil {
		return nil, err
	}
	return k8s.NewForConfig(restConfig)
}

// attachIdentity points a config that signs in with Marmot's identity at
// the token file the host keeps fresh for this call. A call that carries
// none is refused before any request, rather than sent unauthenticated.
func (c *Config) attachIdentity(ctx context.Context) error {
	if c.Audience == "" {
		return nil
	}
	file, ok := pluginsdk.IdentityTokenFile(ctx)
	if !ok {
		return pluginsdk.ErrNoIdentityToken
	}
	c.identityTokenFile = file
	return nil
}

// apiServerTrust is what a cluster admin sets so the API server accepts
// this pipeline's tokens, as the host shows it with its values filled in.
var apiServerTrust = []pluginsdk.TrustStep{
	{
		Title:    "Trust Marmot's issuer in the API server",
		Text:     "Pass this file to the API server with --authentication-config (Kubernetes 1.30 or later). On EKS, add Marmot as an OIDC identity provider instead. GKE does not take another issuer.",
		Filename: "authentication-config.yaml",
		Language: "yaml",
		Code: `apiVersion: apiserver.config.k8s.io/v1beta1
kind: AuthenticationConfiguration
jwt:
  - issuer:
      url: {{issuer}}
      audiences:
        - {{audience}}
    claimMappings:
      username:
        claim: sub
        prefix: "marmot:"`,
	},
	{
		Title:    "Let this pipeline read the cluster",
		Filename: "marmot-pipeline.yaml",
		Language: "yaml",
		Code: `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: marmot-pipeline
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: view
subjects:
  - apiGroup: rbac.authorization.k8s.io
    kind: User
    name: "marmot:{{subject}}"`,
	},
}

func buildRestConfig(config *Config) (*rest.Config, error) {
	if config.Host != "" {
		restConfig := &rest.Config{
			Host:        config.Host,
			BearerToken: config.Token,
		}
		// client-go re-reads the file as the host rewrites it while the
		// call runs.
		if config.identityTokenFile != "" {
			restConfig.BearerToken, restConfig.BearerTokenFile = "", config.identityTokenFile
		}
		if config.CACertificate != "" {
			restConfig.TLSClientConfig = rest.TLSClientConfig{CAData: []byte(config.CACertificate)}
		}
		return restConfig, nil
	}

	if config.KubeconfigPath == "" && config.Context == "" {
		if restConfig, err := rest.InClusterConfig(); err == nil {
			return restConfig, nil
		}
	}

	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = config.KubeconfigPath
	overrides := &clientcmd.ConfigOverrides{CurrentContext: config.Context}
	restConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("no usable connection: set host and token to connect to a remote cluster, or kubeconfig_path to point at a kubeconfig file (in-cluster and default kubeconfig are both unavailable): %w", err)
	}
	return restConfig, nil
}

func (c *Config) hasCustomResources() bool {
	return len(c.Resources) > 0 || len(c.Profiles) > 0
}

func (c *Config) validateCustomResources() error {
	for _, t := range c.Resources {
		if err := t.validate(); err != nil {
			return err
		}
	}
	for _, name := range c.Profiles {
		if profileNamed(name) == nil {
			return fmt.Errorf("profiles: %q is not a built-in profile, which are: %s", name, strings.Join(profileNames(), ", "))
		}
	}
	return nil
}

// newDynamicClient builds the dynamic client custom resources are read and
// changed through. Like the typed clients for tools and triggers, it never
// impersonates, and names what it is for in its User-Agent.
func newDynamicClient(config *Config, userAgent, purpose string) (dynamic.Interface, error) {
	restConfig, err := buildRestConfig(config)
	if err != nil {
		return nil, err
	}
	imp := restConfig.Impersonate
	if purpose != "discovery" && (imp.UserName != "" || imp.UID != "" || len(imp.Groups) > 0 || len(imp.Extra) > 0) {
		return nil, fmt.Errorf("the kubeconfig impersonates %q, which %s never do: use a kubeconfig that does not", imp.UserName, purpose)
	}
	restConfig = rest.CopyConfig(restConfig)
	restConfig.UserAgent = userAgent
	return dynamic.NewForConfig(restConfig)
}
