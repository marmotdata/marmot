package kubernetes

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// clusterScope names the cluster by the UID of its kube-system namespace, which stays the same for as long as the cluster does and differs between clusters. Without the right to read it there is no scope, and what only means something inside the cluster is not sent.
func (d *Discoverer) clusterScope(ctx context.Context) (string, error) {
	ns, err := d.client.CoreV1().Namespaces().Get(ctx, metav1.NamespaceSystem, metav1.GetOptions{})
	switch {
	case apierrors.IsForbidden(err), apierrors.IsUnauthorized(err), apierrors.IsNotFound(err):
		log.Warn().Msg("The namespace kube-system can't be read, so nothing can be linked to the services of this cluster. Allow get on namespaces")
		return "", nil
	case err != nil:
		// The links to this cluster would go until the next run.
		return "", fmt.Errorf("reading the namespace kube-system: %w", err)
	case ns.UID == "":
		return "", nil
	}
	return "kubernetes:" + string(ns.UID), nil
}

// serviceAnswers are the addresses a Service is reached at: its names and addresses inside the cluster, and those its load balancer was given. What anybody can write on a Service without it being so is left out: external names and IPs, annotations and node ports, which every node answers for all Services.
func (d *Discoverer) serviceAnswers(svc corev1.Service) []pluginsdk.Identifier {
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		return nil
	}
	name := svc.Name + "." + svc.Namespace
	inside := append([]string{name, name + ".svc", name + ".svc.cluster.local"}, svc.Spec.ClusterIPs...)
	if len(svc.Spec.ClusterIPs) == 0 {
		inside = append(inside, svc.Spec.ClusterIP)
	}
	var balancer []string
	if svc.Spec.Type == corev1.ServiceTypeLoadBalancer {
		for _, ingress := range svc.Status.LoadBalancer.Ingress {
			balancer = append(balancer, ingress.IP)
			// Some clouds copy the host name from an annotation, which whoever may edit the Service writes.
			if !annotated(svc, ingress.Hostname) {
				balancer = append(balancer, ingress.Hostname)
			}
		}
	}

	var answers []pluginsdk.Identifier
	add := func(host string, port int32, scoped bool) {
		if host == "" || host == corev1.ClusterIPNone {
			return
		}
		id, ok := pluginsdk.HostIdentifier(net.JoinHostPort(host, strconv.Itoa(int(port))))
		if !ok {
			return
		}
		if scoped || id.NeedsScope() {
			if d.scope == "" {
				return
			}
			id = id.In(d.scope)
		}
		answers = append(answers, id)
	}
	for _, port := range svc.Spec.Ports {
		if port.Protocol != "" && port.Protocol != corev1.ProtocolTCP {
			continue
		}
		for _, host := range inside {
			add(host, port.Port, true)
		}
		for _, host := range balancer {
			add(host, port.Port, false)
		}
	}
	return answers
}

// namedAs is what a query names a thing of this cluster by, such as ("deployment", "media", "jellyfin"), and the same beside the cluster's name for a query that says which cluster it means.
func (d *Discoverer) namedAs(kind string, names ...string) []pluginsdk.Identifier {
	if d.scope == "" {
		return nil
	}
	var answers []pluginsdk.Identifier
	add := func(levels ...string) {
		if id, ok := pluginsdk.ObjectIdentifier(levels...); ok {
			answers = append(answers, id.In(d.scope))
		}
	}
	levels := append([]string{kind}, names...)
	add(levels...)
	if d.config.ClusterName != "" {
		add(append([]string{"cluster", d.config.ClusterName}, levels...)...)
	}
	return answers
}

// annotated reports whether a host name stands in an annotation of a Service.
func annotated(svc corev1.Service, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, value := range svc.Annotations {
		if strings.Contains(strings.ToLower(value), host) {
			return true
		}
	}
	return false
}
