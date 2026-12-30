package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	toolListUnhealthy = "list_unhealthy"

	// maxUnhealthy bounds what one read returns, so that names of any length fit a read's output.
	maxUnhealthy     = 400
	defaultUnhealthy = 100
	// unhealthyPage is how many objects are asked for at once.
	unhealthyPage = 500
	// maxUnhealthyScan bounds the objects of one kind that a read goes through.
	maxUnhealthyScan = 50_000
	// backOffReset is how long a container has to run before the kubelet forgets that it kept stopping. The time is the kubelet's own.
	backOffReset = 10 * time.Minute
	// schedulerRetry is how long the scheduler leaves a pod it found no node for before it tries again whatever happened. The time is the scheduler's own.
	schedulerRetry = 5 * time.Minute
	// mountWait is how long the kubelet waits for a pod's volumes before it says that it failed. The time is the kubelet's own.
	mountWait = 2*time.Minute + 3*time.Second
	// maxUnhealthyMessage is a little more than Marmot shows of it.
	maxUnhealthyMessage = 100
)

// What list_unhealthy says of an object. Each is what Kubernetes itself says now.
const (
	unhealthyCrashLooping = "crash_looping"
	unhealthyImagePull    = "image_pull_failing"
	unhealthyOOMKilled    = "oom_killed"
	unhealthyRolloutStuck = "rollout_stuck"
	unhealthyJobFailed    = "job_failed"
	unhealthyNode         = "node_unhealthy"
	unhealthyNoNode       = "unschedulable"
	unhealthyConfig       = "config_error"
	unhealthyNotStarting  = "not_starting"
)

var unhealthySpec = pluginsdk.ToolSpec{
	Name:        toolListUnhealthy,
	Version:     1,
	Title:       "List what is unhealthy",
	Description: "Lists what Kubernetes says is wrong now, across the cluster or in one namespace: workloads that are crash looping, can't pull an image, were killed for using too much memory and are down, or whose rollout missed its deadline, pods that no node has room for or that wait for a missing config map, secret or volume, failed jobs, and nodes that are not ready or under pressure. A rollout under way isn't listed. While it is switched on, Marmot also reads it about once a minute to tell which assets have something wrong. not_read names what the account may not list, such as nodes. truncated means that there is more.",
	Targets:     []pluginsdk.TargetKind{kindCluster, kindNamespace},
	Params: []pluginsdk.ToolParam{
		{Name: "namespace", Description: "Namespace to list. Defaults to every namespace the tools may read, and nodes", Type: pluginsdk.ParamString, MaxLength: 63, Pattern: dns1123Label},
		{Name: "limit", Description: "How many to return. Defaults to 100", Type: pluginsdk.ParamInt, Min: 1, Max: maxUnhealthy},
	},
	Reversibility: pluginsdk.ReversibilityReadOnly,
	Risk:          pluginsdk.RiskRead,
}

type unhealthyItem struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Condition string `json:"condition"`
	Reason    string `json:"reason,omitempty"`
	// Message is what Kubernetes adds to the reason, of one of the pods.
	Message string `json:"message,omitempty"`
	// Since is only there where Kubernetes gives a time.
	Since *time.Time `json:"since,omitempty"`
	// Pods is how many pods of a workload have it.
	Pods int `json:"pods,omitempty"`
}

type unhealthyList struct {
	Unhealthy []unhealthyItem `json:"unhealthy"`
	Total     int             `json:"total"`
	// Truncated is that there is more than Unhealthy holds, or that not every object was looked at.
	Truncated bool `json:"truncated"`
	// NotRead names what the account may not list.
	NotRead   []string `json:"not_read,omitempty"`
	Untrusted bool     `json:"untrusted"`
}

// unhealthyRead is one list_unhealthy in progress.
type unhealthyRead struct {
	e           *ToolEngine
	deployments map[string]*appsv1.Deployment
	jobs        map[string]*batchv1.Job
	cronJobs    map[string]*batchv1.CronJob
	// admitted remembers which workloads tools.selector matches.
	admitted map[string]bool
	found    map[string]*unhealthyItem
	cut      bool
}

func (e *ToolEngine) listUnhealthy(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ns := req.StringParam("namespace")
	if ns != "" && !e.config.inScope(ns) {
		return nil, fmt.Errorf("namespace %q is %w: allow it in tools.namespaces", ns, ErrOutOfScope)
	}
	limit := defaultUnhealthy
	if n, ok := req.IntParam("limit"); ok {
		limit = int(n)
	}
	scopes, target, kind := []string{metav1.NamespaceAll}, "cluster", kindCluster
	switch {
	case ns != "":
		scopes, target, kind = []string{ns}, "namespace/"+ns, kindNamespace
	case len(e.config.Namespaces) > 0:
		scopes = slices.Compact(slices.Sorted(slices.Values(e.config.Namespaces)))
	}

	r := &unhealthyRead{
		e: e, deployments: map[string]*appsv1.Deployment{}, jobs: map[string]*batchv1.Job{}, cronJobs: map[string]*batchv1.CronJob{},
		admitted: map[string]bool{}, found: map[string]*unhealthyItem{},
	}
	if err := r.workloads(ctx, scopes); err != nil {
		if apierrors.IsForbidden(err) && scopes[0] == metav1.NamespaceAll {
			return nil, fmt.Errorf("%w. Without tools.namespaces the account needs access to every namespace", err)
		}
		return nil, err
	}
	out := &unhealthyList{Unhealthy: []unhealthyItem{}, Untrusted: true}
	if ns == "" {
		switch err := r.nodes(ctx); {
		case apierrors.IsForbidden(err):
			out.NotRead = []string{"nodes"}
		case err != nil:
			return nil, err
		}
	}
	for _, item := range r.found {
		out.Unhealthy = append(out.Unhealthy, *item)
	}
	key := func(i unhealthyItem) string {
		return strings.Join([]string{i.Namespace, i.Kind, i.Name, i.Condition, i.Reason}, "/")
	}
	sort.Slice(out.Unhealthy, func(i, j int) bool { return key(out.Unhealthy[i]) < key(out.Unhealthy[j]) })
	out.Total, out.Truncated = len(out.Unhealthy), r.cut
	if out.Total > limit {
		out.Unhealthy, out.Truncated = out.Unhealthy[:limit], true
	}

	data, err := json.Marshal(out)
	if err == nil && len(data) > pluginsdk.MaxReadOutputBytes {
		// What is wrong matters more than what is said of it
		for i := range out.Unhealthy {
			out.Unhealthy[i].Message = ""
		}
		data, err = json.Marshal(out)
	}
	if err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	summary := fmt.Sprintf("Kubernetes says %d things are wrong", out.Total)
	if out.Total == 1 {
		summary = "Kubernetes says 1 thing is wrong"
	}
	if r.cut {
		summary += ", and not every object was looked at"
	}
	if out.NotRead != nil {
		summary += ". Nodes were not read, as the account may not list them"
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: data, Untrusted: true}, nil
}

// scan goes through every object of a kind in pages, and says whether it stopped before the last one.
func scan[T any](ctx context.Context, what, ns string, opts metav1.ListOptions, list func(context.Context, metav1.ListOptions) ([]T, string, error), fn func(*T) error) (cut bool, err error) {
	opts.Limit = unhealthyPage
	for seen := 0; ; {
		items, next, err := list(ctx, opts)
		if err != nil {
			if ns != "" {
				what += " in " + ns
			}
			return false, fmt.Errorf("listing %s: %w", what, err)
		}
		for i := range items {
			if err := fn(&items[i]); err != nil {
				return false, err
			}
		}
		if seen += len(items); next == "" {
			return false, nil
		}
		if seen >= maxUnhealthyScan {
			return true, nil
		}
		opts.Continue = next
	}
}

func (r *unhealthyRead) workloads(ctx context.Context, scopes []string) error {
	c := r.e.client
	// The namespaces are checked again here, so that a server that ignores the scope can't widen the read
	in := func(ns string) bool { return r.e.config.inScope(ns) }
	for _, ns := range scopes {
		cut, err := scan(ctx, "deployments", ns, metav1.ListOptions{}, func(ctx context.Context, o metav1.ListOptions) ([]appsv1.Deployment, string, error) {
			l, err := c.AppsV1().Deployments(ns).List(ctx, o)
			if err != nil {
				return nil, "", err
			}
			return l.Items, l.Continue, nil
		}, func(d *appsv1.Deployment) error {
			if in(d.Namespace) {
				r.deployments[d.Namespace+"/"+d.Name] = &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: d.Namespace, Name: d.Name, Labels: d.Labels}, Spec: appsv1.DeploymentSpec{Selector: d.Spec.Selector, ProgressDeadlineSeconds: d.Spec.ProgressDeadlineSeconds}, Status: d.Status}
			}
			return nil
		})
		if err != nil {
			return err
		}
		r.cut = r.cut || cut
		cut, err = scan(ctx, "cronjobs", ns, metav1.ListOptions{}, func(ctx context.Context, o metav1.ListOptions) ([]batchv1.CronJob, string, error) {
			l, err := c.BatchV1().CronJobs(ns).List(ctx, o)
			if err != nil {
				return nil, "", err
			}
			return l.Items, l.Continue, nil
		}, func(cj *batchv1.CronJob) error {
			if in(cj.Namespace) {
				r.cronJobs[cj.Namespace+"/"+cj.Name] = &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: cj.Namespace, Name: cj.Name, UID: cj.UID, Labels: cj.Labels}, Status: cj.Status}
			}
			return nil
		})
		if err != nil {
			return err
		}
		r.cut = r.cut || cut
		cut, err = scan(ctx, "jobs", ns, metav1.ListOptions{}, func(ctx context.Context, o metav1.ListOptions) ([]batchv1.Job, string, error) {
			l, err := c.BatchV1().Jobs(ns).List(ctx, o)
			if err != nil {
				return nil, "", err
			}
			return l.Items, l.Continue, nil
		}, func(j *batchv1.Job) error {
			if in(j.Namespace) {
				r.jobs[j.Namespace+"/"+j.Name] = &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: j.Namespace, Name: j.Name, Labels: j.Labels, OwnerReferences: j.OwnerReferences, CreationTimestamp: j.CreationTimestamp}, Status: j.Status}
			}
			return nil
		})
		if err != nil {
			return err
		}
		r.cut = r.cut || cut
	}
	r.rollouts()
	r.failedJobs()
	for _, ns := range scopes {
		cut, err := scan(ctx, "pods", ns, metav1.ListOptions{FieldSelector: "status.phase!=" + string(corev1.PodSucceeded)}, func(ctx context.Context, o metav1.ListOptions) ([]corev1.Pod, string, error) {
			l, err := c.CoreV1().Pods(ns).List(ctx, o)
			if err != nil {
				return nil, "", err
			}
			return l.Items, l.Continue, nil
		}, func(p *corev1.Pod) error {
			if !in(p.Namespace) {
				return nil
			}
			return r.pod(ctx, p)
		})
		if err != nil {
			return err
		}
		r.cut = r.cut || cut
	}
	return nil
}

func (r *unhealthyRead) add(item unhealthyItem, at metav1.Time) {
	if !at.IsZero() {
		t := at.UTC()
		item.Since = &t
	}
	key := strings.Join([]string{item.Kind, item.Namespace, item.Name, item.Condition}, "/")
	if item.Condition == unhealthyNode {
		key += "/" + item.Reason
	}
	have, ok := r.found[key]
	if !ok {
		r.found[key] = &item
		return
	}
	have.Pods += item.Pods
	if item.Since != nil && (have.Since == nil || item.Since.Before(*have.Since)) {
		have.Since = item.Since
	}
}

func (r *unhealthyRead) matches(l map[string]string) bool {
	return r.e.selector.Matches(labels.Set(l))
}

func (r *unhealthyRead) rollouts() {
	for _, d := range r.deployments {
		if !r.matches(d.Labels) {
			continue
		}
		for _, c := range d.Status.Conditions {
			if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
				r.add(unhealthyItem{Kind: "deployment", Namespace: d.Namespace, Name: d.Name, Condition: unhealthyRolloutStuck, Reason: c.Reason}, c.LastTransitionTime)
			}
		}
	}
}

func jobCondition(j *batchv1.Job, types ...batchv1.JobConditionType) *batchv1.JobCondition {
	for i, c := range j.Status.Conditions {
		if slices.Contains(types, c.Type) && c.Status == corev1.ConditionTrue {
			return &j.Status.Conditions[i]
		}
	}
	return nil
}

// cronJobOf is the cron job a job belongs to. One that somebody started by hand from a cron job names it as owner, though not as controller.
func (r *unhealthyRead) cronJobOf(j *batchv1.Job) *batchv1.CronJob {
	for _, ref := range j.OwnerReferences {
		if cj := r.cronJobs[j.Namespace+"/"+ref.Name]; ref.Kind == "CronJob" && cj != nil && cj.UID == ref.UID {
			return cj
		}
	}
	return nil
}

// failedJobs adds each failed job, and each cron job whose last job to finish failed.
func (r *unhealthyRead) failedJobs() {
	last := map[string]*batchv1.Job{}
	for _, j := range r.jobs {
		failed := jobCondition(j, batchv1.JobFailed)
		cj := r.cronJobOf(j)
		if cj != nil {
			key := cj.Namespace + "/" + cj.Name
			if cur := last[key]; (failed != nil || jobCondition(j, batchv1.JobComplete) != nil) && (cur == nil || j.CreationTimestamp.After(cur.CreationTimestamp.Time)) {
				last[key] = j
			}
			continue
		}
		if failed != nil && r.matches(j.Labels) {
			r.add(unhealthyItem{Kind: "job", Namespace: j.Namespace, Name: j.Name, Condition: unhealthyJobFailed, Reason: failed.Reason}, failed.LastTransitionTime)
		}
	}
	for key, j := range last {
		cj, failed := r.cronJobs[key], jobCondition(j, batchv1.JobFailed)
		// A cron job may keep none of the jobs that succeeded, but it keeps when the last one did
		if ok := cj.Status.LastSuccessfulTime; failed == nil || !r.matches(cj.Labels) || ok != nil && ok.After(failed.LastTransitionTime.Time) {
			continue
		}
		r.add(unhealthyItem{Kind: "cronjob", Namespace: cj.Namespace, Name: cj.Name, Condition: unhealthyJobFailed, Reason: failed.Reason}, failed.LastTransitionTime)
	}
}

// pod adds what is wrong with a pod to the outermost workload it belongs to, or to the pod itself when it belongs to none that Kubernetes brings along.
func (r *unhealthyRead) pod(ctx context.Context, p *corev1.Pod) error {
	ref := metav1.GetControllerOf(p)
	// A pod that failed is not started again, and what it belongs to makes another
	if p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || ref != nil && p.Status.Phase == corev1.PodFailed {
		return nil
	}
	wrong := containersWrong(p, r.e.now())
	noNode := podSays(p, corev1.PodScheduled)
	if noNode != nil && noNode.Reason != corev1.PodReasonUnschedulable {
		noNode = nil
	}
	if len(wrong) == 0 && noNode == nil {
		return nil
	}
	on, ok, err := r.workloadOf(ctx, p, ref)
	if err != nil || !ok {
		return err
	}
	if noNode != nil {
		var d *appsv1.Deployment
		if on.Kind == "deployment" {
			d = r.deployments[on.Namespace+"/"+on.Name]
		}
		if outwaited(d, r.e.now().Sub(noNode.LastTransitionTime.Time)) {
			// What follows is whether another pod could be put out for it
			message, _, _ := strings.Cut(noNode.Message, " preemption:")
			wrong = append(wrong, containerWrong{condition: unhealthyNoNode, reason: noNode.Reason, message: message, since: noNode.LastTransitionTime})
		}
	}
	for _, w := range wrong {
		on.Condition, on.Reason, on.Message, on.Pods = w.condition, w.reason, capText(stripControl(w.message), maxUnhealthyMessage), 1
		if on.Kind == "pod" {
			on.Pods = 0
		}
		r.add(on, w.since)
	}
	return nil
}

func (r *unhealthyRead) workloadOf(ctx context.Context, p *corev1.Pod, ref *metav1.OwnerReference) (on unhealthyItem, ok bool, err error) {
	on = unhealthyItem{Kind: "pod", Namespace: p.Namespace, Name: p.Name}
	if ref != nil {
		switch ref.Kind {
		case "ReplicaSet":
			// The replica set isn't read, since the chart's role doesn't grant it: a deployment's is named after it and its pods' hash
			name, made := strings.CutSuffix(ref.Name, "-"+p.Labels[appsv1.DefaultDeploymentUniqueLabelKey])
			if d := r.deployments[p.Namespace+"/"+name]; made && d != nil {
				if sel, err := metav1.LabelSelectorAsSelector(d.Spec.Selector); err == nil && !sel.Empty() && sel.Matches(labels.Set(p.Labels)) {
					on.Kind, on.Name = "deployment", d.Name
					return on, r.matches(d.Labels), nil
				}
			}
		case "Job":
			j := r.jobs[p.Namespace+"/"+ref.Name]
			if j == nil {
				break
			}
			if jobCondition(j, batchv1.JobComplete, batchv1.JobFailed) != nil {
				return on, false, nil
			}
			if cj := r.cronJobOf(j); cj != nil {
				on.Kind, on.Name = "cronjob", cj.Name
				return on, r.matches(cj.Labels), nil
			}
			on.Kind, on.Name = "job", j.Name
			return on, r.matches(j.Labels), nil
		case "StatefulSet", "DaemonSet":
			on.Kind, on.Name = strings.ToLower(ref.Kind), ref.Name
			ok, err = r.admits(ctx, on)
			return on, ok, err
		}
	}
	return on, r.matches(p.Labels), nil
}

// admits says whether tools.selector matches a stateful set or daemon set, which is only read when there is a selector.
func (r *unhealthyRead) admits(ctx context.Context, on unhealthyItem) (bool, error) {
	if r.e.selector.Empty() {
		return true, nil
	}
	key := on.Kind + "/" + on.Namespace + "/" + on.Name
	if ok, known := r.admitted[key]; known {
		return ok, nil
	}
	var obj metav1.Object
	var err error
	if on.Kind == "statefulset" {
		obj, err = r.e.client.AppsV1().StatefulSets(on.Namespace).Get(ctx, on.Name, metav1.GetOptions{})
	} else {
		obj, err = r.e.client.AppsV1().DaemonSets(on.Namespace).Get(ctx, on.Name, metav1.GetOptions{})
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("reading %s: %w", key, err)
	}
	r.admitted[key] = err == nil && r.matches(obj.GetLabels())
	return r.admitted[key], nil
}

// podSays is a condition of a pod that is false, or nothing.
func podSays(p *corev1.Pod, t corev1.PodConditionType) *corev1.PodCondition {
	for i, c := range p.Status.Conditions {
		if c.Type == t && c.Status == corev1.ConditionFalse {
			return &p.Status.Conditions[i]
		}
	}
	return nil
}

// outwaited is that a pod without a node is no part of an ordinary start any more, where a node may still be on its way or an old pod about to leave: its deployment says that the rollout is stuck, or that it isn't available though no rollout is under way, or the pod has waited longer than the deployment gives a rollout. What has no such deadline goes by the scheduler's own.
func outwaited(d *appsv1.Deployment, waited time.Duration) bool {
	patience := schedulerRetry
	if d != nil {
		if s := d.Spec.ProgressDeadlineSeconds; s != nil && *s != math.MaxInt32 {
			patience = time.Duration(*s) * time.Second
		}
		rolledOut, unavailable := false, false
		for _, c := range d.Status.Conditions {
			switch {
			case c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse:
				return true
			case c.Type == appsv1.DeploymentProgressing:
				rolledOut = c.Reason == "NewReplicaSetAvailable"
			case c.Type == appsv1.DeploymentAvailable:
				unavailable = c.Status == corev1.ConditionFalse
			}
		}
		if rolledOut && unavailable {
			return true
		}
	}
	return waited >= patience
}

// configMessages are the parts of a kubelet's message that say what a container's settings lack. They hold names only, and any other message is left out, as it may repeat what a setting holds.
var configMessages = regexp.MustCompile(`^(secret|configmap) "[a-z0-9.-]+" not found$|^couldn't find key [-._a-zA-Z0-9]+ in (Secret|ConfigMap) [a-z0-9.-]+/[a-z0-9.-]+$|^container has runAsNonRoot and image will run as root`)

// catchingUp is a kubelet that has just started and doesn't know yet what the container's settings hold.
func catchingUp(message string) bool {
	return strings.HasPrefix(message, "failed to sync ") || strings.Contains(message, "have not yet been read at least once")
}

type containerWrong struct {
	condition, reason, message string
	since                      metav1.Time
}

// containersWrong is what Kubernetes says is wrong with a pod's containers now, each condition once.
func containersWrong(p *corev1.Pod, now time.Time) []containerWrong {
	var out []containerWrong
	add := func(w containerWrong) {
		if !slices.ContainsFunc(out, func(o containerWrong) bool { return o.condition == w.condition }) {
			out = append(out, w)
		}
	}
	// Without a sandbox no container can start, and the kubelet makes none before every volume is there
	sandbox := podSays(p, corev1.PodReadyToStartContainers)
	for i, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		// Done, rather than about to start again
		if t := cs.State.Terminated; t != nil && t.ExitCode == 0 && (i < len(p.Status.InitContainerStatuses) || p.Spec.RestartPolicy != corev1.RestartPolicyAlways) {
			continue
		}
		waiting, message := "", ""
		if cs.State.Waiting != nil {
			waiting, message = cs.State.Waiting.Reason, cs.State.Waiting.Message
		}
		if slices.Contains(configErrorReasons, waiting) && !catchingUp(message) {
			add(containerWrong{condition: unhealthyConfig, reason: waiting, message: configMessages.FindString(message)})
		}
		if sandbox != nil && (waiting == "ContainerCreating" || waiting == "PodInitializing") && now.Sub(sandbox.LastTransitionTime.Time) >= mountWait {
			add(containerWrong{condition: unhealthyNotStarting, reason: waiting, since: sandbox.LastTransitionTime})
		}
		if slices.Contains(imagePullReasons, waiting) {
			add(containerWrong{condition: unhealthyImagePull, reason: waiting})
		}
		if waiting == "CrashLoopBackOff" || inBackOff(cs, now) {
			add(containerWrong{condition: unhealthyCrashLooping, reason: "CrashLoopBackOff"})
		}
		if cs.State.Running != nil {
			continue
		}
		stopped := cs.State.Terminated
		if stopped == nil {
			stopped = cs.LastTerminationState.Terminated
		}
		if stopped != nil && stopped.Reason == "OOMKilled" {
			add(containerWrong{condition: unhealthyOOMKilled, reason: stopped.Reason, since: stopped.FinishedAt})
		}
	}
	return out
}

// inBackOff is that a container which is up for the moment, or stopped just now, is still one the kubelet makes wait longer each time it stops: it stopped twice or more, its last run was too short for the kubelet to forget the ones before, and so is this one until now. Without it a crash loop would be over at every restart.
func inBackOff(cs corev1.ContainerStatus, now time.Time) bool {
	last := cs.LastTerminationState.Terminated
	switch run, stopped := cs.State.Running, cs.State.Terminated; {
	case run != nil && now.Sub(run.StartedAt.Time) >= backOffReset:
		return false
	case run == nil && stopped == nil:
		return false
	case stopped != nil:
		last = stopped
	}
	return cs.RestartCount >= 2 && last != nil && last.FinishedAt.Sub(last.StartedAt.Time) < backOffReset
}

var nodePressure = map[corev1.NodeConditionType]string{
	corev1.NodeMemoryPressure:     "MemoryPressure",
	corev1.NodeDiskPressure:       "DiskPressure",
	corev1.NodePIDPressure:        "PIDPressure",
	corev1.NodeNetworkUnavailable: "NetworkUnavailable",
}

// nodes adds the nodes that are not ready or under pressure. One that is only cordoned isn't unhealthy: somebody did that.
func (r *unhealthyRead) nodes(ctx context.Context) error {
	cut, err := scan(ctx, "nodes", "", metav1.ListOptions{}, func(ctx context.Context, o metav1.ListOptions) ([]corev1.Node, string, error) {
		l, err := r.e.client.CoreV1().Nodes().List(ctx, o)
		if err != nil {
			return nil, "", err
		}
		return l.Items, l.Continue, nil
	}, func(n *corev1.Node) error {
		if !r.matches(n.Labels) {
			return nil
		}
		for _, c := range n.Status.Conditions {
			reason, pressed := nodePressure[c.Type]
			switch {
			case c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue:
				reason = "NotReady"
			case !pressed || c.Status != corev1.ConditionTrue:
				continue
			}
			r.add(unhealthyItem{Kind: "node", Name: n.Name, Condition: unhealthyNode, Reason: reason}, c.LastTransitionTime)
		}
		return nil
	})
	r.cut = r.cut || cut
	return err
}
