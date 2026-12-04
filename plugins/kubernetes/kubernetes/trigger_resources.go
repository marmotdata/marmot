package kubernetes

import (
	"context"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"
)

// resourceIndexer is one custom resource type's informer cache.
type resourceIndexer struct {
	r       resolvedType
	indexer cache.Indexer
}

// setupResources watches the custom resource types the plugin config
// catalogues, through dynamic informers, one per namespace like the typed
// ones, and one across the cluster for cluster-scoped types.
func (w *TriggerWatch) setupResources(params map[string]any) error {
	if w.custom == nil {
		return invalid("%s needs resources or profiles in the plugin config", w.trigger)
	}
	types, err := w.custom.resolve()
	if err != nil {
		return err
	}
	if kinds := listParam(params, "kinds", nil); len(kinds) > 0 {
		for _, k := range kinds {
			if !slices.ContainsFunc(types, func(r resolvedType) bool { return r.kind == k }) {
				return invalid("kind %q is not one the plugin's resources or profiles catalogue, or the API server does not serve it", k)
			}
		}
		types = slices.DeleteFunc(slices.Clone(types), func(r resolvedType) bool { return !slices.Contains(kinds, r.kind) })
	}
	if len(types) == 0 {
		return invalid("%s has nothing to watch: none of the configured custom resource types is served", w.trigger)
	}
	conditions := listParam(params, "conditions", resourceConditions)
	ignored := listParam(params, "ignore_reasons", nil)
	includeSuspended, _ := params["include_suspended"].(bool)

	newFactory := func(ns string) dynamicinformer.DynamicSharedInformerFactory {
		f := dynamicinformer.NewFilteredDynamicSharedInformerFactory(w.custom.client, informerResync, ns, nil)
		w.dynamicFactories = append(w.dynamicFactories, f)
		return f
	}
	namespaced := []dynamicinformer.DynamicSharedInformerFactory{}
	if w.namespaces == nil {
		namespaced = append(namespaced, newFactory(metav1.NamespaceAll))
	} else {
		for _, ns := range w.namespaces {
			namespaced = append(namespaced, newFactory(ns))
		}
	}
	var cluster dynamicinformer.DynamicSharedInformerFactory

	var indexers []resourceIndexer
	for _, r := range types {
		factories := namespaced
		if !r.namespaced {
			if cluster == nil {
				cluster = newFactory(metav1.NamespaceAll)
			}
			factories = []dynamicinformer.DynamicSharedInformerFactory{cluster}
		}
		for _, f := range factories {
			inf := f.ForResource(r.gvr).Informer()
			if err := inf.SetTransform(stripManagedFields); err != nil {
				return err
			}
			indexers = append(indexers, resourceIndexer{r, inf.GetIndexer()})
		}
		cr, r := w.custom, r
		w.need = append(w.need, resourceCheck{what: r.gvr.Resource + "." + r.gvr.Group, cluster: !r.namespaced, list: func(ctx context.Context, ns string) error {
			_, err := cr.resource(r, ns).List(ctx, metav1.ListOptions{Limit: 1})
			return err
		}})
	}

	w.observe = func(time.Time) []observation {
		var out []observation
		for _, ri := range indexers {
			for _, item := range ri.indexer.List() {
				u, ok := item.(*unstructured.Unstructured)
				if !ok {
					continue
				}
				ns := ""
				if ri.r.namespaced {
					ns = u.GetNamespace()
				}
				if !w.admits(ns, u.GetLabels()) {
					continue
				}
				h := healthOf(u)
				if h.condition == "" || !slices.Contains(conditions, h.condition) || slices.Contains(ignored, h.reason) {
					continue
				}
				if h.suspended && !includeSuspended {
					continue
				}
				facts := map[string]any{
					"kind":       ri.r.kind,
					"api_group":  ri.r.gvr.Group,
					"generation": h.generation,
					"suspended":  h.suspended,
				}
				if h.hasObserved {
					facts["observed_generation"] = h.observedGeneration
				}
				out = append(out, observation{
					target:       pluginsdk.TriggerTarget{Kind: ri.r.targetKind(), Namespace: ns, Name: u.GetName()},
					condition:    h.condition,
					reason:       firstNonEmpty(h.reason, h.status),
					detail:       stripControl(h.message),
					since:        h.since,
					resourceKind: ri.r.gvr.Group + "/" + ri.r.kind,
					facts:        facts,
				})
			}
		}
		return out
	}
	return nil
}
