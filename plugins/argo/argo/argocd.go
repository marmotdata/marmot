package argo

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
)

type appSource struct {
	RepoURL        string `json:"repoURL"`
	Path           string `json:"path"`
	TargetRevision string `json:"targetRevision"`
	Chart          string `json:"chart"`
	Ref            string `json:"ref"`
}

type appDestination struct {
	Server    string `json:"server"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type syncPolicy struct {
	Automated *struct {
		Enabled  *bool `json:"enabled"`
		Prune    bool  `json:"prune"`
		SelfHeal bool  `json:"selfHeal"`
	} `json:"automated"`
}

type appSpec struct {
	Project     string         `json:"project"`
	Source      *appSource     `json:"source"`
	Sources     []appSource    `json:"sources"`
	Destination appDestination `json:"destination"`
	SyncPolicy  *syncPolicy    `json:"syncPolicy"`
}

type resourceStatus struct {
	Group     string `json:"group"`
	Version   string `json:"version"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	Health    *struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	} `json:"health"`
}

type revisionHistory struct {
	ID              int64      `json:"id"`
	Revision        string     `json:"revision"`
	Revisions       []string   `json:"revisions"`
	DeployedAt      string     `json:"deployedAt"`
	DeployStartedAt string     `json:"deployStartedAt"`
	Source          *appSource `json:"source"`
	InitiatedBy     *struct {
		Username  string `json:"username"`
		Automated bool   `json:"automated"`
	} `json:"initiatedBy"`
}

type appCondition struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type appStatus struct {
	Sync struct {
		Status    string   `json:"status"`
		Revision  string   `json:"revision"`
		Revisions []string `json:"revisions"`
	} `json:"sync"`
	Health struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	} `json:"health"`
	Resources      []resourceStatus  `json:"resources"`
	History        []revisionHistory `json:"history"`
	Conditions     []appCondition    `json:"conditions"`
	OperationState *struct {
		Phase      string `json:"phase"`
		Message    string `json:"message"`
		StartedAt  string `json:"startedAt"`
		FinishedAt string `json:"finishedAt"`
	} `json:"operationState"`
	ReconciledAt string `json:"reconciledAt"`
}

type application struct {
	Metadata objectMeta `json:"metadata"`
	Spec     appSpec    `json:"spec"`
	Status   appStatus  `json:"status"`
}

// sources returns an application's sources, single or multiple.
func (a application) sources() []appSource {
	if len(a.Spec.Sources) > 0 {
		return a.Spec.Sources
	}
	if a.Spec.Source != nil {
		return []appSource{*a.Spec.Source}
	}
	return nil
}

func (a application) autoSync() bool {
	p := a.Spec.SyncPolicy
	if p == nil || p.Automated == nil {
		return false
	}
	return p.Automated.Enabled == nil || *p.Automated.Enabled
}

func (a application) operationRunning() bool {
	op := a.Status.OperationState
	return op != nil && (op.Phase == "Running" || op.Phase == "Terminating")
}

type projectDestination struct {
	Server    string `json:"server"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type appProject struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		Description      string               `json:"description"`
		SourceRepos      []string             `json:"sourceRepos"`
		Destinations     []projectDestination `json:"destinations"`
		SourceNamespaces []string             `json:"sourceNamespaces"`
	} `json:"spec"`
}

func (c *client) listApplications(ctx context.Context, projects []string) ([]application, error) {
	q := url.Values{}
	for _, p := range projects {
		q.Add("projects", p)
	}
	var list objectList[application]
	if err := c.do(ctx, http.MethodGet, "/api/v1/applications", q, nil, &list); err != nil {
		return nil, err
	}
	return list.Items, nil
}

func (c *client) listProjects(ctx context.Context) ([]appProject, error) {
	var list objectList[appProject]
	if err := c.do(ctx, http.MethodGet, "/api/v1/projects", nil, nil, &list); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// getApplication reads one application; refresh "normal" asks Argo CD to compare it with Git again first.
func (c *client) getApplication(ctx context.Context, name, appNamespace, refresh string) (*application, error) {
	q := url.Values{}
	if appNamespace != "" {
		q.Set("appNamespace", appNamespace)
	}
	if refresh != "" {
		q.Set("refresh", refresh)
	}
	var app application
	if err := c.do(ctx, http.MethodGet, "/api/v1/applications/"+pathEscape(name), q, nil, &app); err != nil {
		return nil, err
	}
	return &app, nil
}

// syncApplication starts a sync to the application's own target revision: no revision, no pruning, no partial resources.
func (c *client) syncApplication(ctx context.Context, name, appNamespace string) (*application, error) {
	body := map[string]any{"name": name, "prune": false, "dryRun": false}
	if appNamespace != "" {
		body["appNamespace"] = appNamespace
	}
	var app application
	if err := c.do(ctx, http.MethodPost, "/api/v1/applications/"+pathEscape(name)+"/sync", nil, body, &app); err != nil {
		return nil, err
	}
	return &app, nil
}

func (d *discovery) applicationMRN(a application) string {
	return d.config.AssetMRN(applicationType, argoCDProvider, a.Metadata.Namespace, a.Metadata.Name)
}

func (d *discovery) projectMRN(name string) string {
	return d.config.AssetMRN(projectType, argoCDProvider, name)
}

// discoverArgoCD catalogues applications and projects, with lineage from Git and to Kubernetes.
func (d *discovery) discoverArgoCD(ctx context.Context, c *client) error {
	apps, err := c.listApplications(ctx, d.config.Projects)
	if err != nil {
		return fmt.Errorf("listing Argo CD applications: %w", err)
	}
	sort.Slice(apps, func(i, j int) bool {
		return apps[i].Metadata.Namespace+"/"+apps[i].Metadata.Name < apps[j].Metadata.Namespace+"/"+apps[j].Metadata.Name
	})

	projectMRNs := map[string]string{}
	if d.config.IncludeProjects {
		projects, err := c.listProjects(ctx)
		if err != nil {
			return fmt.Errorf("listing Argo CD projects: %w", err)
		}
		sort.Slice(projects, func(i, j int) bool { return projects[i].Metadata.Name < projects[j].Metadata.Name })
		for _, p := range projects {
			if len(d.config.Projects) > 0 && !slices.Contains(d.config.Projects, p.Metadata.Name) {
				continue
			}
			m := d.projectMRN(p.Metadata.Name)
			projectMRNs[p.Metadata.Name] = m
			d.addAsset(m, projectType, p.Metadata.Name, p.Spec.Description, []string{argoCDProvider}, projectMetadata(p))
		}
	}

	for _, a := range apps {
		if len(d.config.Projects) > 0 && !slices.Contains(d.config.Projects, a.Spec.Project) {
			continue
		}
		m := d.applicationMRN(a)
		d.addAsset(m, applicationType, a.Metadata.Name, "", []string{argoCDProvider}, applicationMetadata(a))
		if p, ok := projectMRNs[a.Spec.Project]; ok {
			d.link(p, m, "CONTAINS")
		}
		if d.config.DeploymentLineage {
			d.linkApplication(m, a)
		}
	}
	return nil
}

// linkApplication links each Git repository an application reads to it, and it to the namespace and workloads it deploys.
func (d *discovery) linkApplication(appMRN string, a application) {
	for _, src := range a.sources() {
		if src.Chart != "" {
			continue
		}
		if r, ok := parseGitURL(src.RepoURL); ok {
			if repo := repositoryMRN(r, d.config.GitProviders, d.config.GitZones); repo != "" {
				d.link(repo, appMRN, "FEEDS")
			}
		}
	}

	dest := a.Spec.Destination
	zone := lookup(d.config.ClusterZones, dest.Server, dest.Name)
	cluster := lookup(d.config.ClusterNames, dest.Server, dest.Name)
	k8s := func(assetType string, parts ...string) string {
		return kubernetesMRN(assetType, cluster, zone, dest.Server, parts...)
	}
	if dest.Namespace != "" {
		d.link(appMRN, k8s("Namespace", dest.Namespace), "DEPLOYS")
	}
	for _, r := range a.Status.Resources {
		assetType, ok := kubernetesKinds[r.Kind]
		if !ok || r.Name == "" {
			continue
		}
		if assetType == "Namespace" {
			d.link(appMRN, k8s("Namespace", r.Name), "DEPLOYS")
			continue
		}
		ns := r.Namespace
		if ns == "" {
			ns = dest.Namespace
		}
		if ns == "" {
			continue
		}
		d.link(appMRN, k8s(assetType, ns, r.Name), "DEPLOYS")
	}
}

func applicationMetadata(a application) map[string]any {
	m := map[string]any{"auto_sync": a.autoSync()}
	setString(m, "namespace", a.Metadata.Namespace)
	setString(m, "project", a.Spec.Project)
	srcs := a.sources()
	if len(srcs) == 1 {
		setString(m, "repo_url", cleanAddress(srcs[0].RepoURL, true))
		setString(m, "path", srcs[0].Path)
		setString(m, "chart", srcs[0].Chart)
		setString(m, "target_revision", srcs[0].TargetRevision)
	} else if len(srcs) > 1 {
		repos := make([]string, 0, len(srcs))
		for _, s := range srcs {
			if repo := cleanAddress(s.RepoURL, true); repo != "" {
				repos = append(repos, repo)
			}
		}
		m["repo_urls"] = repos
	}
	setString(m, "destination_server", cleanAddress(a.Spec.Destination.Server, true))
	setString(m, "destination_name", a.Spec.Destination.Name)
	setString(m, "destination_namespace", a.Spec.Destination.Namespace)
	if a.autoSync() {
		m["prune"] = a.Spec.SyncPolicy.Automated.Prune
		m["self_heal"] = a.Spec.SyncPolicy.Automated.SelfHeal
	}
	setString(m, "created_at", a.Metadata.CreationTimestamp)
	return m
}

// cleanPattern is cleanAddress for a project's rule, which may be a wildcard and starts with ! to refuse what it matches.
func cleanPattern(rule string) string {
	address, refused := strings.CutPrefix(rule, "!")
	if address = cleanAddress(address, true); address != "" && refused {
		return "!" + address
	}
	return address
}

func projectMetadata(p appProject) map[string]any {
	m := map[string]any{}
	repos := make([]string, 0, len(p.Spec.SourceRepos))
	for _, r := range p.Spec.SourceRepos {
		if r = cleanPattern(r); r != "" {
			repos = append(repos, r)
		}
	}
	setList(m, "source_repos", repos)
	dests := make([]string, 0, len(p.Spec.Destinations))
	for _, d := range p.Spec.Destinations {
		target := cleanPattern(d.Server)
		if target == "" {
			target = d.Name
		}
		dests = append(dests, strings.TrimSpace(target+" "+d.Namespace))
	}
	setList(m, "destinations", dests)
	setString(m, "created_at", p.Metadata.CreationTimestamp)
	return m
}
