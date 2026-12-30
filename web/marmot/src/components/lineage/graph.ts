import type { LinkPart } from '#lib/lineage/names.ts';
import type {
	LineageColumnMapping,
	LineageEdgeKind,
	LineageEdgeOrigin,
	LineageGraph,
	LineageGraphEdge,
	LineageGraphNode
} from '@marmotdata/elements/classes/lineage-canvas.js';
import type { Asset } from '#lib/assets/types.ts';
import { discoverPath, mrnShortName, parseMRN } from '#lib/mrn.ts';
import type { LineageEdge, LineageNode, LineageResponse } from '#lib/lineage/types.ts';

const KINDS = new Set<LineageEdgeKind>([
	'CONTAINS',
	'FEEDS',
	'PRODUCES',
	'REFERENCES',
	'AGENT_LOOKUP'
]);

// The canvas treats ids starting with "agents:" as synthetic groups and never offers to delete their edges, which is what grouped neighbours need since their edges stand for several stored edges.
export const GROUP_PREFIX = 'agents:group:';

export function isGroupId(id: string): boolean {
	return id.startsWith(GROUP_PREFIX);
}

/** Stored lineage calls plain data flow DIRECT; the canvas calls it FEEDS. */
export function edgeKind(type: string | undefined): LineageEdgeKind {
	const t = (type ?? '').toUpperCase() as LineageEdgeKind;
	if (KINDS.has(t)) return t;
	return ACTS.has(t) ? 'REFERENCES' : 'FEEDS';
}

// One thing deploys, exposes or runs another, is built or deployed from it, leads to it or is the same, without moving data into it. The canvas has no kind for these, so it draws them as references.
const ACTS = new Set<string>([
	'DEPLOYS',
	'EXPOSES',
	'RUNS',
	'DEPLOYED_AS',
	'BUILT_INTO',
	'LEADS_TO',
	'SAME_AS'
]);

// A workload runs an image and gives it nothing, but a job runs a pipeline, whose tables are then its work.
const WORKLOADS = new Set([
	'container',
	'cronjob',
	'daemonset',
	'deployment',
	'pod',
	'replicaset',
	'statefulset'
]);

function isWorkload(mrn: string): boolean {
	const m = parseMRN(mrn);
	return !!m && (WORKLOADS.has(m.type) || (m.type === 'job' && m.provider === 'kubernetes'));
}

function isContainment(type: string | undefined): boolean {
	return edgeKind(type) === 'CONTAINS';
}

/** Whether a stored edge moves data. CONTAINS (a repository holds a branch) is structure, and a service in front of a workload is not flow either. */
export function isFlowEdge(e: Pick<LineageEdge, 'source' | 'type'>): boolean {
	const type = (e.type ?? '').toUpperCase();
	if (type === 'RUNS') return !isWorkload(e.source);
	return !isContainment(type) && !ACTS.has(type);
}

/** The assets one data-flow edge away from `mrn`. */
export function flowNeighbourIds(
	edges: Pick<LineageEdge, 'source' | 'target' | 'type'>[],
	mrn: string
): Set<string> {
	const ids = new Set<string>();
	for (const e of edges) {
		if (!isFlowEdge(e) || e.source === e.target) continue;
		if (e.source === mrn) ids.add(e.target);
		else if (e.target === mrn) ids.add(e.source);
	}
	return ids;
}

/** The assets a key alone links to `mrn`: those it points to and those that point to it. The canvas draws keys beside the flow, but nothing flows along them. */
export function keyNeighbourIds(
	edges: Pick<LineageEdge, 'source' | 'target' | 'type'>[],
	mrn: string
): { to: Set<string>; from: Set<string> } {
	const isKey = (e: { type?: string }) => (e.type ?? '').toUpperCase() === 'FOREIGN_KEY';
	const flows = flowNeighbourIds(
		edges.filter((e) => !isKey(e)),
		mrn
	);
	const to = new Set<string>();
	const from = new Set<string>();
	for (const e of edges) {
		if (!isKey(e) || e.source === e.target) continue;
		if (e.source === mrn && !flows.has(e.target)) to.add(e.target);
		else if (e.target === mrn && !flows.has(e.source)) from.add(e.source);
	}
	return { to, from };
}

/** The distinct assets one data-flow edge away from `mrn`, as the Lineage tab counts them. */
export function flowNeighbourCount(
	edges: Pick<LineageEdge, 'source' | 'target' | 'type'>[],
	mrn: string
): number {
	return flowNeighbourIds(edges, mrn).size;
}

/** The type a partition is shown as, so that it is told from a table of its own. */
export const PARTITION = 'partition';

/** The assets that are partitions of the table `mrn`. */
export function partitionIds(data: LineageResponse | null, mrn: string): Set<string> {
	if (!data?.nodes.find((n) => n.id === mrn)?.partitions) return new Set();
	const tables = new Set(data.nodes.filter((n) => n.asset?.type === 'Table').map((n) => n.id));
	return new Set(
		data.edges
			.filter((e) => e.source === mrn && isContainment(e.type) && tables.has(e.target))
			.map((e) => e.target)
	);
}

/** The table `mrn` is a partition of. */
export function tableOfPartition(
	data: LineageResponse | null,
	mrn: string
): LineageNode | undefined {
	return data?.nodes.find((n) => partitionIds(data, n.id).has(mrn));
}

/** Which part of a partitioned table links `a` and `b`: one partition, or some of them. Nothing when it is the table or all of them. */
export function partOfLink(
	data: LineageResponse | null,
	a: string,
	b: string
): LinkPart | undefined {
	const edges = (data?.edges ?? []).filter(
		(e) =>
			isFlowEdge(e) && ((e.source === a && e.target === b) || (e.source === b && e.target === a))
	);
	const partition = edges[0]?.partition;
	if (partition && edges.every((e) => e.partition === partition)) return { partition };
	const of = Math.max(
		0,
		...(data?.nodes ?? [])
			.filter((n) => n.id === a || n.id === b)
			.map((n) => Math.max(n.partitions ?? 0, n.lowest_partitions ?? 0))
	);
	const count = Math.max(0, ...edges.map((e) => e.linked_partitions ?? 0));
	return edges.every((e) => e.linked_partitions) && count > 0 && count < of
		? {
				count,
				of,
				mrns: edges.find((e) => e.linked_partitions === count)?.linked_partition_mrns ?? []
			}
		: undefined;
}

/** What `mrn` directly contains, counted by asset type, largest first. */
export function containedByType(
	data: LineageResponse | null,
	mrn: string
): { type: string; count: number }[] {
	const children = new Set(
		(data?.edges ?? [])
			.filter((e) => isContainment(e.type) && e.source === mrn && e.target !== mrn)
			.map((e) => e.target)
	);
	const partitions = partitionIds(data, mrn);
	const counts = new Map<string, number>();
	for (const n of data?.nodes ?? []) {
		if (!children.has(n.id)) continue;
		const type = partitions.has(n.id) ? PARTITION : (n.asset?.type || n.type || '').toLowerCase();
		counts.set(type, (counts.get(type) ?? 0) + 1);
	}
	return [...counts].map(([type, count]) => ({ type, count })).sort((a, b) => b.count - a.count);
}

function edgeOrigin(e: LineageEdge): LineageEdgeOrigin {
	// The canvas has no origin for a link between sources. It hides what was observed when asked to, and these are facts
	if (e.origin === 'linked') return 'declared';
	if (e.origin) return e.origin;
	return edgeKind(e.type) === 'AGENT_LOOKUP' ? 'observed' : 'declared';
}

/** Column-level lineage in the canvas's shape, or nothing when the edge has none. */
function edgeColumns(e: LineageEdge): { columns: LineageColumnMapping[] } | Record<string, never> {
	if (!e.column_lineage?.length) return {};
	return {
		columns: e.column_lineage.map((c) => ({
			from: c.from_columns ?? [],
			to: c.to_column,
			...(c.transform ? { transform: c.transform } : {})
		}))
	};
}

/** The asset's first provider, which picks its logo. */
export function providerOf(asset: Pick<Asset, 'providers'> | null | undefined): string {
	return asset?.providers?.[0] ?? '';
}

/** The Discover route for an asset, from its MRN. */
export function assetHref(asset: Pick<Asset, 'mrn' | 'type'> | null | undefined): string {
	return discoverPath(asset?.mrn) ?? '';
}

/** A parent holding more than this many leaf children of one type draws them as one group node instead. */
export const CONTAINED_GROUP_THRESHOLD = 5;

interface BuildOptions {
	/** Group the current asset's neighbours by provider and type, as an agent can touch dozens of tables. */
	groupNeighbours: boolean;
	/** Fold a parent's leaf children of one type into a group node, as a repository can hold hundreds of branches. Only while structure is drawn: with it hidden the CONTAINS edges are not on the canvas to fold. */
	groupContained: boolean;
	/** Group ids the person has expanded. */
	expanded: ReadonlySet<string>;
	/** Names a group node, e.g. "12 tables". */
	groupName: (count: number, type: string) => string;
	/** Names a group of contained children, e.g. "312 branches". */
	containedGroupName: (count: number, type: string) => string;
	/** A job whose column edges are drawn so their columns can be traced, while the person has it selected. */
	tracedJob?: string;
}

/**
 * One declared relation for each pair of assets, since a second line beside the first would read as another path. The API sends the one that says most of what flows first. Column mappings of the others go on it when it has none.
 */
export function oneRelationPerPair(edges: LineageEdge[]): LineageEdge[] {
	const first = new Map<string, LineageEdge>();
	const columns = new Map<LineageEdge, LineageEdge['column_lineage']>();
	const kept = edges.filter((e) => {
		if (edgeOrigin(e) !== 'declared') return true;
		const pair = `${e.source}\n${e.target}`;
		const shown = first.get(pair);
		if (!shown) first.set(pair, e);
		if (!shown || (shown.type ?? '').toUpperCase() === (e.type ?? '').toUpperCase()) return true;
		if (!columns.has(shown) && !shown.column_lineage?.length && e.column_lineage?.length)
			columns.set(shown, e.column_lineage);
		return false;
	});
	return kept.map((e) => (columns.has(e) ? { ...e, column_lineage: columns.get(e) } : e));
}

/** The stored links that the line `edge` stands for: every declared one between the two assets, or the observed one alone. */
export function linksOfLine(edges: LineageEdge[], edge: LineageEdge): LineageEdge[] {
	if (edgeOrigin(edge) !== 'declared') return [edge];
	return edges.filter(
		(e) => edgeOrigin(e) === 'declared' && e.source === edge.source && e.target === edge.target
	);
}

/** How many runs observed the edges. A declared edge has a count too, which says nothing of that. */
export function observedIn(edges: LineageEdge[]): number {
	return edges
		.filter((e) => edgeOrigin(e) === 'observed')
		.reduce((sum, e) => sum + (e.observation_count ?? 0), 0);
}

export interface ColumnGroup {
	key: string;
	source: string;
	target: string;
	rows: { key: string; to: string; from: string; how: string }[];
}

/** The column mappings by the pair of assets they join, each once however many relations of the pair carry it. */
export function columnsByPair(edges: LineageEdge[]): ColumnGroup[] {
	const groups = new Map<string, ColumnGroup>();
	for (const { source, target, column_lineage } of edges) {
		if (!column_lineage?.length) continue;
		const key = `${source}\n${target}`;
		const group = groups.get(key) ?? { key, source, target, rows: [] };
		groups.set(key, group);
		for (const c of column_lineage) {
			const from = (c.from_columns ?? []).join(', ');
			const row = { to: c.to_column, from, how: c.transform ?? '' };
			const rowKey = JSON.stringify(row);
			if (!group.rows.some((r) => r.key === rowKey)) group.rows.push({ key: rowKey, ...row });
		}
	}
	return [...groups.values()];
}

/**
 * Drops the direct dataset edges OpenLineage adds alongside a job, which carry the job's column mappings, when the job and both of its edges are drawn: the data already visibly flows through the job, and a second line straight across reads as another path. The job's own edges stay drawn while it is selected (`tracedJob`), so its columns can be traced; with the job off the canvas they are always drawn.
 */
function withoutJobShortcuts(
	edges: LineageEdge[],
	nodes: Map<string, LineageGraphNode>,
	tracedJob = ''
): LineageEdge[] {
	const pairs = new Set(edges.map((e) => `${e.source}\n${e.target}`));
	return edges.filter(
		(e) =>
			!e.job_mrn ||
			e.job_mrn === tracedJob ||
			e.source === e.job_mrn ||
			e.target === e.job_mrn ||
			!nodes.has(e.job_mrn) ||
			!pairs.has(`${e.source}\n${e.job_mrn}`) ||
			!pairs.has(`${e.job_mrn}\n${e.target}`)
	);
}

/**
 * Containment is structure, not lineage: a repository CONTAINS every branch, pull request and issue it holds, and drawn one by one they fan out into a hairball. Only leaves are folded, children whose one edge is that CONTAINS, so a child that feeds something or holds children of its own stays on the canvas where its lineage can be followed.
 */
function containedGroups(
	nodes: Map<string, LineageGraphNode>,
	edges: LineageGraphEdge[],
	currentId: string
): Map<string, string[]> {
	const degree = new Map<string, number>();
	for (const e of edges) {
		degree.set(e.source, (degree.get(e.source) ?? 0) + 1);
		degree.set(e.target, (degree.get(e.target) ?? 0) + 1);
	}
	const groups = new Map<string, string[]>();
	for (const e of edges) {
		if (e.kind !== 'CONTAINS' || e.target === currentId || degree.get(e.target) !== 1) continue;
		const child = nodes.get(e.target);
		if (!child || !nodes.has(e.source)) continue;
		const key = `${GROUP_PREFIX}contains:${e.source}::${child.provider}::${child.type}`;
		(groups.get(key) ?? groups.set(key, []).get(key)!).push(e.target);
	}
	for (const [key, members] of groups)
		if (members.length <= CONTAINED_GROUP_THRESHOLD) groups.delete(key);
	return groups;
}

/** Replaces each group's members with one group node, unless the person expanded it, and returns the edges moved onto the groups. */
function collapse(
	nodes: Map<string, LineageGraphNode>,
	edges: LineageGraphEdge[],
	groups: Map<string, string[]>,
	opts: Pick<BuildOptions, 'expanded'>,
	name: (count: number, type: string) => string
): LineageGraphEdge[] {
	const memberOf = new Map<string, string>();
	for (const [key, members] of groups) {
		if (opts.expanded.has(key)) continue;
		const first = nodes.get(members[0])!;
		for (const id of members) {
			memberOf.set(id, key);
			nodes.delete(id);
		}
		nodes.set(key, {
			id: key,
			mrn: '',
			name: name(members.length, first.type),
			type: first.type,
			provider: first.provider
		});
	}
	if (!memberOf.size) return edges;

	// Edges touching a grouped member move onto the group, merged so one line stands for them all.
	const merged = new Map<string, LineageGraphEdge>();
	for (const e of edges) {
		const source = memberOf.get(e.source) ?? e.source;
		const target = memberOf.get(e.target) ?? e.target;
		if (source === target) continue;
		const k = `${source}\u0000${target}`;
		const prev = merged.get(k);
		if (!prev) {
			merged.set(k, { ...e, source, target });
			continue;
		}
		if (prev.origin !== e.origin) prev.origin = 'mixed';
		if (prev.kind !== e.kind) prev.kind = 'FEEDS';
		const obs = (prev.observations ?? 0) + (e.observations ?? 0);
		if (obs) prev.observations = obs;
		if (e.lastSeen && (!prev.lastSeen || e.lastSeen > prev.lastSeen)) prev.lastSeen = e.lastSeen;
		if (prev.job !== e.job) delete prev.job;
		// A merged line stands for several assets, so no single set of columns applies to it.
		delete prev.columns;
	}
	return [...merged.values()];
}

/** Turns the lineage API response into the canvas graph. */
export function buildGraph(
	data: LineageResponse | null,
	current: Asset,
	opts: BuildOptions
): LineageGraph {
	const currentId = current.mrn || current.id;
	const nodes = new Map<string, LineageGraphNode>();
	const partitions = partitionIds(data, currentId);
	for (const n of data?.nodes ?? []) {
		nodes.set(n.id, {
			id: n.id,
			mrn: n.asset?.mrn || n.id,
			name: n.asset?.name || mrnShortName(n.id) || n.id,
			type: partitions.has(n.id) ? PARTITION : (n.asset?.type || n.type || '').toLowerCase(),
			provider: providerOf(n.asset),
			...(n.asset?.is_stub
				? { state: 'stub' as const }
				: n.last_run_status === 'failed'
					? { state: 'failed' as const }
					: {})
		});
	}
	if (!nodes.has(currentId)) {
		nodes.set(currentId, {
			id: currentId,
			mrn: current.mrn || current.id,
			name: current.name,
			type: (current.type || '').toLowerCase(),
			provider: providerOf(current)
		});
	}

	let edges: LineageGraphEdge[] = withoutJobShortcuts(
		oneRelationPerPair(data?.edges ?? []),
		nodes,
		opts.tracedJob
	).map((e) => ({
		source: e.source,
		target: e.target,
		kind: isFlowEdge(e) && ACTS.has((e.type ?? '').toUpperCase()) ? 'FEEDS' : edgeKind(e.type),
		origin: edgeOrigin(e),
		...(e.observation_count ? { observations: e.observation_count } : {}),
		...(e.last_seen_at ? { lastSeen: e.last_seen_at } : {}),
		...(e.job_mrn ? { job: e.job_mrn } : {}),
		...edgeColumns(e)
	}));

	if (opts.groupContained) {
		edges = collapse(
			nodes,
			edges,
			containedGroups(nodes, edges, currentId),
			opts,
			opts.containedGroupName
		);
	}

	if (opts.groupNeighbours) {
		const groups = new Map<string, string[]>();
		const seen = new Set<string>();
		for (const e of edges) {
			if (e.source !== currentId && e.target !== currentId) continue;
			const other = e.source === currentId ? e.target : e.source;
			if (other === currentId || seen.has(other) || isGroupId(other)) continue;
			const n = nodes.get(other);
			if (!n) continue;
			seen.add(other);
			const key = `${GROUP_PREFIX}${e.target === currentId ? 'up' : 'down'}:${n.provider}::${n.type}`;
			(groups.get(key) ?? groups.set(key, []).get(key)!).push(other);
		}
		for (const [key, members] of groups) if (members.length < 2) groups.delete(key);
		edges = collapse(nodes, edges, groups, opts, opts.groupName);
	}

	return { currentId, nodes: [...nodes.values()], edges };
}
