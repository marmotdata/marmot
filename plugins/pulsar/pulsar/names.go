package pulsar

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	persistent    = "persistent"
	nonPersistent = "non-persistent"
)

// namespaceName is a Pulsar namespace, tenant/namespace.
type namespaceName struct {
	Tenant    string
	Namespace string
}

func (n namespaceName) String() string { return n.Tenant + "/" + n.Namespace }

// parseNamespace reads "tenant/namespace".
func parseNamespace(s string) (namespaceName, error) {
	tenant, ns, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok || tenant == "" || ns == "" || strings.Contains(ns, "/") {
		return namespaceName{}, fmt.Errorf("namespace %q is not tenant/namespace", s)
	}
	return namespaceName{Tenant: tenant, Namespace: ns}, nil
}

// topicName is a Pulsar topic: its persistence, tenant, namespace and local name.
type topicName struct {
	Persistence string
	Tenant      string
	Namespace   string
	Local       string
}

func (t topicName) String() string {
	return t.Persistence + "://" + t.Tenant + "/" + t.Namespace + "/" + t.Local
}

func (t topicName) ns() namespaceName { return namespaceName{Tenant: t.Tenant, Namespace: t.Namespace} }

var partitionSuffix = regexp.MustCompile(`-partition-\d+$`)

// parent returns the partitioned topic a partition belongs to, or the topic itself.
func (t topicName) parent() topicName {
	t.Local = partitionSuffix.ReplaceAllString(t.Local, "")
	return t
}

// parseTopic reads a topic name the way Pulsar does: "persistent://tenant/ns/topic" in full, "tenant/ns/topic" as persistent, and a bare "topic" as persistent in public/default.
func parseTopic(s string) (topicName, error) {
	s = strings.TrimSpace(s)
	t := topicName{Persistence: persistent}
	if scheme, rest, ok := strings.Cut(s, "://"); ok {
		if scheme != persistent && scheme != nonPersistent {
			return topicName{}, fmt.Errorf("topic %q has an unknown domain %q", s, scheme)
		}
		t.Persistence = scheme
		s = rest
	}
	parts := strings.Split(s, "/")
	switch {
	case len(parts) == 1 && parts[0] != "":
		t.Tenant, t.Namespace, t.Local = "public", "default", parts[0]
	case len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != "":
		t.Tenant, t.Namespace, t.Local = parts[0], parts[1], parts[2]
	default:
		return topicName{}, fmt.Errorf("topic %q is not a Pulsar topic name", s)
	}
	return t, nil
}
