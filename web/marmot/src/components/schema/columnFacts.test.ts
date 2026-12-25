import test from 'node:test';
import assert from 'node:assert/strict';
import type { Asset } from '#lib/assets/types.ts';
import type { KnowledgeAboutItem } from '#lib/knowledge/api.ts';
import {
	inRow,
	isPlaced,
	knownColumns,
	plainPath,
	referenced,
	shareOf,
	valueText,
	withKey,
	withPersonal
} from './columnFacts.ts';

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

test('a column that Marmot treats as personal shows as such, nested or in a list, and the others stay as they were', () => {
	const columns = [
		{ name: 'id', type: 'integer' },
		{ name: 'Email', type: 'text' },
		{
			name: 'orders[]',
			type: 'record',
			fields: [
				{ name: 'phone', type: 'text' },
				{ name: 'total', type: 'numeric', pii: true }
			]
		}
	];
	const shown = withPersonal(
		columns,
		new Map([plainPath('email'), plainPath('orders.phone')].map((p) => [p, 'name']))
	);
	assert.deepEqual(
		shown.map((c) => !!c.pii),
		[false, true, false]
	);
	assert.deepEqual(
		shown[2].fields?.map((c) => !!c.pii),
		[true, true]
	);
	assert.equal('pii' in columns[1], false);
	assert.equal(withPersonal(columns, new Map()), columns);
});

test('a field is placed only where the server reads it under the same name', () => {
	assert.ok(isPlaced([{ column_name: 'Email' }, { name: 'a.b' }], 'email'));
	assert.ok(isPlaced([{ column_name: 'Email' }, { name: 'a.b' }], 'a.b'));
	const nested = {
		properties: {
			contact: { properties: { email: { type: 'string' } } },
			orders: { type: 'array', items: { properties: { total: {} } } },
			owner: { $ref: '#/$defs/person' }
		},
		$defs: { person: { properties: { email: {} } } }
	};
	assert.ok(isPlaced(nested, 'contact.email'));
	assert.ok(isPlaced(nested, 'orders[].total'));
	assert.equal(isPlaced(nested, 'email'), false);
	assert.equal(isPlaced(nested, 'owner.email'), false);
	const avro = { type: 'record', name: 'Order', fields: [{ name: 'email', type: 'string' }] };
	assert.ok(isPlaced(avro, 'email'));
	assert.equal(isPlaced(avro, 'Order.email'), false);
	// Protobuf is no JSON, so it has no document
	assert.equal(isPlaced(undefined, 'email'), false);
});

test('a tested key stands on its columns, and once where it is the key the source writes down', () => {
	const tested = (id: string, ...columns: string[]) => ({
		id,
		columns,
		source: 'dbt',
		tested: '2026-12-03'
	});
	const known = knownColumns(
		{
			table_facts: { key: ['ID'] },
			tested_keys: [tested('a', 'id'), tested('b', 'order_no', 'line_no')]
		},
		[],
		['id', 'order_no', 'line_no', 'plain']
	);
	assert.equal(known.get('id')?.keyTest?.id, 'a');
	assert.equal(known.get('id')?.tested.length, 0);
	assert.equal(known.get('line_no')?.tested[0].id, 'b');
	assert.equal(inRow(known.get('order_no')!), true);
	assert.equal(known.has('plain'), false);
});
