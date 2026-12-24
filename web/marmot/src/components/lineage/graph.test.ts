import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Asset } from '../../lib/assets/types.ts';
import type { LineageResponse } from '../../lib/lineage/types.ts';
import { buildGraph, containedByType, flowNeighbourIds, tableOfPartition } from './graph.ts';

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
