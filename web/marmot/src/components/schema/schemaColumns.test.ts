import test from 'node:test';
import assert from 'node:assert/strict';
import { applyAnnotations, fieldPath, parseSchema, type FieldColumn } from './schemaColumns.ts';

const prefs = { type: 'object', properties: { theme: { type: 'string' } } };
const json = (properties: object, rest: object = {}) => ({ type: 'object', properties, ...rest });
const record = (name: string, ...fields: object[]) => ({ type: 'record', name, fields });
const inner = record('P', { name: 'theme', type: 'string' });

/** Each row as the outline names it, with the path its markers are kept under when that is another. */
function rows(schema: unknown): string[] {
	const out: string[] = [];
	const walk = (columns: FieldColumn[], above: string) => {
		for (const c of columns) {
			const shown = above ? `${above}.${c.name}` : c.name;
			const path = fieldPath(c, shown);
			out.push(path === shown ? shown : `${shown} = ${path}`);
			walk(c.fields ?? [], shown);
		}
	};
	walk(parseSchema(typeof schema === 'string' ? schema : JSON.stringify(schema)).columns, '');
	return out;
}

const kinds: [string, unknown, string[]][] = [
	[
		'a flat list with dots in its names',
		[
			{ name: 'prefs.theme', type: 'keyword' },
			{ name: 'site.theme', type: 'keyword' }
		],
		['prefs.theme', 'site.theme']
	],
	['a list of database columns', [{ column_name: 'n.a', data_type: 'Array(String)' }], ['n.a']],
	['nested properties', json({ prefs }), ['prefs', 'prefs.theme']],
	['a list of objects', json({ prefs: { type: 'array', items: prefs } }), ['prefs', 'prefs.theme']],
	[
		'a list of what a reference leads to',
		json(
			{ prefs: { type: 'array', items: { $ref: '#/definitions/P' } } },
			{ definitions: { P: prefs } }
		),
		['prefs', 'prefs.prefs[] = prefs', 'prefs.prefs[].theme = prefs.theme']
	],
	[
		'one of several options',
		json({ prefs: { anyOf: [{ ...prefs, title: 'v1.2' }, { type: 'null' }] } }),
		['prefs', 'prefs.v1.2 = prefs', 'prefs.v1.2.theme = prefs.theme', 'prefs.Option 2 = prefs']
	],
	[
		'a whole made of parts',
		{ allOf: [json({ id: { type: 'string' } }), json({ prefs: { allOf: [prefs] } })] },
		['id', 'prefs.theme']
	],
	[
		'a property with a dot in its name',
		json({ 'prefs.theme': { type: 'string' } }),
		['prefs.theme']
	],
	['a property called root', json({ root: prefs }), ['root', 'root.theme']],
	[
		'an Avro record',
		record(
			'com.example.User',
			{ name: 'user', type: inner },
			{ name: 'prefs', type: ['null', inner] }
		),
		[
			'User = $',
			'User.user = user',
			'User.user.theme = user.theme',
			'User.prefs = prefs',
			'User.prefs.theme = prefs.theme'
		]
	],
	[
		'Protobuf',
		'syntax = "proto3";\nmessage User {\n  string theme = 1;\n}\n',
		['User', 'User.theme']
	],
	['the type of one column', { type: 'DATE' }, ['root = $']]
];

for (const [name, schema, want] of kinds) {
	test(`markers on ${name} are kept under the field's own path`, () => {
		assert.deepEqual(rows(schema), want);
	});
}

test('a marker is shown on every row of its field and on no other', () => {
	const { columns } = parseSchema(
		JSON.stringify(
			record('User', { name: 'prefs', type: inner }, { name: 'theme', type: 'string' })
		)
	);
	const mark = (path: string) =>
		applyAnnotations(columns, [
			{ schema: 'value', path, pii: true, certified: false, glossary_terms: [], updated_at: '' }
		]);
	const [marked] = mark('prefs.theme');
	assert.equal(marked.fields?.[0].fields?.[0].pii, true);
	assert.equal(marked.fields?.[1].pii, undefined);
	assert.equal(mark('$')[0].pii, true);
});
