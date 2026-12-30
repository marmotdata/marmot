package mcp

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"

	"github.com/marmotdata/marmot/internal/core/agent"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

// Edge types that link two assets without moving data from one to the other. Every edge is stored from source to target, so a container is the source and the table that holds a foreign key is the source.
const (
	edgeContains   = "CONTAINS"
	edgeForeignKey = "FOREIGN_KEY"
	edgeReferences = "REFERENCES"
	edgeDeploys    = "DEPLOYS"
	edgeExposes    = "EXPOSES"
	edgeRuns       = "RUNS"
	// Links between sources that move no data, as assetlinks has them
	edgeDeployedAs = "DEPLOYED_AS"
	edgeBuiltInto  = "BUILT_INTO"
	edgeLeadsTo    = "LEADS_TO"
	edgeSameAs     = "SAME_AS"
)

func edgeTypeOf(e lineage.LineageEdge) string { return strings.ToUpper(strings.TrimSpace(e.Type)) }

// movesData reports whether an edge is lineage in the plain sense: what the source holds ends up in the target.
func movesData(e lineage.LineageEdge) bool {
	switch edgeTypeOf(e) {
	case edgeContains, edgeForeignKey, edgeReferences, edgeDeploys, edgeExposes, edgeDeployedAs, edgeBuiltInto, edgeLeadsTo, edgeSameAs:
		return false
	case edgeRuns:
		// A job runs a pipeline, whose tables are then its work. A workload runs an image and gives it nothing.
		return !isWorkload(e.Source)
	}
	return true
}

// doesWork reports whether an edge says what something does to another, and not only that it holds or names it.
func doesWork(e lineage.LineageEdge) bool {
	switch edgeTypeOf(e) {
	case edgeContains, edgeForeignKey, edgeReferences:
		return false
	}
	return true
}

// workloads are the types that run images.
var workloads = []string{"container", "cronjob", "daemonset", "deployment", "pod", "replicaset", "statefulset"}

func isWorkload(assetMRN string) bool {
	m, err := mrn.ParseMRN(assetMRN)
	return err == nil && (slices.Contains(workloads, m.Type) || m.Type == "job" && m.Provider == "kubernetes")
}

// edgeSentence says what an edge means with its source and target named, such as "orders has a foreign key to customers".
func edgeSentence(e lineage.LineageEdge, source, target string) string {
	switch edgeTypeOf(e) {
	case edgeContains:
		return source + " contains " + target
	case edgeForeignKey:
		return source + " has a foreign key to " + target
	case edgeReferences:
		return source + " refers to " + target
	case edgeDeploys:
		return source + " deploys " + target
	case edgeExposes:
		return source + " exposes " + target
	case edgeRuns:
		return source + " runs " + target
	case edgeDeployedAs:
		return target + " is deployed from " + source
	case edgeBuiltInto:
		return target + " is built from " + source
	case edgeLeadsTo:
		return source + " leads to " + target
	case edgeSameAs:
		return source + " is the same thing as " + target
	case "SERVES":
		return source + " serves " + target
	case "WATCHED_BY":
		return target + " watches " + source
	case "STORES":
		return target + " is stored on " + source
	case "CONSUMES":
		return target + " consumes " + source
	case "USES":
		return target + " uses " + source
	case "PRODUCES":
		return source + " produces " + target
	case "CREATES":
		return source + " creates " + target
	case "TRIGGERS":
		return source + " triggers " + target
	case "DLQ":
		return source + " sends failed messages to " + target
	case "DEPENDS_ON":
		return target + " depends on " + source
	case "VIEW_OF":
		return target + " is a view of " + source
	case agent.EdgeTypeAgentLookup:
		return target + " looked up " + source
	case dataquery.EdgeTypeDataQuery:
		return target + " queried " + source
	}
	return source + " feeds " + target
}

// lineageLink is an asset found by a lineage read and how it is linked to the one asked about.
type lineageLink struct {
	node lineage.LineageNode
	// upstream is the side it was found on; hops is how far away.
	upstream bool
	hops     int
	// flow is set when every step between the two moves data, so upstream feeds and downstream is fed.
	flow bool
	// works is set when every step moves data, deploys, exposes or runs something, which says more than what holds or names it.
	works bool
	// words says what links it to the asset one step nearer, empty when the edge is not known.
	words string
}

// maxPartitionsNamed is how many partitions of a table are named where its lineage is read.
const maxPartitionsNamed = 20

// partitionNames are the names of partitions without the database and schema, which are their table's.
func partitionNames(mrns []string) []string {
	names := make([]string, 0, len(mrns))
	for _, m := range mrns {
		names = append(names, oneLine(m[strings.LastIndexAny(m, "./")+1:]))
	}
	return names
}

// readLinks sorts out what a lineage read returned: which assets data moves to or from, and which are only linked by containment, a key or a reference. A node whose edges are missing counts as flow, as lineage without a type does. The root's own partitions are parts of it and come apart from its links.
func readLinks(resp *lineage.LineageResponse, root *asset.Asset) ([]lineageLink, []*asset.Asset) {
	rootID := idFor(root)
	names := map[string]string{rootID: oneLine(deref(root.Name))}
	depth := map[string]int{rootID: 0}
	split := map[string]int{rootID: 0}
	for _, n := range resp.Nodes {
		if n.Asset != nil && n.Partitions > 0 {
			split[idFor(n.Asset)] = max(n.Partitions, n.LowestPartitions)
		}
		if n.Asset != nil && n.Asset.ID != root.ID {
			names[idFor(n.Asset)] = oneLine(deref(n.Asset.Name))
			depth[idFor(n.Asset)] = n.Depth
		}
	}
	into, outOf := map[string][]lineage.LineageEdge{}, map[string][]lineage.LineageEdge{}
	for _, e := range resp.Edges {
		into[e.Target] = append(into[e.Target], e)
		outOf[e.Source] = append(outOf[e.Source], e)
	}
	isPartition := map[string]bool{}
	for _, e := range outOf[rootID] {
		isPartition[e.Target] = split[rootID] > 0 && edgeTypeOf(e) == edgeContains
	}
	say := func(e lineage.LineageEdge) string {
		if e.Target == rootID && split[e.Source] > 0 && edgeTypeOf(e) == edgeContains {
			return names[e.Target] + " is a partition of " + names[e.Source]
		}
		words := edgeSentence(e, names[e.Source], names[e.Target])
		// Two jobs can each link a partition of their own, which are then two edges.
		named := map[string]bool{}
		for _, same := range outOf[e.Source] {
			if same.Target != e.Target || edgeTypeOf(same) != edgeTypeOf(e) {
				continue
			}
			if same.LinkedPartitions == 0 {
				return words
			}
			named[same.Partition] = true
		}
		if len(named) == 1 && e.Partition != "" {
			return words + " (only its partition " + oneLine(e.Partition) + ")"
		}
		if n, of := e.LinkedPartitions, max(split[e.Source], split[e.Target]); n < of {
			which := ""
			if names := partitionNames(e.LinkedPartitionMRNs); len(names) > 0 {
				which = ": " + strings.Join(names, ", ")
			}
			return fmt.Sprintf("%s (a link of %d of its %d partitions%s)", words, n, of, which)
		}
		return words
	}
	type step struct {
		hops int
		edge lineage.LineageEdge
	}
	// follow walks only the edges along says, away from the root on one side
	follow := func(edges map[string][]lineage.LineageEdge, far func(lineage.LineageEdge) string, along func(lineage.LineageEdge) bool) map[string]step {
		reached := map[string]step{}
		at := []string{rootID}
		for hops := 1; len(at) > 0; hops++ {
			var next []string
			for _, from := range at {
				for _, e := range edges[from] {
					to := far(e)
					if _, seen := reached[to]; seen || to == rootID || !along(e) {
						continue
					}
					reached[to] = step{hops, e}
					next = append(next, to)
				}
			}
			at = next
		}
		return reached
	}
	source := func(e lineage.LineageEdge) string { return e.Source }
	target := func(e lineage.LineageEdge) string { return e.Target }
	feeds, fed := follow(into, source, movesData), follow(outOf, target, movesData)
	worksUp, worksDown := follow(into, source, doesWork), follow(outOf, target, doesWork)

	var links []lineageLink
	var partitions []*asset.Asset
	for _, n := range resp.Nodes {
		if n.Asset == nil || n.Asset.ID == root.ID || n.Depth == 0 {
			continue
		}
		id := idFor(n.Asset)
		if isPartition[id] && n.Asset.Type == "Table" {
			partitions = append(partitions, n.Asset)
			continue
		}
		l := lineageLink{node: n, upstream: n.Depth < 0, hops: abs(n.Depth)}
		reached, works, edges, far, nearer := fed, worksDown, into[id], source, n.Depth-1
		if l.upstream {
			reached, works, edges, far, nearer = feeds, worksUp, outOf[id], target, n.Depth+1
		}
		if s, ok := reached[id]; ok {
			l.flow, l.hops, l.words = true, s.hops, say(s.edge)
			links = append(links, l)
			continue
		}
		if s, ok := works[id]; ok {
			l.works, l.hops, l.words = true, s.hops, say(s.edge)
			links = append(links, l)
			continue
		}
		l.flow = true
		for _, e := range edges {
			if d, ok := depth[far(e)]; ok && d == nearer {
				l.flow, l.words = false, say(e)
				break
			}
		}
		links = append(links, l)
	}
	sort.SliceStable(links, func(i, j int) bool {
		if links[i].hops != links[j].hops {
			return links[i].hops < links[j].hops
		}
		return deref(links[i].node.Asset.Name) < deref(links[j].node.Asset.Name)
	})
	return links, partitions
}

// lineageSection lists what a lineage read found, nearest first and up to limit assets: what feeds the asset, what it feeds, then what is only linked to it by containment, a key or a reference. A side that was asked for and has no data flow says so.
func lineageSection(resp *lineage.LineageResponse, limit int, root *asset.Asset, direction string) string {
	links, partitions := readLinks(resp, root)
	if len(links)+len(partitions) == 0 {
		return ""
	}
	var up, down, other []lineageLink
	for _, l := range links {
		switch {
		case !l.flow:
			other = append(other, l)
		case l.upstream:
			up = append(up, l)
		default:
			down = append(down, l)
		}
	}
	// What deploys, exposes or runs something is told before what only holds or names it, which can be very much
	works := slices.DeleteFunc(slices.Clone(other), func(l lineageLink) bool { return !l.works })
	other = slices.Concat(works, slices.DeleteFunc(other, func(l lineageLink) bool { return l.works }))
	name := oneLine(deref(root.Name))
	var b strings.Builder
	if n := len(partitions); n > 0 {
		var named []string
		for _, p := range partitions[:min(n, maxPartitionsNamed)] {
			named = append(named, oneLine(deref(p.Name)))
		}
		more := ""
		if n > len(named) {
			more = fmt.Sprintf(" and %d more", n-len(named))
		}
		fmt.Fprintf(&b, "PARTITIONS: %s is one table split into %d: %s%s. A link of a partition is given as a link of %s.\n", name, n, strings.Join(named, ", "), more, name)
	}
	shown := 0
	write := func(title string, ls []lineageLink) {
		fmt.Fprintf(&b, "%s (%d):\n", title, len(ls))
		for _, l := range ls {
			if shown == limit {
				return
			}
			fmt.Fprintf(&b, "- %s: %s (%s) %s", plural(l.hops, "hop"), oneLine(deref(l.node.Asset.Name)), oneLine(l.node.Asset.Type), oneLine(idFor(l.node.Asset)))
			if l.node.LastRunStatus != "" {
				fmt.Fprintf(&b, " [last run %s]", oneLine(l.node.LastRunStatus))
			}
			if l.node.Partitions > 0 {
				fmt.Fprintf(&b, " [%s]", plural(max(l.node.Partitions, l.node.LowestPartitions), "partition"))
			}
			if l.node.Asset.IsStub {
				b.WriteString(" [placeholder]")
			}
			if l.words != "" {
				b.WriteString("; " + l.words)
			}
			b.WriteString("\n")
			shown++
		}
	}
	if len(up) > 0 {
		write("UPSTREAM: these feed "+name, up)
	} else if direction != "downstream" {
		fmt.Fprintf(&b, "UPSTREAM: nothing is recorded as feeding %s, so say that this is not known.\n", name)
	}
	if len(down) > 0 {
		write("DOWNSTREAM: "+name+" feeds these", down)
	} else if direction != "upstream" {
		fmt.Fprintf(&b, "DOWNSTREAM: %s is not recorded as feeding anything, so say that this is not known.\n", name)
	}
	if len(other) > 0 {
		write("LINKED WITHOUT DATA FLOW: these neither feed "+name+" nor are fed by it", other)
	}
	if omitted := len(links) - shown; omitted > 0 {
		fmt.Fprintf(&b, "%d more not shown.\n", omitted)
	}
	if resp.MoreLinks > 0 {
		b.WriteString("Some links to other sources are left out, as there are very many, so these counts are too low.\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
