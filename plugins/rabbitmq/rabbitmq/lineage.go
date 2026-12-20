package rabbitmq

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// lineage collects edges once each, and knows the MRN of every object this run catalogues so an edge never points at an object left out.
type lineage struct {
	config *Config
	known  map[endpoint]string
	seen   map[string]bool
	edges  []pluginsdk.LineageEdge
}

func newLineage(config *Config) *lineage {
	return &lineage{config: config, known: map[endpoint]string{}, seen: map[string]bool{}}
}

func (l *lineage) add(e endpoint, mrnValue string) { l.known[e] = mrnValue }

// local returns the MRN of an object this run catalogues. A queue is looked up under the Queue type whatever its own type, since a shovel or binding cannot tell a stream from a queue.
func (l *lineage) local(vh, assetType, name string) (string, bool) {
	m, ok := l.known[endpoint{VHost: vh, Type: assetType, Name: name}]
	return m, ok
}

func (l *lineage) edge(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "\x00" + target + "\x00" + edgeType
	if l.seen[key] {
		return
	}
	l.seen[key] = true
	l.edges = append(l.edges, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// resolve is the MRN of a shovel or federation end: this run's own object when it is on this broker, or a host-hinted MRN on another one. ok is false for an object on this broker that this run does not catalogue.
func (l *lineage) resolve(e endpoint) (string, bool) {
	if e.Host == "" {
		return l.local(e.VHost, e.Type, e.Name)
	}
	return remoteMRN(e), true
}

// vhost adds the lineage of one virtual host: bindings, dead lettering, shovels and federation.
func (l *lineage) vhost(st *vhostState) {
	vh := st.vhost.Name

	// Bindings: an exchange FEEDS each queue and exchange it is bound to. Several routing keys between the same pair collapse into one edge, since an edge carries no routing key.
	for _, b := range st.bindings {
		src, ok := l.local(vh, exchangeType, b.Source)
		if !ok {
			continue
		}
		destType := queueType
		if b.DestinationType == "exchange" {
			destType = exchangeType
		}
		if dst, ok := l.local(vh, destType, b.Destination); ok {
			l.edge(src, dst, "FEEDS")
		}
	}

	// Alternate exchanges: an exchange passes the messages it cannot route to its alternate exchange, from its argument or else its policy.
	policyDefs := map[string]map[string]any{}
	for _, p := range st.policies {
		policyDefs[p.Name] = p.Definition
	}
	for _, e := range st.exchanges {
		ae, _ := e.Arguments["alternate-exchange"].(string)
		if ae == "" && e.Policy != "" {
			ae, _ = policyDefs[e.Policy]["alternate-exchange"].(string)
		}
		if ae == "" {
			continue
		}
		src, ok := l.local(vh, exchangeType, e.Name)
		if !ok {
			continue
		}
		if dst, ok := l.local(vh, exchangeType, ae); ok {
			l.edge(src, dst, "FEEDS")
		}
	}

	// Dead lettering: a queue's rejected and expired messages go to its dead letter exchange, from the queue's argument or else its policy.
	for _, q := range st.queues {
		dlx, _ := q.Arguments["x-dead-letter-exchange"].(string)
		if dlx == "" {
			dlx, _ = q.EffectivePolicy["dead-letter-exchange"].(string)
		}
		if dlx == "" {
			continue
		}
		src, ok := l.local(vh, queueType, q.Name)
		if !ok {
			continue
		}
		if dst, ok := l.local(vh, exchangeType, dlx); ok {
			l.edge(src, dst, "DLQ")
		}
	}

	for _, p := range st.shovels {
		src, dst, ok := shovelEnds(p.Value)
		if !ok {
			continue
		}
		s, okS := l.resolve(src)
		d, okD := l.resolve(dst)
		if okS && okD {
			l.edge(s, d, "FEEDS")
		}
	}

	l.federation(st)
}

// federation links each upstream exchange or queue to the local exchange or queue that a federation policy applies to.
func (l *lineage) federation(st *vhostState) {
	vh := st.vhost.Name
	upstreams := map[string]map[string]any{}
	for _, p := range st.upstreams {
		var v map[string]any
		if json.Unmarshal(p.Value, &v) == nil {
			upstreams[p.Name] = v
		}
	}
	sets := map[string][]map[string]any{}
	for _, p := range st.sets {
		var v []map[string]any
		if json.Unmarshal(p.Value, &v) == nil {
			sets[p.Name] = v
		}
	}
	policies := map[string]map[string]any{}
	for _, p := range st.policies {
		policies[p.Name] = p.Definition
	}

	for _, e := range st.exchanges {
		local, ok := l.local(vh, exchangeType, e.Name)
		if !ok || e.Policy == "" {
			continue
		}
		for _, u := range federatedFrom(policies[e.Policy], upstreams, sets) {
			l.federationEdge(u, "exchange", exchangeType, e.Name, local)
		}
	}
	for _, q := range st.queues {
		local, ok := l.local(vh, queueType, q.Name)
		if !ok {
			continue
		}
		for _, u := range federatedFrom(q.EffectivePolicy, upstreams, sets) {
			l.federationEdge(u, "queue", queueType, q.Name, local)
		}
	}
}

func (l *lineage) federationEdge(upstream map[string]any, nameKey, assetType, localName, localMRN string) {
	host, vh, ok := amqpTarget(firstURI(upstream["uri"]))
	if !ok {
		return
	}
	name, _ := upstream[nameKey].(string)
	if name == "" {
		name = localName
	}
	if src, ok := l.resolve(endpoint{Host: host, VHost: vh, Type: assetType, Name: name}); ok {
		l.edge(src, localMRN, "FEEDS")
	}
}

// federatedFrom returns the upstreams a policy definition federates from, with any field a set entry overrides applied, sorted by name.
func federatedFrom(def map[string]any, upstreams map[string]map[string]any, sets map[string][]map[string]any) []map[string]any {
	if def == nil {
		return nil
	}
	var out []map[string]any
	if name, ok := def["federation-upstream"].(string); ok && name != "" {
		if u, ok := upstreams[name]; ok {
			out = append(out, u)
		}
	}
	if set, ok := def["federation-upstream-set"].(string); ok && set != "" {
		if set == "all" {
			names := make([]string, 0, len(upstreams))
			for n := range upstreams {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				out = append(out, upstreams[n])
			}
		} else {
			for _, entry := range sets[set] {
				name, _ := entry["upstream"].(string)
				u, ok := upstreams[name]
				if !ok {
					continue
				}
				merged := map[string]any{}
				for k, v := range u {
					merged[k] = v
				}
				for k, v := range entry {
					if k != "upstream" {
						merged[k] = v
					}
				}
				out = append(out, merged)
			}
		}
	}
	return out
}

// firstURI reads a URI field that may be one URI or a list of them for several nodes of one cluster.
func firstURI(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

// shovelValue is the part of a dynamic shovel's definition that says where it moves messages.
type shovelValue struct {
	SrcURI          any    `json:"src-uri"`
	SrcProtocol     string `json:"src-protocol"`
	SrcQueue        string `json:"src-queue"`
	SrcExchange     string `json:"src-exchange"`
	SrcExchangeKey  string `json:"src-exchange-key"`
	SrcAddress      string `json:"src-address"`
	DestURI         any    `json:"dest-uri"`
	DestProtocol    string `json:"dest-protocol"`
	DestQueue       string `json:"dest-queue"`
	DestExchange    string `json:"dest-exchange"`
	DestExchangeKey string `json:"dest-exchange-key"`
	DestAddress     string `json:"dest-address"`
}

// shovelEnds reads the source and destination of an AMQP 0-9-1 shovel. A shovel that speaks AMQP 1.0 names addresses, not exchanges or queues, and one that publishes to the default exchange has no destination to catalog; both give ok false.
func shovelEnds(raw json.RawMessage) (src, dst endpoint, ok bool) {
	var v shovelValue
	if json.Unmarshal(raw, &v) != nil {
		return src, dst, false
	}
	if !isAMQP091(v.SrcProtocol) || !isAMQP091(v.DestProtocol) {
		return src, dst, false
	}
	srcHost, srcVH, okS := amqpTarget(firstURI(v.SrcURI))
	dstHost, dstVH, okD := amqpTarget(firstURI(v.DestURI))
	if !okS || !okD {
		return src, dst, false
	}
	src = endpoint{Host: srcHost, VHost: srcVH}
	switch {
	case v.SrcQueue != "":
		src.Type, src.Name = queueType, v.SrcQueue
	case v.SrcExchange != "":
		src.Type, src.Name = exchangeType, v.SrcExchange
	default:
		return src, dst, false
	}
	dst = endpoint{Host: dstHost, VHost: dstVH}
	switch {
	case v.DestQueue != "":
		dst.Type, dst.Name = queueType, v.DestQueue
	case v.DestExchange != "":
		dst.Type, dst.Name = exchangeType, v.DestExchange
	default:
		return src, dst, false
	}
	return src, dst, true
}

func isAMQP091(protocol string) bool { return protocol == "" || protocol == "amqp091" }

// shovelList is the shovels of a virtual host for its metadata, sorted by name, with credentials taken out of every URI.
func shovelList(params []parameter) []map[string]any {
	out := make([]map[string]any, 0, len(params))
	for _, p := range params {
		var v shovelValue
		if json.Unmarshal(p.Value, &v) != nil {
			continue
		}
		entry := map[string]any{"name": p.Name}
		set := func(key, value string) {
			if value != "" {
				entry[key] = value
			}
		}
		set("source_uri", redactURI(firstURI(v.SrcURI)))
		set("source_protocol", v.SrcProtocol)
		set("source_queue", v.SrcQueue)
		set("source_exchange", v.SrcExchange)
		set("source_exchange_key", v.SrcExchangeKey)
		set("source_address", v.SrcAddress)
		set("destination_uri", redactURI(firstURI(v.DestURI)))
		set("destination_protocol", v.DestProtocol)
		set("destination_queue", v.DestQueue)
		set("destination_exchange", v.DestExchange)
		set("destination_exchange_key", v.DestExchangeKey)
		set("destination_address", v.DestAddress)
		out = append(out, entry)
	}
	sortByName(out)
	return out
}

// upstreamList is the federation upstreams of a virtual host for its metadata, sorted by name, with credentials taken out of every URI.
func upstreamList(params []parameter) []map[string]any {
	out := make([]map[string]any, 0, len(params))
	for _, p := range params {
		var v map[string]any
		if json.Unmarshal(p.Value, &v) != nil {
			continue
		}
		entry := map[string]any{"name": p.Name, "uri": redactURI(firstURI(v["uri"]))}
		for _, key := range []string{"exchange", "queue"} {
			if s, ok := v[key].(string); ok && s != "" {
				entry[key] = s
			}
		}
		out = append(out, entry)
	}
	sortByName(out)
	return out
}

func sortByName(list []map[string]any) {
	slices.SortFunc(list, func(a, b map[string]any) int {
		return strings.Compare(a["name"].(string), b["name"].(string))
	})
}
