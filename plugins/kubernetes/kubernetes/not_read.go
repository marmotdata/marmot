package kubernetes

import (
	"fmt"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// maxNamedNamespaces bounds the namespaces one reason names, so the advice after them is never cut off.
const maxNamedNamespaces = 5

// unreadGroup is one kind of resource a run could not list, in every namespace where that failed the same way, so that one missing permission reads as one warning.
type unreadGroup struct {
	resource, assetType string
	forbidden           bool
	// err is the first error, which speaks for the others.
	err        error
	namespaces []string
}

// sawList notes how listing a resource went in a namespace, or in the whole cluster when the namespace is empty.
func (d *Discoverer) sawList(resource, assetType, namespace string, err error) {
	if err == nil {
		d.listed = true
		return
	}
	log.Warn().Err(err).Str("resource", resource).Str("namespace", namespace).Msg("Failed to list resources")
	forbidden := apierrors.IsForbidden(err)
	for _, g := range d.unread {
		if g.resource == resource && g.forbidden == forbidden {
			g.namespaces = append(g.namespaces, namespace)
			return
		}
	}
	d.unread = append(d.unread, &unreadGroup{resource: resource, assetType: assetType, forbidden: forbidden, err: err, namespaces: []string{namespace}})
}

// notReadParts names what the run could not read, so Marmot keeps what earlier runs found there.
func (d *Discoverer) notReadParts() []pluginsdk.NotRead {
	var parts []pluginsdk.NotRead
	for _, name := range d.unreadNamespaces {
		parts = append(parts, pluginsdk.NotRead{
			Under:  d.assetMRN("Namespace", name),
			Reason: fmt.Sprintf("The plugin may not get %s. Allow that in its role, or take a namespace that no longer exists out of the pipeline.", inNamespaces(d.unreadNamespaces)),
		})
	}
	for _, g := range d.unread {
		where := " in the cluster"
		if g.namespaces[0] != "" {
			where = " in " + inNamespaces(g.namespaces)
		}
		reason := fmt.Sprintf("The plugin may not list %s%s. Allow that in its role.", g.resource, where)
		if !g.forbidden {
			failed := "failed"
			if len(g.namespaces) > 1 {
				failed = "failed, first with"
			}
			reason = fmt.Sprintf("Listing %s%s %s: %s.", g.resource, where, failed, strings.TrimSuffix(g.err.Error(), "."))
		}
		// Only a catalogued namespace holds its objects by CONTAINS links; without them the kind is kept wherever it is.
		if g.namespaces[0] == "" || !d.config.DiscoverNamespaces {
			parts = append(parts, pluginsdk.NotRead{Type: g.assetType, Reason: reason})
			continue
		}
		for _, ns := range g.namespaces {
			parts = append(parts, pluginsdk.NotRead{Under: d.assetMRN("Namespace", ns), Type: g.assetType, Reason: reason})
		}
	}
	return parts
}

func inNamespaces(names []string) string {
	switch n := len(names); {
	case n == 1:
		return "the namespace " + names[0]
	case n > maxNamedNamespaces:
		return fmt.Sprintf("the namespaces %s and %d more", strings.Join(names[:maxNamedNamespaces], ", "), n-maxNamedNamespaces)
	default:
		return fmt.Sprintf("the namespaces %s and %s", strings.Join(names[:n-1], ", "), names[n-1])
	}
}
