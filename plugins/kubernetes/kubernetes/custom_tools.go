package kubernetes

import (
	"context"
	"fmt"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

// dynamicTarget is a target read and patched through the dynamic client,
// with the same two calls, and nothing else, as a typed one.
func dynamicTarget(kind pluginsdk.TargetKind, label, name string, c dynamic.ResourceInterface) *target {
	return &target{
		kind:  kind,
		label: label,
		get: func(ctx context.Context) (object, error) {
			obj, err := c.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return nil, err
			}
			return obj, nil
		},
		patch: func(ctx context.Context, data []byte, dryRun bool) (object, error) {
			opts := metav1.PatchOptions{FieldManager: fieldManager}
			if dryRun {
				opts.DryRun = []string{metav1.DryRunAll}
			}
			obj, err := c.Patch(ctx, name, types.JSONPatchType, data, opts)
			if err != nil {
				return nil, err
			}
			return obj, nil
		},
	}
}

// plainError is an error whose text is written for the model and the
// person reading the run, while errors.Is still finds the sentinel the
// wire code is chosen by.
type plainError struct {
	msg    string
	reason error
}

func (e *plainError) Error() string { return e.msg }
func (e *plainError) Unwrap() error { return e.reason }

// profileOn refuses a profile tool whose profile is neither configured nor
// detected, saying in plain words what to do about it.
func (e *ToolEngine) profileOn(p profile) error {
	on, err := e.custom.enabled(p)
	if err != nil {
		return fmt.Errorf("checking which custom resources the cluster serves: %w", err)
	}
	if on {
		return nil
	}
	if e.custom != nil && e.custom.detect {
		return &plainError{fmt.Sprintf("%s isn't installed on this cluster: the API server serves none of its resource types", p.title()), ErrNotInstalled}
	}
	return &plainError{fmt.Sprintf("%s tools aren't turned on for this source: turn them on in its Tools section", p.title()), ErrOutOfScope}
}

// profileObject resolves a profile tool's request to its object and reads
// it, refusing a profile that is neither configured nor detected, a namespace outside
// the tools scope and an object outside tools.selector. Profile tools act
// on the GitOps controller's own objects, so the GitOps refusal that guards
// the plugin's other tools does not apply to them: suspending a Flux
// Kustomization is how Flux expects to be paused.
func (e *ToolEngine) profileObject(ctx context.Context, p profile, req pluginsdk.ToolRequest) (*target, *unstructured.Unstructured, error) {
	if err := e.profileOn(p); err != nil {
		return nil, nil, err
	}
	group, kind, ns, name, err := p.toolTarget(req)
	if err != nil {
		return nil, nil, err
	}
	r, err := e.custom.lookup(group, kind)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", req.Tool, err)
	}
	if r.namespaced && !e.config.inScope(ns) {
		return nil, nil, fmt.Errorf("namespace %q is %w: allow it in tools.namespaces", ns, ErrOutOfScope)
	}
	label := strings.ToLower(kind) + "/" + ns + "/" + name
	t := dynamicTarget(r.targetKind(), label, name, e.custom.resource(r, ns))
	t.assetType = r.assetType
	obj, err := t.get(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", label, err)
	}
	u := obj.(*unstructured.Unstructured)
	if !e.selector.Matches(labels.Set(u.GetLabels())) {
		return nil, nil, fmt.Errorf("%s does not match tools.selector %q: %w", label, e.config.Selector, ErrOutOfScope)
	}
	return t, u, nil
}

func (e *ToolEngine) prepareProfile(ctx context.Context, p profile, req pluginsdk.ToolRequest) (*target, object, *change, error) {
	t, obj, err := e.profileObject(ctx, p, req)
	if err != nil {
		return nil, nil, nil, err
	}
	ch, err := p.change(e, req, obj)
	if err != nil {
		return nil, nil, nil, err
	}
	if ref := metav1.GetControllerOf(obj); ref != nil {
		ch.warnings = append(ch.warnings, fmt.Sprintf("%s is controlled by %s %s, which may revert this change", t.label, ref.Kind, ref.Name))
	}
	return t, obj, ch, nil
}
