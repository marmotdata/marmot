import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Asset } from '../../lib/assets/types.ts';
import type { LineageResponse } from '../../lib/lineage/types.ts';
import {
	buildGraph,
	columnsByPair,
	containedByType,
	flowNeighbourIds,
	linksOfLine,
	observedIn,
	partOfLink,
	tableOfPartition
} from './graph.ts';

const node = (id: string, depth: number, partitions?: number, type = 'Table') => ({
	id,
	type,
	depth,
	partitions,
	asset: { id, mrn: id, name: id, type, providers: ['PostgreSQL'] } as Asset
});
const edge = (source: string, target: string, type: string) => ({
	id: `${source}-${target}`,
	source,
	target,
	type
});
const months = ['p1', 'p2', 'p3', 'p4', 'p5', 'p6'];
const payment: LineageResponse = {
	nodes: [node('payment', 0, 6), node('customer', 1), ...months.map((p) => node(p, 1))],
	edges: [
		edge('payment', 'customer', 'FOREIGN_KEY'),
		...months.map((p) => edge('payment', p, 'CONTAINS'))
	]
};

test('the partitions of a table are counted as what it contains and are no neighbours', () => {
	assert.deepEqual(containedByType(payment, 'payment'), [{ type: 'partition', count: 6 }]);
	assert.deepEqual([...flowNeighbourIds(payment.edges, 'payment')], ['customer']);
});

test('with structure drawn a table shows its partitions as one group, named as partitions', () => {
	const graph = buildGraph(payment, payment.nodes[0].asset, {
		groupNeighbours: false,
		groupContained: true,
		expanded: new Set(),
		groupName: (count, type) => `${count} ${type}s`,
		containedGroupName: (count, type) => `${count} ${type}s`
	});
	assert.deepEqual(graph.nodes.map((n) => n.name).sort(), ['6 partitions', 'customer', 'payment']);
});

test('a partition names its table, and a table inside a database is no partition', () => {
	const january: LineageResponse = {
		nodes: [node('p1', 0), node('payment', -1, 6), node('shop', -1, undefined, 'Database')],
		edges: [edge('payment', 'p1', 'CONTAINS'), edge('shop', 'p1', 'CONTAINS')]
	};
	assert.equal(tableOfPartition(january, 'p1')?.id, 'payment');
	const shop: LineageResponse = {
		nodes: [node('shop', 0, undefined, 'Database'), node('customer', 1)],
		edges: [edge('shop', 'customer', 'CONTAINS')]
	};
	assert.equal(tableOfPartition(shop, 'customer'), undefined);
	assert.deepEqual(containedByType(shop, 'shop'), [{ type: 'table', count: 1 }]);
});

test('a link of one partition or of some says so', () => {
	const data = (more: object): LineageResponse => ({
		nodes: [node('january', 0, undefined, 'View'), node('payment', -1, 6)],
		edges: [{ ...edge('payment', 'january', 'VIEW_OF'), ...more }]
	});
	const part = (more: object) => partOfLink(data(more), 'january', 'payment');
	assert.deepEqual(part({ partition: 'p1', linked_partitions: 1 }), { partition: 'p1' });
	assert.deepEqual(part({ linked_partitions: 2, linked_partition_mrns: ['p1', 'p2'] }), {
		count: 2,
		of: 6,
		mrns: ['p1', 'p2']
	});
	assert.equal(part({ linked_partitions: 6 }), undefined);
	assert.equal(part({}), undefined);
	const jobs = data({ partition: 'p1', linked_partitions: 2, job_mrn: 'a' });
	jobs.edges.push({ ...jobs.edges[0], partition: 'p2', job_mrn: 'b' });
	assert.deepEqual(partOfLink(jobs, 'january', 'payment'), { count: 2, of: 6, mrns: [] });
});

test('one declared line is drawn for two relations between the same assets, the first', () => {
	const said = (type: string, more: object = {}) => ({
		...edge('payment', 'report', type),
		...more
	});
	const columns = [{ from_columns: ['id'], to_column: 'id' }];
	const draw = (edges: LineageResponse['edges']) =>
		buildGraph({ nodes: [node('payment', 0), node('report', 1)], edges }, payment.nodes[0].asset, {
			groupNeighbours: false,
			groupContained: true,
			expanded: new Set(),
			groupName: String,
			containedGroupName: String
		}).edges;
	assert.deepEqual(
		draw([said('FEEDS'), said('REFERENCES'), said('CONTAINS')]),
		draw([said('FEEDS')])
	);
	assert.deepEqual(
		draw([said('FEEDS'), said('DIRECT', { column_lineage: columns })]),
		draw([said('FEEDS', { column_lineage: columns })])
	);
	// What was seen and what several jobs say stay lines of their own
	const seen = [said('FEEDS'), said('AGENT_LOOKUP', { origin: 'observed' })];
	assert.equal(draw(seen).length, 2);
	assert.equal(draw([said('FEEDS', { job_mrn: 'a' }), said('FEEDS', { job_mrn: 'b' })]).length, 2);
});

test('two relations of one pair that both carry columns make one group with each mapping once', () => {
	const id = { from_columns: ['id'], to_column: 'id' };
	const total = { from_columns: ['price', 'tax'], to_column: 'total', transform: 'SUM' };
	const groups = columnsByPair([
		{ ...edge('a', 'b', 'FEEDS'), column_lineage: [id, total] },
		{ ...edge('a', 'b', 'FOREIGN_KEY'), column_lineage: [id, { ...id, from_columns: ['key'] }] },
		{ ...edge('b', 'a', 'FEEDS'), column_lineage: [id] },
		edge('a', 'c', 'FEEDS')
	]);
	assert.deepEqual(
		groups.map((g) => [g.source, g.target, g.rows.map((r) => `${r.from} > ${r.to} ${r.how}`)]),
		[
			['a', 'b', ['id > id ', 'price, tax > total SUM', 'key > id ']],
			['b', 'a', ['id > id ']]
		]
	);
	for (const keys of [groups.map((g) => g.key), ...groups.map((g) => g.rows.map((r) => r.key))])
		assert.equal(new Set(keys).size, keys.length);
});

test('only what was observed counts as observed in runs', () => {
	const declared = { ...edge('a', 'b', 'FEEDS'), observation_count: 1 };
	const seen = { ...declared, origin: 'observed' as const, observation_count: 4 };
	assert.equal(observedIn([declared, { ...declared, type: 'REFERENCES' }]), 0);
	assert.equal(observedIn([declared, seen]), 4);
});

test('deleting a line takes every declared relation it stands for and nothing else', () => {
	const feeds = edge('a', 'b', 'FEEDS');
	const key = { ...edge('a', 'b', 'FOREIGN_KEY'), id: 'key' };
	const seen = { ...feeds, id: 'seen', origin: 'observed' as const };
	const all = [feeds, key, seen, edge('b', 'a', 'FEEDS'), edge('a', 'c', 'FEEDS')];
	assert.deepEqual(linksOfLine(all, feeds), [feeds, key]);
	assert.deepEqual(linksOfLine(all, seen), [seen]);
});

test('a job feeds the pipeline it runs, and a workload nothing', () => {
	const weekly = 'mrn://asset/job/databricks/weekly';
	const api = 'mrn://asset/deployment/kubernetes/prod.default.api';
	assert.deepEqual([...flowNeighbourIds([edge(weekly, 'ingest', 'RUNS')], weekly)], ['ingest']);
	assert.equal(flowNeighbourIds([edge(api, 'image', 'RUNS')], api).size, 0);
	assert.equal(
		flowNeighbourIds([edge('mrn://asset/job/kubernetes/n', 'image', 'RUNS')], 'image').size,
		0
	);
});

test('a service, a workload and what deploys it have no data flow and are not contents', () => {
	const api: LineageResponse = {
		nodes: [
			node('api', 0, undefined, 'Deployment'),
			node('svc', -1, undefined, 'Service'),
			node('flux', -1, undefined, 'Kustomization')
		],
		edges: [edge('svc', 'api', 'EXPOSES'), edge('flux', 'api', 'DEPLOYS')]
	};
	assert.equal(flowNeighbourIds(api.edges, 'api').size, 0);
	assert.deepEqual(containedByType(api, 'svc'), []);
	assert.deepEqual(containedByType(api, 'flux'), []);
	const graph = buildGraph(api, api.nodes[0].asset, {
		groupNeighbours: false,
		groupContained: false,
		expanded: new Set(),
		groupName: () => '',
		containedGroupName: () => ''
	});
	assert.deepEqual(
		graph.edges.map((e) => e.kind),
		['REFERENCES', 'REFERENCES']
	);
});

test('what serves an asset in another source flows to it, and what it is deployed from does not', () => {
	const linked = { origin: 'linked' as const };
	const edges = [
		{ ...edge('loki', 'source', 'SERVES'), ...linked },
		{ ...edge('repo', 'source', 'DEPLOYED_AS'), ...linked },
		{ ...edge('source', 'copy', 'SAME_AS'), ...linked }
	];
	assert.deepEqual([...flowNeighbourIds(edges, 'source')], ['loki']);
});
