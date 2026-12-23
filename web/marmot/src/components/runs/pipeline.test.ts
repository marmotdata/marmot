import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { test } from 'node:test';
import type { ConfigField } from './pipeline.ts';

registerHooks({
	resolve(specifier, context, next) {
		if (specifier.startsWith('$app/') || specifier.endsWith('/lib/api.ts'))
			return {
				url: 'data:text/javascript,export const resolve=(p)=>p;export const goto=()=>{};export const browser=false;export const fetchApi=()=>{};',
				shortCircuit: true
			};
		try {
			return next(specifier, context);
		} catch (err) {
			if (/^[.#]/.test(specifier) && !specifier.endsWith('.ts'))
				return next(`${specifier}.ts`, context);
			throw err;
		}
	}
});

const { CLOUD_SIGN_IN, FOLDED_GROUPS, fieldNamedIn, groupFields } = await import('./pipeline.ts');

const field = (name: string, type = 'string', group?: string) =>
	({
		name,
		type,
		group,
		label: name,
		description: '',
		required: false,
		sensitive: false
	}) as ConfigField;
const names = (fields: ConfigField[]) => fields.map((f) => f.name);

test('a database’s cloud sign-in is folded away from the connection fields', () => {
	const { essentials, groups } = groupFields([
		field('host'),
		field('password', 'password'),
		field('aws', 'object'),
		field('gcp', 'object'),
		field('include_columns', 'bool', 'Discovery'),
		field('ssl_mode', 'string', 'Authentication')
	]);
	assert.deepEqual(names(essentials), ['host', 'password']);
	assert.deepEqual(
		groups.map((g) => g.name),
		['Authentication', CLOUD_SIGN_IN, 'Discovery']
	);
	assert.deepEqual(names(groups[1].fields), ['aws', 'gcp']);
	assert.ok(FOLDED_GROUPS.has(CLOUD_SIGN_IN));
});

test('a cloud’s settings stay where they are when they are the only way in, or the plugin places them', () => {
	assert.deepEqual(names(groupFields([field('host'), field('aws', 'object')]).essentials), [
		'host',
		'aws'
	]);
	const placed = groupFields([field('password', 'password'), field('aws', 'object', 'Advanced')]);
	assert.deepEqual(
		placed.groups.map((g) => g.name),
		['Advanced']
	);
});

test('a warning leads to the setting it names, and to none when it names none', () => {
	const spec = [
		{ ...field('database'), label: 'Database' },
		{ ...field('query_database'), label: 'Query Database' },
		{ ...field('host'), label: 'Host' }
	];
	const warning =
		'Tables were found in several databases: billing, shop. Queries run in postgres unless you set Query Database.';
	assert.equal(fieldNamedIn(warning, spec)?.name, 'query_database');
	assert.equal(fieldNamedIn('Hosts answer slowly.', spec), undefined);
	assert.equal(fieldNamedIn('Found in one database.', spec), undefined);
	assert.equal(
		fieldNamedIn(warning, [{ ...field('query_database'), label: 'Query database' }])?.name,
		'query_database'
	);
	assert.equal(fieldNamedIn(warning, undefined), undefined);
});
