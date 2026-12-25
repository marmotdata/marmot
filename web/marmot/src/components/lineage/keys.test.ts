import test from 'node:test';
import assert from 'node:assert/strict';
import { keyNeighbourIds } from './graph.ts';

const edge = (source: string, target: string, type: string) => ({ source, target, type });

test('tells the tables linked by a key alone from those that data flows between', () => {
	const { to, from } = keyNeighbourIds(
		[
			edge('orders', 'customers', 'FOREIGN_KEY'),
			edge('lines', 'orders', 'FOREIGN_KEY'),
			edge('orders', 'report', 'FEEDS'),
			edge('orders', 'stock', 'FOREIGN_KEY'),
			edge('stock', 'orders', 'FEEDS'),
			edge('orders', 'orders', 'FOREIGN_KEY'),
			edge('lines', 'customers', 'FOREIGN_KEY')
		],
		'orders'
	);
	assert.deepEqual([...to], ['customers'], 'stock feeds it too');
	assert.deepEqual([...from], ['lines']);
});
