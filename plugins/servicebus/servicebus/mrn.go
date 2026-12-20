package servicebus

import "strings"

// Namespace names are unique across Azure and case-insensitive, so a namespace's MRN is its name in lower case, and everything in it is named under that: a queue or topic by its name, a subscription by its topic then its own name. Forwarding stays inside a namespace, so every lineage edge joins two of the plugin's own assets. This file is the only place MRNs are built.

func (b *builder) namespaceMRN(ns string) string {
	return b.config.AssetMRN(namespaceType, provider, strings.ToLower(ns))
}

func (b *builder) queueMRN(ns, q string) string {
	return b.config.AssetMRN(queueType, provider, strings.ToLower(ns), q)
}

func (b *builder) topicMRN(ns, t string) string {
	return b.config.AssetMRN(topicType, provider, strings.ToLower(ns), t)
}

func (b *builder) subscriptionMRN(ns, t, s string) string {
	return b.config.AssetMRN(subscriptionType, provider, strings.ToLower(ns), t, s)
}
