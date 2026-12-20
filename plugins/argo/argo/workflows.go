package argo

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Labels the Argo Workflows controller and server put on workflows.
const (
	labelWorkflowTemplate        = "workflows.argoproj.io/workflow-template"
	labelClusterWorkflowTemplate = "workflows.argoproj.io/cluster-workflow-template"
	labelCronWorkflow            = "workflows.argoproj.io/cron-workflow"
	labelPhase                   = "workflows.argoproj.io/phase"
	labelResubmittedFrom         = "workflows.argoproj.io/resubmitted-from-workflow"
	annotationDescription        = "workflows.argoproj.io/description"
)

type objectMeta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	UID               string            `json:"uid"`
	ResourceVersion   string            `json:"resourceVersion"`
	CreationTimestamp string            `json:"creationTimestamp"`
	Labels            map[string]string `json:"labels"`
	Annotations       map[string]string `json:"annotations"`
	OwnerReferences   []ownerReference  `json:"ownerReferences"`
}

type ownerReference struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type listMeta struct {
	Continue string `json:"continue"`
}

type parameter struct {
	Name        string   `json:"name"`
	Value       *string  `json:"value"`
	Default     *string  `json:"default"`
	Enum        []string `json:"enum"`
	Description string   `json:"description"`
	ValueFrom   any      `json:"valueFrom"`
}

type arguments struct {
	Parameters []parameter `json:"parameters"`
}

type templateRef struct {
	Name         string `json:"name"`
	Template     string `json:"template"`
	ClusterScope bool   `json:"clusterScope"`
}

type workflowTemplateRef struct {
	Name         string `json:"name"`
	ClusterScope bool   `json:"clusterScope"`
}

type workflowStep struct {
	Name        string       `json:"name"`
	Template    string       `json:"template"`
	TemplateRef *templateRef `json:"templateRef"`
}

type dagTask struct {
	Name        string       `json:"name"`
	Template    string       `json:"template"`
	TemplateRef *templateRef `json:"templateRef"`
}

// template is one entry of a workflow spec's templates; only the fields that say what kind it is and what it references are read.
type template struct {
	Name         string           `json:"name"`
	Container    any              `json:"container"`
	Script       any              `json:"script"`
	Resource     any              `json:"resource"`
	Suspend      any              `json:"suspend"`
	HTTP         any              `json:"http"`
	Plugin       any              `json:"plugin"`
	Data         any              `json:"data"`
	ContainerSet any              `json:"containerSet"`
	Steps        [][]workflowStep `json:"steps"`
	DAG          *struct {
		Tasks []dagTask `json:"tasks"`
	} `json:"dag"`
}

func (t template) kind() string {
	switch {
	case t.DAG != nil:
		return "dag"
	case t.Steps != nil:
		return "steps"
	case t.Container != nil:
		return "container"
	case t.ContainerSet != nil:
		return "containerSet"
	case t.Script != nil:
		return "script"
	case t.Resource != nil:
		return "resource"
	case t.Suspend != nil:
		return "suspend"
	case t.HTTP != nil:
		return "http"
	case t.Plugin != nil:
		return "plugin"
	case t.Data != nil:
		return "data"
	}
	return "unknown"
}

// refs lists the templates of other workflow templates a template calls.
func (t template) refs() []templateRef {
	var out []templateRef
	for _, group := range t.Steps {
		for _, s := range group {
			if s.TemplateRef != nil && s.TemplateRef.Name != "" {
				out = append(out, *s.TemplateRef)
			}
		}
	}
	if t.DAG != nil {
		for _, task := range t.DAG.Tasks {
			if task.TemplateRef != nil && task.TemplateRef.Name != "" {
				out = append(out, *task.TemplateRef)
			}
		}
	}
	return out
}

type workflowSpec struct {
	Entrypoint          string               `json:"entrypoint"`
	Templates           []template           `json:"templates"`
	Arguments           arguments            `json:"arguments"`
	ServiceAccountName  string               `json:"serviceAccountName"`
	WorkflowTemplateRef *workflowTemplateRef `json:"workflowTemplateRef"`
	Suspend             *bool                `json:"suspend"`
	Shutdown            string               `json:"shutdown"`
}

type workflowTemplate struct {
	Metadata objectMeta   `json:"metadata"`
	Spec     workflowSpec `json:"spec"`
}

type cronWorkflowSpec struct {
	Schedule          string       `json:"schedule"`
	Schedules         []string     `json:"schedules"`
	Timezone          string       `json:"timezone"`
	ConcurrencyPolicy string       `json:"concurrencyPolicy"`
	Suspend           bool         `json:"suspend"`
	WorkflowSpec      workflowSpec `json:"workflowSpec"`
}

type cronWorkflow struct {
	Metadata objectMeta       `json:"metadata"`
	Spec     cronWorkflowSpec `json:"spec"`
}

type nodeStatus struct {
	Name         string `json:"name"`
	DisplayName  string `json:"displayName"`
	Type         string `json:"type"`
	TemplateName string `json:"templateName"`
	Phase        string `json:"phase"`
	Message      string `json:"message"`
	StartedAt    string `json:"startedAt"`
	FinishedAt   string `json:"finishedAt"`
}

type workflowStatus struct {
	Phase      string                `json:"phase"`
	StartedAt  string                `json:"startedAt"`
	FinishedAt string                `json:"finishedAt"`
	Message    string                `json:"message"`
	Progress   string                `json:"progress"`
	Nodes      map[string]nodeStatus `json:"nodes"`
}

type workflow struct {
	Metadata objectMeta     `json:"metadata"`
	Spec     workflowSpec   `json:"spec"`
	Status   workflowStatus `json:"status"`
}

type objectList[T any] struct {
	Metadata listMeta `json:"metadata"`
	Items    []T      `json:"items"`
}

// listAll reads every page of an Argo Workflows list endpoint.
func listAll[T any](ctx context.Context, c *client, path string, query url.Values, pageSize int) ([]T, error) {
	var all []T
	seen := map[string]bool{}
	cont := ""
	for {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("listOptions.limit", strconv.Itoa(pageSize))
		if cont != "" {
			q.Set("listOptions.continue", cont)
		}
		var page objectList[T]
		if err := c.do(ctx, http.MethodGet, path, q, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.Metadata.Continue == "" {
			return all, nil
		}
		if seen[page.Metadata.Continue] {
			return nil, fmt.Errorf("%s returned the same continue token twice for %s", c.name, path)
		}
		seen[page.Metadata.Continue] = true
		cont = page.Metadata.Continue
	}
}

// nsPath is a namespaced list path; an empty namespace lists every namespace the token can see, as the Argo UI does.
func nsPath(resource, namespace string) string {
	return "/api/v1/" + resource + "/" + pathEscape(namespace)
}

func (c *client) listWorkflowTemplates(ctx context.Context, namespace string, pageSize int) ([]workflowTemplate, error) {
	return listAll[workflowTemplate](ctx, c, nsPath("workflow-templates", namespace), nil, pageSize)
}

func (c *client) listClusterWorkflowTemplates(ctx context.Context, pageSize int) ([]workflowTemplate, error) {
	return listAll[workflowTemplate](ctx, c, "/api/v1/cluster-workflow-templates", nil, pageSize)
}

func (c *client) listCronWorkflows(ctx context.Context, namespace string, pageSize int) ([]cronWorkflow, error) {
	return listAll[cronWorkflow](ctx, c, nsPath("cron-workflows", namespace), nil, pageSize)
}

// listWorkflows reads one page of workflows matching a label selector, at most limit of them.
func (c *client) listWorkflows(ctx context.Context, namespace, selector string, limit int) ([]workflow, error) {
	q := url.Values{"listOptions.limit": {strconv.Itoa(limit)}}
	if selector != "" {
		q.Set("listOptions.labelSelector", selector)
	}
	var page objectList[workflow]
	if err := c.do(ctx, http.MethodGet, nsPath("workflows", namespace), q, nil, &page); err != nil {
		return nil, err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
	}
	return page.Items, nil
}

func (c *client) getWorkflow(ctx context.Context, namespace, name string) (*workflow, error) {
	var wf workflow
	if err := c.do(ctx, http.MethodGet, "/api/v1/workflows/"+pathEscape(namespace)+"/"+pathEscape(name), nil, nil, &wf); err != nil {
		return nil, err
	}
	return &wf, nil
}

func (c *client) getWorkflowTemplate(ctx context.Context, namespace, name string, cluster bool) (*workflowTemplate, error) {
	path := "/api/v1/workflow-templates/" + pathEscape(namespace) + "/" + pathEscape(name)
	if cluster {
		path = "/api/v1/cluster-workflow-templates/" + pathEscape(name)
	}
	var wt workflowTemplate
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &wt); err != nil {
		return nil, err
	}
	return &wt, nil
}

func (c *client) getCronWorkflow(ctx context.Context, namespace, name string) (*cronWorkflow, error) {
	var cw cronWorkflow
	if err := c.do(ctx, http.MethodGet, "/api/v1/cron-workflows/"+pathEscape(namespace)+"/"+pathEscape(name), nil, nil, &cw); err != nil {
		return nil, err
	}
	return &cw, nil
}

// workflowAction calls one of the PUT /api/v1/workflows/<ns>/<name>/<action> endpoints.
func (c *client) workflowAction(ctx context.Context, namespace, name, action string, body map[string]any) (*workflow, error) {
	var wf workflow
	if err := c.do(ctx, http.MethodPut, "/api/v1/workflows/"+pathEscape(namespace)+"/"+pathEscape(name)+"/"+action, nil, body, &wf); err != nil {
		return nil, err
	}
	return &wf, nil
}

func (c *client) cronAction(ctx context.Context, namespace, name, action string) (*cronWorkflow, error) {
	var cw cronWorkflow
	body := map[string]any{"namespace": namespace, "name": name}
	if err := c.do(ctx, http.MethodPut, "/api/v1/cron-workflows/"+pathEscape(namespace)+"/"+pathEscape(name)+"/"+action, nil, body, &cw); err != nil {
		return nil, err
	}
	return &cw, nil
}

func (c *client) submitWorkflow(ctx context.Context, namespace, kind, name string, parameters []string, labels string) (*workflow, error) {
	opts := map[string]any{"labels": labels}
	if len(parameters) > 0 {
		opts["parameters"] = parameters
	}
	body := map[string]any{"namespace": namespace, "resourceKind": kind, "resourceName": name, "submitOptions": opts}
	var wf workflow
	if err := c.do(ctx, http.MethodPost, "/api/v1/workflows/"+pathEscape(namespace)+"/submit", nil, body, &wf); err != nil {
		return nil, err
	}
	return &wf, nil
}

// templateKey names a workflow template: "namespace/name", or "name" for a cluster workflow template.
func templateKey(namespace, name string, cluster bool) string {
	if cluster {
		return name
	}
	return namespace + "/" + name
}

func (d *discovery) templateMRN(namespace, name string, cluster bool) string {
	if cluster {
		return d.config.AssetMRN(clusterWorkflowTemplateType, workflowsProvider, name)
	}
	return d.config.AssetMRN(workflowTemplateType, workflowsProvider, namespace, name)
}

func (d *discovery) cronMRN(namespace, name string) string {
	return d.config.AssetMRN(cronWorkflowType, workflowsProvider, namespace, name)
}

// discoverWorkflows catalogues workflow templates, cluster workflow templates and cron workflows, then links them.
func (d *discovery) discoverWorkflows(ctx context.Context, c *client) error {
	namespaces := d.config.Namespaces
	if len(namespaces) == 0 {
		namespaces = []string{""}
	}
	var templates []workflowTemplate
	var crons []cronWorkflow
	for _, ns := range namespaces {
		wts, err := c.listWorkflowTemplates(ctx, ns, d.config.PageSize)
		if err != nil {
			return fmt.Errorf("listing workflow templates%s: %w", inNamespace(ns), err)
		}
		templates = append(templates, wts...)
		if d.config.IncludeCronWorkflows {
			cws, err := c.listCronWorkflows(ctx, ns, d.config.PageSize)
			if err != nil {
				return fmt.Errorf("listing cron workflows%s: %w", inNamespace(ns), err)
			}
			crons = append(crons, cws...)
		}
	}
	var clusterTemplates []workflowTemplate
	if d.config.IncludeClusterTemplates {
		cwts, err := c.listClusterWorkflowTemplates(ctx, d.config.PageSize)
		if err != nil {
			return fmt.Errorf("listing cluster workflow templates (turn include_cluster_templates off if the token may not): %w", err)
		}
		clusterTemplates = cwts
	}

	sort.Slice(templates, func(i, j int) bool {
		return templateKey(templates[i].Metadata.Namespace, templates[i].Metadata.Name, false) < templateKey(templates[j].Metadata.Namespace, templates[j].Metadata.Name, false)
	})
	sort.Slice(clusterTemplates, func(i, j int) bool { return clusterTemplates[i].Metadata.Name < clusterTemplates[j].Metadata.Name })
	sort.Slice(crons, func(i, j int) bool {
		return templateKey(crons[i].Metadata.Namespace, crons[i].Metadata.Name, false) < templateKey(crons[j].Metadata.Namespace, crons[j].Metadata.Name, false)
	})

	// known holds the MRN of every template catalogued in this run, so lineage only ever joins two of them.
	known := map[string]bool{}
	for _, wt := range templates {
		m := d.templateMRN(wt.Metadata.Namespace, wt.Metadata.Name, false)
		known[m] = true
		d.addAsset(m, workflowTemplateType, wt.Metadata.Name, wt.Metadata.Annotations[annotationDescription], []string{workflowsProvider}, templateMetadata(wt, false))
	}
	for _, wt := range clusterTemplates {
		m := d.templateMRN("", wt.Metadata.Name, true)
		known[m] = true
		d.addAsset(m, clusterWorkflowTemplateType, wt.Metadata.Name, wt.Metadata.Annotations[annotationDescription], []string{workflowsProvider}, templateMetadata(wt, true))
	}
	cronKnown := map[string]bool{}
	for _, cw := range crons {
		m := d.cronMRN(cw.Metadata.Namespace, cw.Metadata.Name)
		cronKnown[m] = true
		d.addAsset(m, cronWorkflowType, cw.Metadata.Name, cw.Metadata.Annotations[annotationDescription], []string{workflowsProvider}, cronMetadata(cw))
	}

	// Spec lineage: a referenced template feeds whatever references it.
	for _, wt := range templates {
		d.linkSpec(d.templateMRN(wt.Metadata.Namespace, wt.Metadata.Name, false), wt.Metadata.Namespace, wt.Spec, known)
	}
	for _, wt := range clusterTemplates {
		d.linkSpec(d.templateMRN("", wt.Metadata.Name, true), "", wt.Spec, known)
	}
	for _, cw := range crons {
		d.linkSpec(d.cronMRN(cw.Metadata.Namespace, cw.Metadata.Name), cw.Metadata.Namespace, cw.Spec.WorkflowSpec, known)
	}

	if !d.config.WorkflowLineage {
		return nil
	}
	return d.linkRecentWorkflows(ctx, c, namespaces, known, cronKnown)
}

// linkSpec links every template a spec references to the object holding the spec. A reference without clusterScope stays in the spec's namespace; a cluster template referencing a namespaced one cannot resolve it and is skipped.
func (d *discovery) linkSpec(target, namespace string, spec workflowSpec, known map[string]bool) {
	if ref := spec.WorkflowTemplateRef; ref != nil && ref.Name != "" && (ref.ClusterScope || namespace != "") {
		if src := d.templateMRN(namespace, ref.Name, ref.ClusterScope); known[src] {
			d.link(src, target, "DEPENDS_ON")
		}
	}
	for _, t := range spec.Templates {
		for _, ref := range t.refs() {
			if !ref.ClusterScope && namespace == "" {
				continue
			}
			if src := d.templateMRN(namespace, ref.Name, ref.ClusterScope); known[src] {
				d.link(src, target, "DEPENDS_ON")
			}
		}
	}
}

// linkRecentWorkflows reads recent workflows started from templates and links the cron workflow, or the parent workflow's template, that started each one to its template. Only labels and owners are read; nothing of the workflows is kept.
func (d *discovery) linkRecentWorkflows(ctx context.Context, c *client, namespaces []string, known, cronKnown map[string]bool) error {
	var recent []workflow
	for _, ns := range namespaces {
		for _, label := range []string{labelWorkflowTemplate, labelClusterWorkflowTemplate} {
			wfs, err := c.listWorkflows(ctx, ns, label, d.config.RecentWorkflows)
			if err != nil {
				return fmt.Errorf("listing recent workflows%s: %w", inNamespace(ns), err)
			}
			recent = append(recent, wfs...)
		}
	}
	byName := map[string]workflow{}
	for _, wf := range recent {
		byName[wf.Metadata.Namespace+"/"+wf.Metadata.Name] = wf
	}
	for _, key := range sortedKeys(byName) {
		wf := byName[key]
		tmpl := d.workflowTemplateMRN(wf)
		if tmpl == "" || !known[tmpl] {
			continue
		}
		if cron := wf.Metadata.Labels[labelCronWorkflow]; cron != "" {
			if m := d.cronMRN(wf.Metadata.Namespace, cron); cronKnown[m] {
				d.link(tmpl, m, "DEPENDS_ON")
			}
		}
		for _, owner := range wf.Metadata.OwnerReferences {
			if owner.Kind != "Workflow" {
				continue
			}
			parent, ok := byName[wf.Metadata.Namespace+"/"+owner.Name]
			if !ok {
				continue
			}
			if p := d.workflowTemplateMRN(parent); p != "" && known[p] {
				d.link(tmpl, p, "DEPENDS_ON")
			}
		}
	}
	return nil
}

// workflowTemplateMRN is the MRN of the template a workflow was started from, by its labels, or "".
func (d *discovery) workflowTemplateMRN(wf workflow) string {
	if name := wf.Metadata.Labels[labelWorkflowTemplate]; name != "" {
		return d.templateMRN(wf.Metadata.Namespace, name, false)
	}
	if name := wf.Metadata.Labels[labelClusterWorkflowTemplate]; name != "" {
		return d.templateMRN("", name, true)
	}
	return ""
}

func inNamespace(ns string) string {
	if ns == "" {
		return ""
	}
	return " in namespace " + ns
}

// templateSummary lists a spec's templates as "name (kind)", in their order.
func templateSummary(spec workflowSpec) []string {
	out := make([]string, 0, len(spec.Templates))
	for _, t := range spec.Templates {
		out = append(out, t.Name+" ("+t.kind()+")")
	}
	return out
}

func parameterNames(params []parameter) []string {
	out := make([]string, 0, len(params))
	for _, p := range params {
		out = append(out, p.Name)
	}
	return out
}

func templateMetadata(wt workflowTemplate, cluster bool) map[string]any {
	m := map[string]any{}
	if !cluster {
		setString(m, "namespace", wt.Metadata.Namespace)
	}
	setString(m, "entrypoint", wt.Spec.Entrypoint)
	setList(m, "templates", templateSummary(wt.Spec))
	setList(m, "parameters", parameterNames(wt.Spec.Arguments.Parameters))
	setString(m, "service_account", wt.Spec.ServiceAccountName)
	setString(m, "created_at", wt.Metadata.CreationTimestamp)
	return m
}

// schedules returns a cron workflow's schedules: spec.schedules, or the older single spec.schedule.
func schedules(cw cronWorkflow) []string {
	if len(cw.Spec.Schedules) > 0 {
		return cw.Spec.Schedules
	}
	if cw.Spec.Schedule != "" {
		return []string{cw.Spec.Schedule}
	}
	return nil
}

func cronMetadata(cw cronWorkflow) map[string]any {
	m := map[string]any{"suspended": cw.Spec.Suspend}
	setString(m, "namespace", cw.Metadata.Namespace)
	setString(m, "schedule", strings.Join(schedules(cw), "; "))
	setString(m, "timezone", cw.Spec.Timezone)
	setString(m, "concurrency_policy", cw.Spec.ConcurrencyPolicy)
	spec := cw.Spec.WorkflowSpec
	setString(m, "entrypoint", spec.Entrypoint)
	if ref := spec.WorkflowTemplateRef; ref != nil && ref.Name != "" {
		m["workflow_template"] = templateKey(cw.Metadata.Namespace, ref.Name, ref.ClusterScope)
	}
	setList(m, "templates", templateSummary(spec))
	setString(m, "created_at", cw.Metadata.CreationTimestamp)
	return m
}
