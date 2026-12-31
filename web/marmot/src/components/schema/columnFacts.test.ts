import test from 'node:test';
import assert from 'node:assert/strict';
import type { Asset } from '#lib/assets/types.ts';
import type { KnowledgeAboutItem } from '#lib/knowledge/api.ts';
import { formatDate } from '#lib/utils/format.ts';
import {
	howPointed,
	hasPersonalColumns,
	inRow,
	isPlaced,
	isShown,
	knownColumns,
	pointedBesideKey,
	runsOf,
	plainPath,
	referenced,
	shareOf,
	sameIn,
	sameText,
	spanShort,
	spanText,
	valueText,
	withKey,
	withPersonal
} from './columnFacts.ts';
import { parseSchema, pathOfRow } from './schemaColumns.ts';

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

test('what points to a table stands on the columns it points to, and in the row of any but its key', () => {
	const tables = [{ table: 'shop.lines', mrn: 'm', columns: ['bin', 'wh'], declared_in: 'dbt' }];
	const known = knownColumns(
		{ pointed_from: [{ columns: ['CODE', 'warehouse'], tables }, { tables }] },
		[],
		['code', 'warehouse', 'plain']
	);
	assert.deepEqual([...known.keys()], ['code', 'warehouse'], 'one without columns has no place');
	assert.equal(known.get('code')?.pointedFrom[0].tables[0].table, 'shop.lines');
	assert.equal(inRow(known.get('code')!), true, 'nobody would look for it there');
	const key = knownColumns(
		{
			table_facts: { key: ['warehouse', 'code'] },
			pointed_from: [{ columns: ['code', 'warehouse'], tables }]
		},
		[],
		['code', 'warehouse']
	);
	assert.deepEqual(pointedBesideKey(key.get('code')!), [], 'a key is what others point to');
});

test('how tables are known to point somewhere is said once for all it holds of', () => {
	const table = (name: string, how: object) => ({ table: name, mrn: name, ...how });
	const runs = runsOf(
		[
			table('a', { declared_in: 'PostgreSQL' }),
			table('b', { declared_in: 'PostgreSQL' }),
			table('c', { tested_by: 'dbt', tested: '2026-12-03' })
		],
		'PostgreSQL'
	);
	assert.deepEqual(
		runs.map((r) => r.tables.map((t) => t.table)),
		[['a', 'b'], ['c']]
	);
	assert.match(runs[0].how, /PostgreSQL/);
});

test('a table that somebody said points here says so, and what speaks against it', () => {
	const said = {
		table: 'shop.orders',
		mrn: 'mrn://asset/table/postgresql/shop.orders',
		columns: ['shop_id'],
		counted_at: '2026-12-02T09:00:00Z',
		confirmed: { by: 'Ada', at: '2026-12-01T09:00:00Z' }
	};
	// How a day is written differs by locale, and some put a comma in it.
	const day = formatDate(said.confirmed.at);
	assert.equal(howPointed(said, 'PostgreSQL'), `confirmed by Ada, ${day}`);
	assert.equal(
		howPointed({ ...said, against: true }, 'PostgreSQL'),
		`confirmed by Ada, ${day}, but what was found since doesn't fit`
	);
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

test('the server can tell of every field but those of protobuf and a schema as a whole', () => {
	const told = (schema: unknown) => {
		const { columns, source } = parseSchema(
			typeof schema === 'string' ? schema : JSON.stringify(schema)
		);
		const out: Record<string, boolean> = {};
		const walk = (cols: SchemaColumn[], above: string) => {
			for (const c of cols) {
				const row = above ? `${above}.${c.name}` : c.name;
				const path = pathOfRow(columns, row);
				out[path] = isPlaced(source, path);
				walk(c.fields ?? [], row);
			}
		};
		walk(columns, '');
		return out;
	};
	const person = { type: 'object', properties: { email: { type: 'string' } } };
	assert.deepEqual(
		told({
			type: 'object',
			properties: { contact: person, owner: { $ref: '#/$defs/person' } },
			$defs: { person }
		}),
		{ contact: true, 'contact.email': true, owner: true, 'owner.email': true }
	);
	assert.deepEqual(
		told({ type: 'record', name: 'Order', fields: [{ name: 'email', type: 'string' }] }),
		{ $: false, email: true }
	);
	const protobuf = told('syntax = "proto3"; message Order { string email = 1; }');
	assert.ok(Object.keys(protobuf).length > 0);
	assert.ok(!Object.values(protobuf).includes(true));
});

test('a field is shown as personal data by its path, whatever its row is called', () => {
	const { columns } = parseSchema(
		JSON.stringify([
			{ name: 'contact.email', type: 'keyword' },
			{ name: 'site.email', type: 'keyword' }
		])
	);
	const shown = withPersonal(columns, new Map([['site.email', 'name']]));
	assert.deepEqual(
		shown.map((c) => !!c.pii),
		[false, true]
	);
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

test('a column is shown where any schema of the page holds it', () => {
	const schemas = {
		columns:
			'[{"column_name":"family","data_type":"text"},{"column_name":"pr\\u00e9nom","data_type":"text"}]',
		other:
			'{"type":"object","properties":{"login":{"type":"string"},"owner":{"type":"object","properties":{"email":{"type":"string"}}}}}',
		avro: '{"type":"record","name":"User","fields":[{"name":"prefs","type":["null",{"type":"record","name":"P","fields":[{"name":"nickname","type":"string"}]}]}]}',
		index: '[{"name":"site.phone","type":"keyword"}]',
		proto: 'message A {}'
	};
	assert.ok(isShown(schemas, 'family'));
	assert.ok(isShown(schemas, 'prénom'));
	assert.ok(isShown(schemas, 'login'));
	assert.ok(isShown(schemas, 'owner.email'));
	assert.ok(isShown(schemas, 'prefs.nickname'));
	assert.ok(isShown(schemas, 'site.phone'));
	for (const path of ['first_name', 'email', 'nickname', 'phone', 'prefs.name'])
		assert.equal(isShown(schemas, path), false, path);
	assert.equal(isShown(undefined, 'family'), false);
});

test('a nested column that is left out is found under the name the server has for it', () => {
	const avro =
		'{"type":"record","name":"User","fields":[{"name":"prefs","type":{"type":"record","name":"P","fields":[{"name":"theme","type":"string"}]}}]}';
	const index = '[{"name":"site.theme","type":"keyword"}]';
	assert.equal(pathOfRow(parseSchema(avro).columns, 'User.prefs.theme'), 'prefs.theme');
	assert.equal(pathOfRow(parseSchema(index).columns, 'theme'), 'site.theme');
	const all = withPersonal(parseSchema(avro).columns, new Map(), true);
	assert.equal(
		all[0].fields?.[0].fields?.[0].pii,
		true,
		'a table that is held whole has every row held'
	);
});

test('an asset has personal data when a column is held or marked, and not for another marker', () => {
	const mark = {
		schema: 'columns',
		path: 'kind',
		certified: true,
		glossary_terms: [],
		updated_at: ''
	};
	assert.equal(hasPersonalColumns({}), false);
	assert.equal(hasPersonalColumns({ field_annotations: [{ ...mark, pii: false }] }), false);
	assert.equal(hasPersonalColumns({ field_annotations: [{ ...mark, pii: true }] }), true);
	assert.equal(hasPersonalColumns({ personal_columns: [{ path: 'email', by: 'name' }] }), true);
	assert.equal(hasPersonalColumns({ held_by: { by: 'tag', what: 'pii' } }), true);
});

test('says what a column that names a period runs from and to', () => {
	const of = (first?: string, last?: string) => spanText({ first, last });
	assert.equal(of('2010', '2020'), '2010 to 2020');
	assert.equal(of('2020', '2020'), '2020 only');
	assert.equal(of('2010-01', '2020-12'), '2010-01 to 2020-12');
	assert.match(of('2010-01-05', '2020-12-30'), /2010 to .*2020$/);
	assert.equal(of(), '');
	const known = knownColumns(
		{ column_facts: [{ ...count, first: '2010', last: '2020' }] },
		[],
		['status']
	);
	assert.equal(inRow(known.get('status')!), true);
});

test('says a span in a list by its years, or by the months of one', () => {
	const of = (first?: string, last?: string) => spanShort({ first, last });
	assert.equal(of('2010', '2022'), '2010 to 2022');
	assert.equal(of('2015-01-01', '2026-12-28'), '2015 to 2026');
	assert.equal(of('201511', '202602'), '2015 to 2026');
	assert.equal(of('2026-01-05', '2026-08-30'), 'Jan to Aug 2026');
	assert.equal(of('202601', '202608'), 'Jan to Aug 2026');
	assert.equal(of('2026-08-01', '2026-08-30'), 'Aug 2026');
	assert.equal(of('2026-Q1', '2026-Q3'), 'Q1 to Q3 2026');
	assert.equal(of('2026', '2026'), '2026');
	assert.equal(of('2015/2016', '2022/2023'), '2015 to 2023');
	assert.equal(of('2008-09', '2019-20'), '2008 to 2020');
	assert.equal(of('2019/2020', '2019/2020'), '2019/2020 only');
	assert.equal(of('2009-10', '2011-12'), '2009-10 to 2011-12');
	assert.equal(of(undefined, '2026'), '');
});

test('says which rows add up to the same as others, and in how many periods at least', () => {
	const r = {
		id: 'r',
		value: { value: 'total' },
		same: [
			{ column: 'qty', periods: 13, of: 13 },
			{ column: 'cost', periods: 12, of: 13 }
		],
		grain: 'year',
		checked_at: count.checked_at,
		source: 'shop'
	};
	assert.equal(
		sameText(r),
		'Rows with total add up to the same qty and cost as all others together'
	);
	assert.equal(sameIn(r), 'in 12 of 13 years');
	assert.equal(
		sameText({ ...r, with: { value: 'sum' } }),
		'Rows with total and rows with sum add up to the same qty and cost'
	);
	assert.equal(
		sameIn({ ...r, grain: 'month', latest: true }),
		'in 12 of its last 13 whole months, the only ones read'
	);
	const known = knownColumns({ column_facts: [{ ...count, repeats: [r] }] }, [], ['status']);
	assert.equal(inRow(known.get('status')!), true);
});
