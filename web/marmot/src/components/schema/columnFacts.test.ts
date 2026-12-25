import test from 'node:test';
import assert from 'node:assert/strict';
import type { Asset } from '#lib/assets/types.ts';
import type { KnowledgeAboutItem } from '#lib/knowledge/api.ts';
import { inRow, knownColumns, referenced, shareOf, valueText, withKey } from './columnFacts.ts';

const count = {
	id: 'a',
	column: 'status',
	rows: 100,
	empty: 0,
	checked_at: '2026-12-24T10:00:00Z',
	source: 'shop'
};

test('sorts what is known by column whatever the case of its name', () => {
	const known = knownColumns(
		{
			table_facts: {
				key: ['ORDER_ID', 'LINE_NO'],
				references: [{ columns: ['order_id'], to: 'shop.orders', to_columns: ['id'] }],
				turned_off: [{ id: 'x', columns: ['note'], by: 'Ana', at: '2026-12-03T00:00:00Z' }]
			},
			column_facts: [{ ...count, values: [{ value: 'paid', rows: 90 }] }]
		},
		[{ field: 'status', name: 'Lost means refunded' } as KnowledgeAboutItem],
		['order_id', 'line_no', 'status', 'note', 'plain']
	);
	assert.deepEqual([...known.keys()].sort(), ['line_no', 'note', 'order_id', 'status']);
	assert.equal(known.get('order_id')?.references.length, 1);
	assert.deepEqual(known.get('line_no')?.key, ['ORDER_ID', 'LINE_NO']);
	assert.equal(known.get('status')?.words.length, 1);
	assert.equal(inRow(known.get('note')!), false, 'a line turned off stands in the panel alone');
});

test('names that differ in case alone stay apart', () => {
	const known = knownColumns(
		{ column_facts: [{ ...count, column: 'Status', values: [{ value: 'a', rows: 90 }] }] },
		[],
		['status', 'Status']
	);
	assert.deepEqual([...known.keys()], ['Status']);
});

test('a count with nothing to say says nothing', () => {
	assert.equal(knownColumns({ column_facts: [count] }, [], ['status']).size, 0);
	const empties = knownColumns({ column_facts: [{ ...count, empty: 7 }] }, [], ['status']);
	assert.equal(inRow(empties.get('status')!), false);
});

test('finds the table a key leads to by its name and schema', () => {
	const at = (name: string, schema?: string) =>
		({ name, metadata: { schema } }) as unknown as Asset;
	const tables = [at('orders', 'shop'), at('orders', 'old'), at('stock')];
	assert.equal(referenced('shop.orders', tables), tables[0]);
	assert.equal(referenced('stock', tables), tables[2]);
	assert.equal(referenced('orders', tables), undefined, 'two go by it');
	assert.equal(referenced('shop.gone', tables), undefined);
});

test('writes shares and values', () => {
	assert.equal(shareOf(1, 1000), '<1%');
	assert.equal(shareOf(999, 1000), '>99%');
	assert.equal(shareOf(50, 100), '50%');
	assert.equal(shareOf(100, 100), '100%');
	assert.equal(valueText(' '), '" "');
});

test('marks the columns of the key', () => {
	const marked = withKey(
		[
			{ name: 'id', type: 'int' },
			{ name: 'note', type: 'text' }
		],
		['ID']
	);
	assert.deepEqual(
		marked.map((c) => !!c.primaryKey),
		[true, false]
	);
});
