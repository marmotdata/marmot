import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { test } from 'node:test';
import type { ConfigField, ConfigObject } from './pipeline.ts';

registerHooks({
	resolve(specifier, context, next) {
		if (specifier.startsWith('#lib/paraglide/') || specifier === '#lib/api.ts')
			return {
				url: 'data:text/javascript,export const m={};export const getLocale=()=>"en";export const fetchApi=0;',
				shortCircuit: true
			};
		return next(specifier, context);
	}
});

const { initializeConfigDefaults } = await import('./pipeline.ts');

// What a new pipeline's form writes for every plugin in the repository. A plugin's settings are read from the struct tags its spec is made of, since building every plugin takes too long here.
const root = new URL('../../../../../plugins/', import.meta.url);

interface Setting {
	field: ConfigField;
	/** What the plugin does while the setting is absent. */
	value: unknown;
	at: string;
}

function goFiles(dir: URL): URL[] {
	return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
		if (e.isDirectory())
			return e.name === 'node_modules' ? [] : goFiles(new URL(`${e.name}/`, dir));
		return e.name.endsWith('.go') && !e.name.endsWith('_test.go') ? [new URL(e.name, dir)] : [];
	});
}

const TAGGED = /^\s*\w+\s+(\S+)\s+`json:"(\w+)[^`]*?\sdefault:"((?:\\.|[^"\\])*)"[^`]*`/gm;

// As the SDK's parseDefault does it, so a list arrives in the form as JSON text
function settingsOf(plugin: string): Setting[] {
	return goFiles(new URL(`${plugin}/`, root)).flatMap((file) =>
		[...readFileSync(file, 'utf8').matchAll(TAGGED)].map(([, goType, name, tag]) => {
			const text = JSON.parse(`"${tag}"`) as string;
			const type = goType.replace(/^\*/, '');
			const list = type.startsWith('[]');
			const plain = type === 'bool' || /^u?int\d*$/.test(type) ? JSON.parse(text) : text;
			return {
				at: `${plugin}: ${name}`,
				value: list ? JSON.parse(text) : plain,
				field: {
					name,
					type: list ? 'multiselect' : type === 'bool' ? 'bool' : 'string',
					default: list ? text : plain
				} as ConfigField
			};
		})
	);
}

const plugins = readdirSync(root, { withFileTypes: true })
	.filter((e) => e.isDirectory())
	.map((e) => e.name);
const settings = new Map(plugins.map((p) => [p, settingsOf(p)]));

test('the form for a new pipeline writes every default as the plugin applies it', () => {
	let lists = 0;
	for (const { at, field, value } of [...settings.values()].flat()) {
		if (field.type === 'multiselect' && (value as unknown[]).length) lists++;
		assert.deepEqual(initializeConfigDefaults([field]), { [field.name]: value }, at);
	}
	// SQL Server's, Trino's, Okta's and others; none found would mean that this reads the plugins wrongly
	assert.ok(lists >= 20, `${lists} lists with a default`);
});

test('the form for a new pipeline writes what the README of the plugin says is the default', () => {
	let promises = 0;
	const unknown: string[] = [];
	for (const plugin of plugins) {
		let readme: string;
		try {
			readme = readFileSync(new URL(`${plugin}/README.md`, root), 'utf8');
		} catch {
			continue;
		}
		const form: ConfigObject = initializeConfigDefaults(settings.get(plugin)!.map((s) => s.field));
		const said = [
			...[...readme.matchAll(/`(\w+)` (?:is |are )?on(?:,| \(| by)(?: the)? default/g)].map(
				([, name]) => [name, true] as const
			),
			...[...readme.matchAll(/`(\w+)`[^`.]{0,60}\((\d+) by default/g)].map(
				([, name, n]) => [name, Number(n)] as const
			)
		];
		for (const [name, value] of said) {
			promises++;
			if (!(name in form)) unknown.push(`${plugin}: ${name}`);
			else assert.equal(form[name], value, `${plugin}: ${name}`);
		}
	}
	assert.deepEqual(unknown, [], 'the README names a default that the form does not have');
	assert.ok(promises >= 15, `${promises} defaults in READMEs`);
});
