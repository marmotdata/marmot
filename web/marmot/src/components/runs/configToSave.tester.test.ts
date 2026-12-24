import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { test } from 'node:test';
import type { ConfigField, ConfigObject, ConfigValue, EditedConfig } from './pipeline.ts';

// What the pipeline edit page sends, tested from its contract by somebody who did not write it. A test marked todo fails and names a known fault; take the mark out with the mend.

registerHooks({
	resolve(specifier, context, next) {
		if (specifier.startsWith('#lib/paraglide/') || specifier === '#lib/api.ts') {
			return { url: `stub:${specifier}`, shortCircuit: true };
		}
		return next(specifier, context);
	},
	load(url, context, next) {
		if (!url.startsWith('stub:')) return next(url, context);
		return {
			format: 'module',
			shortCircuit: true,
			source: 'export const m = {}; export const getLocale = () => "en"; export const fetchApi = 0;'
		};
	}
});

const { configToSave, detectSourceType, fillMissingDefaults, openConfig, shouldHideField } =
	await import('./pipeline.ts');

// The settings of real plugins, from each one's Meta().ConfigSpec, without labels and descriptions
const base = [
	{ name: 'tags', type: 'multiselect' },
	{
		name: 'external_links',
		type: 'object',
		is_array: true,
		fields: [
			{ name: 'name', type: 'string' },
			{ name: 'icon', type: 'string' },
			{ name: 'url', type: 'string' }
		]
	},
	{
		name: 'filter',
		type: 'object',
		fields: [
			{ name: 'include', type: 'multiselect' },
			{ name: 'exclude', type: 'multiselect' }
		]
	}
];

const real: Record<string, unknown[]> = {
	github: [
		{ name: 'zone', type: 'string' },
		{ name: 'owner', type: 'string' },
		{
			name: 'token',
			type: 'password',
			show_when: { field: 'connection', value: '', operator: 'unset' }
		},
		{
			name: 'app_id',
			type: 'string',
			hidden: true,
			show_when: { field: 'token', value: '', operator: 'unset' }
		},
		{
			name: 'app_private_key_file',
			type: 'string',
			hidden: true,
			show_when: { field: 'token', value: '', operator: 'unset' }
		},
		{
			name: 'installation_id',
			type: 'int',
			hidden: true,
			show_when: { field: 'token', value: '', operator: 'unset' }
		},
		{
			name: 'limit_permissions',
			type: 'bool',
			default: true,
			hidden: true,
			show_when: { field: 'app_id', value: '', operator: 'set' }
		},
		{ name: 'connection', type: 'password', hidden: true },
		{ name: 'app_slug', type: 'string', hidden: true },
		{ name: 'marmot_url', type: 'string', hidden: true },
		{ name: 'repositories', type: 'multiselect' },
		{
			name: 'topics',
			type: 'multiselect',
			show_when: { field: 'connection', value: '', operator: 'unset' }
		},
		{ name: 'include_private', type: 'bool', default: false },
		{
			name: 'include_archived',
			type: 'bool',
			default: false,
			show_when: { field: 'connection', value: '', operator: 'unset' }
		},
		{ name: 'include_readme', type: 'bool', default: true },
		{ name: 'include_codeowners', type: 'bool', default: true },
		{ name: 'include_branches', type: 'bool', default: true },
		{
			name: 'branches',
			type: 'select',
			default: 'active',
			show_when: { field: 'include_branches', value: 'true' }
		},
		{
			name: 'branch_max_age_days',
			type: 'int',
			default: 30,
			show_when: { field: 'branches', value: 'active' }
		},
		{ name: 'include_pull_requests', type: 'bool', default: true },
		{ name: 'include_issues', type: 'bool', default: true },
		{ name: 'find_sources', type: 'bool', default: true },
		{ name: 'base_url', type: 'string' },
		{
			name: 'tools',
			type: 'object',
			fields: [
				{ name: 'repos', type: 'multiselect' },
				{ name: 'branch_prefix', type: 'string', default: 'marmot/' },
				{ name: 'max_edits', type: 'int', default: 10 },
				{ name: 'max_files', type: 'int' },
				{ name: 'max_file_bytes', type: 'int', default: 524288 },
				{ name: 'allow_ci_changes', type: 'bool' },
				{ name: 'allow_approve', type: 'bool' },
				{ name: 'allow_merge', type: 'bool' },
				{ name: 'merge_any_branch', type: 'bool' },
				{ name: 'allow_merge_without_checks', type: 'bool' },
				{ name: 'workflows', type: 'multiselect' }
			]
		}
	],
	iceberg: [
		{ name: 'zone', type: 'string' },
		{
			name: 'credentials',
			type: 'object',
			show_when: { field: 'catalog_type', value: 'glue' },
			fields: [
				{ name: 'use_default', type: 'bool', default: true },
				{ name: 'id', type: 'string' },
				{ name: 'secret', type: 'password' },
				{ name: 'token', type: 'password' },
				{ name: 'profile', type: 'string' },
				{ name: 'role_arn', type: 'string' },
				{ name: 'region', type: 'string' },
				{ name: 'endpoint', type: 'string' },
				{
					name: 'then_assume',
					type: 'object',
					fields: [
						{ name: 'role_arn', type: 'string' },
						{ name: 'external_id', type: 'string' }
					]
				},
				{ name: 'role', type: 'string', hidden: true },
				{ name: 'role_external_id', type: 'string', hidden: true }
			]
		},
		{ name: 'tags_to_metadata', type: 'bool', show_when: { field: 'catalog_type', value: 'glue' } },
		{
			name: 'include_tags',
			type: 'multiselect',
			show_when: { field: 'catalog_type', value: 'glue' }
		},
		{ name: 'audience', type: 'string', hidden: true },
		{ name: 'catalog_type', type: 'select', default: 'rest' },
		{ name: 'uri', type: 'string', show_when: { field: 'catalog_type', value: 'rest' } },
		{ name: 'warehouse', type: 'string', show_when: { field: 'catalog_type', value: 'rest' } },
		{ name: 'credential', type: 'password', show_when: { field: 'catalog_type', value: 'rest' } },
		{ name: 'token', type: 'password', show_when: { field: 'catalog_type', value: 'rest' } },
		{ name: 'properties', type: 'string', show_when: { field: 'catalog_type', value: 'rest' } },
		{ name: 'prefix', type: 'string', show_when: { field: 'catalog_type', value: 'rest' } },
		{
			name: 'glue_catalog_id',
			type: 'string',
			show_when: { field: 'catalog_type', value: 'glue' }
		},
		{ name: 'include_namespaces', type: 'bool', default: true },
		{ name: 'include_views', type: 'bool', default: true }
	],
	s3: [
		{ name: 'zone', type: 'string' },
		{
			name: 'credentials',
			type: 'object',
			fields: [
				{ name: 'use_default', type: 'bool', default: true },
				{ name: 'id', type: 'string' },
				{ name: 'secret', type: 'password' },
				{ name: 'token', type: 'password' },
				{ name: 'profile', type: 'string' },
				{ name: 'role_arn', type: 'string' },
				{ name: 'region', type: 'string' },
				{ name: 'endpoint', type: 'string' },
				{
					name: 'then_assume',
					type: 'object',
					fields: [
						{ name: 'role_arn', type: 'string' },
						{ name: 'external_id', type: 'string' }
					]
				},
				{ name: 'role', type: 'string', hidden: true },
				{ name: 'role_external_id', type: 'string', hidden: true }
			]
		},
		{ name: 'tags_to_metadata', type: 'bool' },
		{ name: 'include_tags', type: 'multiselect' },
		{ name: 'audience', type: 'string', hidden: true }
	],
	kafka: [
		{ name: 'zone', type: 'string' },
		{ name: 'bootstrap_servers', type: 'string' },
		{ name: 'client_id', type: 'string' },
		{
			name: 'authentication',
			type: 'object',
			fields: [
				{ name: 'type', type: 'select' },
				{ name: 'username', type: 'string' },
				{ name: 'password', type: 'password' },
				{ name: 'mechanism', type: 'select' }
			]
		},
		{ name: 'consumer_config', type: 'password' },
		{ name: 'client_timeout_seconds', type: 'int' },
		{
			name: 'tls',
			type: 'object',
			fields: [
				{ name: 'enabled', type: 'bool', default: true },
				{ name: 'cert_path', type: 'string' },
				{ name: 'key_path', type: 'string' },
				{ name: 'ca_cert_path', type: 'string' },
				{ name: 'skip_verify', type: 'bool' }
			]
		},
		{
			name: 'schema_registry',
			type: 'object',
			fields: [
				{ name: 'url', type: 'string' },
				{ name: 'config', type: 'password' },
				{ name: 'enabled', type: 'bool' },
				{ name: 'skip_verify', type: 'bool' }
			]
		},
		{ name: 'include_partition_info', type: 'bool', default: true },
		{ name: 'include_topic_config', type: 'bool', default: true },
		{
			name: 'tools',
			type: 'object',
			fields: [
				{ name: 'topics', type: 'multiselect' },
				{ name: 'consumer_groups', type: 'multiselect' },
				{ name: 'allow_offset_resets', type: 'bool', default: false },
				{ name: 'max_partitions', type: 'int', default: 100 },
				{ name: 'subjects', type: 'multiselect' }
			]
		}
	],
	dbt: [
		{ name: 'zone', type: 'string' },
		{ name: 'source_type', type: 'select', default: 'local', hidden: true },
		{
			name: 's3_source',
			type: 'object',
			show_when: { field: 'source_type', value: 's3' },
			fields: [
				{
					name: 'credentials',
					type: 'object',
					fields: [
						{ name: 'use_default', type: 'bool', default: true },
						{ name: 'id', type: 'string' },
						{ name: 'secret', type: 'password' },
						{ name: 'token', type: 'password' },
						{ name: 'profile', type: 'string' },
						{ name: 'role_arn', type: 'string' },
						{ name: 'region', type: 'string' },
						{ name: 'endpoint', type: 'string' },
						{
							name: 'then_assume',
							type: 'object',
							fields: [
								{ name: 'role_arn', type: 'string' },
								{ name: 'external_id', type: 'string' }
							]
						},
						{ name: 'role', type: 'string', hidden: true },
						{ name: 'role_external_id', type: 'string', hidden: true }
					]
				}
			]
		},
		{
			name: 'git_source',
			type: 'object',
			show_when: { field: 'source_type', value: 'git' },
			fields: [
				{ name: 'url', type: 'string' },
				{ name: 'ref', type: 'string', default: 'main' },
				{ name: 'path', type: 'string' },
				{ name: 'token', type: 'password' },
				{ name: 'ssh_key_path', type: 'string' }
			]
		},
		{ name: 'target_zone', type: 'string' },
		{ name: 'target_path', type: 'string' },
		{ name: 'project_name', type: 'string' },
		{ name: 'environment', type: 'string', default: 'production' },
		{ name: 'include_manifest', type: 'bool', default: true },
		{ name: 'include_catalog', type: 'bool', default: true },
		{ name: 'include_run_results', type: 'bool', default: false },
		{ name: 'include_sources_json', type: 'bool', default: false },
		{ name: 'discover_models', type: 'bool', default: true },
		{ name: 'discover_sources', type: 'bool', default: true },
		{ name: 'discover_tests', type: 'bool', default: false }
	],
	mssql: [
		{ name: 'zone', type: 'string' },
		{ name: 'audience', type: 'string', hidden: true },
		{ name: 'host', type: 'string' },
		{ name: 'port', type: 'int', default: 1433 },
		{ name: 'user', type: 'string' },
		{ name: 'password', type: 'password' },
		{
			name: 'azure',
			type: 'object',
			fields: [
				{ name: 'tenant_id', type: 'string' },
				{ name: 'client_id', type: 'string' }
			]
		},
		{ name: 'database', type: 'string' },
		{
			name: 'exclude_databases',
			type: 'multiselect',
			default: '["master","model","msdb","tempdb"]'
		},
		{
			name: 'exclude_schemas',
			type: 'multiselect',
			default:
				'["sys","INFORMATION_SCHEMA","guest","db_owner","db_accessadmin","db_securityadmin","db_ddladmin","db_backupoperator","db_datareader","db_datawriter","db_denydatareader","db_denydatawriter"]'
		},
		{ name: 'encrypt', type: 'bool', default: true },
		{ name: 'trust_server_certificate', type: 'bool', default: false },
		{ name: 'connect_timeout_seconds', type: 'int', default: 30 },
		{ name: 'application_intent', type: 'select', default: 'ReadWrite' },
		{ name: 'include_columns', type: 'bool', default: true },
		{ name: 'include_views', type: 'bool', default: true },
		{ name: 'include_procedures', type: 'bool', default: true },
		{ name: 'discover_foreign_keys', type: 'bool', default: true },
		{ name: 'include_statistics', type: 'bool', default: true },
		{ name: 'query_database', type: 'string' },
		{ name: 'tools', type: 'object', fields: [{ name: 'comment_tables', type: 'multiselect' }] }
	],
	rabbitmq: [
		{ name: 'zone', type: 'string' },
		{ name: 'url', type: 'string' },
		{ name: 'username', type: 'string' },
		{ name: 'password', type: 'password' },
		{ name: 'token', type: 'password' },
		{ name: 'tls_skip_verify', type: 'bool' },
		{ name: 'vhosts', type: 'multiselect' },
		{ name: 'include_builtin_exchanges', type: 'bool', default: false },
		{ name: 'include_exclusive_queues', type: 'bool', default: false },
		{ name: 'discover_lineage', type: 'bool', default: true },
		{ name: 'amqp_address', type: 'string' },
		{ name: 'page_size', type: 'int', default: 500 },
		{
			name: 'tools',
			type: 'object',
			fields: [
				{
					name: 'queues',
					type: 'object',
					is_array: true,
					fields: [
						{ name: 'vhost', type: 'string' },
						{ name: 'queue', type: 'string' }
					]
				},
				{ name: 'allow_purge', type: 'bool', default: false }
			]
		}
	],
	postgresql: [
		{ name: 'zone', type: 'string' },
		{ name: 'audience', type: 'string', hidden: true },
		{ name: 'host', type: 'string' },
		{ name: 'port', type: 'int', default: 5432 },
		{ name: 'user', type: 'string' },
		{ name: 'password', type: 'password' },
		{ name: 'ssl_mode', type: 'select', default: 'disable' },
		{
			name: 'aws',
			type: 'object',
			fields: [
				{ name: 'role_arn', type: 'string' },
				{ name: 'region', type: 'string' }
			]
		},
		{
			name: 'gcp',
			type: 'object',
			fields: [
				{ name: 'workload_identity_provider', type: 'string' },
				{ name: 'service_account', type: 'string' }
			]
		},
		{
			name: 'azure',
			type: 'object',
			fields: [
				{ name: 'tenant_id', type: 'string' },
				{ name: 'client_id', type: 'string' }
			]
		},
		{ name: 'include_databases', type: 'bool', default: true },
		{ name: 'include_columns', type: 'bool', default: true },
		{ name: 'enable_metrics', type: 'bool', default: true },
		{ name: 'discover_foreign_keys', type: 'bool', default: true },
		{ name: 'exclude_system_schemas', type: 'bool', default: true },
		{ name: 'query_database', type: 'string' },
		{ name: 'tools', type: 'object', fields: [{ name: 'comment_tables', type: 'multiselect' }] }
	]
};

const specOf = (plugin: string) => [...base, ...real[plugin]] as unknown as ConfigField[];
const MASK = '********';

/** The edit page without its markup: what it holds, and what each control does to it. */
class Page {
	config: ConfigObject;
	opened: EditedConfig;
	touched: string[] = [];
	spec: ConfigField[];

	constructor(spec: ConfigField[], saved: ConfigObject, loaded = true) {
		this.spec = spec;
		const { config, ...opened } = openConfig(saved, loaded ? spec : undefined);
		this.config = config;
		this.opened = opened;
	}

	/** onConfigEdit of the page. */
	report(path: string) {
		if (!this.touched.includes(path)) this.touched.push(path);
		detectSourceType(this.spec, this.config);
		return this;
	}

	/** set of ConfigFields, for a path such as tools.queues[0].vhost. */
	set(path: string, value: ConfigValue) {
		const keys = path.split(/[.[\]]+/).filter(Boolean);
		let at = this.config as Record<string, ConfigValue>;
		for (const key of keys.slice(0, -1)) at = at[key] as Record<string, ConfigValue>;
		at[keys[keys.length - 1]] = value;
		return this.report(path);
	}

	/** switchTo of GitHubConnect, without what it stashes. */
	drop(key: string) {
		delete this.config[key];
		return this.report(key);
	}

	/** installPlugin's answer, when the plugin was not loaded as the form opened. */
	load() {
		const shown = structuredClone(this.opened.shown);
		for (const c of [this.config, shown]) {
			fillMissingDefaults(this.spec, c);
			detectSourceType(this.spec, c);
		}
		this.opened = { ...this.opened, shown };
		return this;
	}

	sent(): ConfigObject {
		return JSON.parse(this.text());
	}

	text(): string {
		return JSON.stringify(configToSave(this.config, this.opened, this.touched, this.spec));
	}

	at(path: string): ConfigValue {
		return path
			.split('.')
			.reduce<ConfigValue>((v, k) => (v as ConfigObject | undefined)?.[k], this.config);
	}
}

const edit = (plugin: string, saved: ConfigObject) => new Page(specOf(plugin), saved);

test('nothing touched, nothing changed, for real plugins', () => {
	const saved: [string, ConfigObject][] = [
		['github', {}],
		['github', { owner: 'acme', token: MASK, find_sources: null, later: { b: 1, a: [null] } }],
		['github', { connection: MASK, topics: ['data'], include_archived: true, owner: 'acme' }],
		['github', { app_id: '1', installation_id: 2, limit_permissions: false, tools: null }],
		['github', { branches: 'all', branch_max_age_days: 0, include_branches: false }],
		// Written by hand for one catalog with a leftover of the other, and of a type the form does not expect
		[
			'iceberg',
			{ uri: 'http://c', credentials: { id: 'a', secret: MASK }, properties: { a: 'b' } }
		],
		['iceberg', { glue_catalog_id: '1', catalog_type: 'glue', uri: 'http://c' }],
		['s3', { credentials: { region: 'eu-west-1', then_assume: null }, include_tags: 'team' }],
		['s3', { credentials: null, tags: null, filter: null, external_links: null }],
		[
			'kafka',
			{
				tls: null,
				bootstrap_servers: 'a:1',
				consumer_config: { x: MASK },
				client_timeout_seconds: '5'
			}
		],
		['dbt', { target_path: 's3://b/k', s3_source: { credentials: {} } }],
		['dbt', { target_path: 'target', source_type: 'git', git_source: { url: 'https://g/r' } }],
		['dbt', { target_path: 's3://b', source_type: 'local', git_source: { token: MASK } }],
		['mssql', { host: 'h', exclude_databases: [], exclude_schemas: null, port: 0, encrypt: null }],
		['rabbitmq', { tools: { queues: [{ queue: 'a', extra: 1 }, {}], allow_purge: null } }],
		['postgresql', { filter: { include: null, exclude: ['x'], more: 1 }, aws: {}, port: '5432' }]
	];
	for (const [plugin, config] of saved) {
		const before = JSON.stringify(config);
		assert.equal(edit(plugin, config).text(), before, plugin);
		assert.equal(new Page(specOf(plugin), config, false).text(), before, `${plugin}, not loaded`);
		assert.equal(new Page(specOf(plugin), config, false).load().text(), before, `${plugin}, later`);
	}
});

test('an unsaved default shows and is not sent beside another edit', () => {
	const page = edit('github', { owner: 'acme' });
	assert.deepEqual(
		['find_sources', 'branches', 'branch_max_age_days', 'tools.branch_prefix'].map((p) =>
			page.at(p)
		),
		[true, 'active', 30, 'marmot/']
	);
	assert.deepEqual(page.set('include_issues', false).sent(), {
		owner: 'acme',
		include_issues: false
	});
	assert.deepEqual(page.set('include_issues', true).sent(), {
		owner: 'acme',
		include_issues: true
	});
	assert.deepEqual(page.set('tools.allow_merge', true).sent().tools, { allow_merge: true });
	page.set('find_sources', false).set('find_sources', true);
	assert.equal(page.sent().find_sources, true);
});

test('a mode drops only what its change hides', () => {
	const rest = { uri: 'http://c', token: MASK, credentials: { id: 'a', secret: MASK } };
	const page = edit('iceberg', rest).set('include_views', false);
	assert.deepEqual(page.sent(), { ...rest, include_views: false }, 'the mode is only a default');
	page.set('catalog_type', 'glue');
	assert.deepEqual(page.sent(), {
		credentials: rest.credentials,
		include_views: false,
		catalog_type: 'glue'
	});
	page.set('catalog_type', 'rest');
	assert.deepEqual(page.sent(), { ...rest, include_views: false, catalog_type: 'rest' });
	// Two conditions in a row, the first of them only a default
	const kept = { branch_max_age_days: 90, branches: 'active' };
	assert.deepEqual(edit('github', kept).set('owner', 'x').sent(), { ...kept, owner: 'x' });
	assert.deepEqual(edit('github', kept).set('branches', 'all').sent(), { branches: 'all' });
});

test('Connect to GitHub connects, disconnects and gives way to a token', () => {
	const old = { owner: 'acme', token: MASK, topics: ['data'], tools: { repos: ['a'] } };
	const page = edit('github', old).drop('token');
	page.set('connection', 'grant');
	assert.deepEqual(page.sent(), { owner: 'acme', connection: 'grant', tools: { repos: ['a'] } });
	// Back to the stored token, which the button puts back without a word
	page.drop('connection').config.token = MASK;
	assert.deepEqual(page.sent(), old);
	const connected = { connection: MASK, owner: 'acme' };
	assert.deepEqual(edit('github', connected).drop('connection').sent(), { owner: 'acme' });
	assert.deepEqual(edit('github', connected).drop('connection').set('token', 't').sent(), {
		owner: 'acme',
		token: 't'
	});
	assert.deepEqual(edit('github', connected).set('connection', 'new').sent(), {
		connection: 'new',
		owner: 'acme'
	});
	// Connecting a pipeline without an owner names it
	assert.deepEqual(edit('github', {}).set('owner', 'acme').set('connection', 'g').sent(), {
		owner: 'acme',
		connection: 'g'
	});
});

test('a community sign-in that deletes its key leaves none, in a group or not', () => {
	const spec = [
		...base,
		{ name: 'token', type: 'password' },
		{ name: 'keep', type: 'bool', default: true },
		{
			name: 'auth',
			type: 'object',
			fields: [
				{ name: 'token', type: 'password' },
				{ name: 'n', type: 'int', default: 1 }
			]
		}
	] as unknown as ConfigField[];
	const page = new Page(spec, { token: MASK, auth: { token: MASK, n: 2 } }).drop('token');
	delete (page.config.auth as ConfigObject).token;
	page.report('auth.token');
	assert.deepEqual(page.sent(), { auth: { n: 2 } });
	assert.deepEqual(page.set('token', 'moa1.x').set('auth.token', 'moa1.y').sent(), {
		token: 'moa1.x',
		auth: { n: 2, token: 'moa1.y' }
	});
});

test('arrays of objects and cleared numbers', () => {
	const queues = [{ vhost: '/', queue: 'a', extra: 1 }, { queue: 'b' }];
	const page = edit('rabbitmq', { tools: { queues }, page_size: 100 });
	page.set('tools.queues[1].vhost', 'x');
	assert.deepEqual(page.sent().tools, { queues: [queues[0], { queue: 'b', vhost: 'x' }] });
	page.set('tools.queues', []);
	assert.deepEqual(page.sent().tools, { queues: [] });
	assert.deepEqual(page.set('page_size', undefined).sent(), { tools: { queues: [] } });
	assert.deepEqual(
		edit('github', { tools: { max_edits: 3, repos: ['a'] } })
			.set('tools.max_edits', undefined)
			.sent(),
		{
			tools: { repos: ['a'] }
		}
	);
	assert.deepEqual(edit('postgresql', { host: 'h' }).set('port', undefined).sent(), { host: 'h' });
});

test('a path decides where files are read from', () => {
	const at = (target_path: string) => edit('dbt', { target_path });
	assert.equal(at('/a').set('target_path', 's3://b/k').sent().source_type, 's3');
	const s3 = {
		target_path: 's3://b/k',
		source_type: 's3',
		s3_source: { credentials: { id: 'a' } }
	};
	assert.deepEqual(edit('dbt', s3).set('target_path', '/a').sent(), {
		target_path: '/a',
		source_type: 'local'
	});
	assert.deepEqual(at('s3://b/k').set('s3_source.credentials.region', 'eu').sent(), {
		target_path: 's3://b/k',
		s3_source: { credentials: { region: 'eu' } }
	});
});

/** What the form showed for a setting before anything was edited. */
const opensWith = (page: Page, path: string): ConfigValue =>
	path
		.split('.')
		.reduce<ConfigValue>((v, k) => (v as ConfigObject | undefined)?.[k], page.opened.shown);

test('a group that was not saved is sent once something in it is chosen, and not before', () => {
	for (const tools of [undefined, null]) {
		const saved: ConfigObject = tools === undefined ? { owner: 'acme' } : { owner: 'acme', tools };
		const page = () => edit('github', saved);
		assert.deepEqual(page().set('tools.max_edits', 3).sent().tools, { max_edits: 3 });
		// Emptying a default is a choice, unlike emptying what was typed
		assert.deepEqual(page().set('tools.branch_prefix', '').sent().tools, { branch_prefix: '' });
		assert.deepEqual(
			page().set('tools.allow_merge', true).set('tools.allow_merge', false).sent().tools,
			{ allow_merge: false }
		);
	}
	for (const aws of [undefined, null]) {
		const saved: ConfigObject = aws === undefined ? { host: 'h' } : { aws, host: 'h' };
		const page = edit('postgresql', saved).set('aws.role_arn', 'x').set('aws.role_arn', '');
		assert.equal(page.text(), JSON.stringify(saved));
		assert.deepEqual(page.set('aws.region', 'eu').sent().aws, { role_arn: '', region: 'eu' });
	}
	const list = edit('github', { owner: 'acme' }).set('tools.repos', ['a']).set('tools.repos', []);
	assert.deepEqual(list.sent(), { owner: 'acme' });
	// A group in a group, and one that was saved empty, which stays
	const s3 = edit('s3', {}).set('credentials.then_assume.role_arn', 'x');
	assert.deepEqual(s3.set('credentials.then_assume.role_arn', '').sent(), {});
	const empty = edit('postgresql', { host: 'h', aws: {} }).set('aws.role_arn', '');
	assert.ok(empty.sent().aws);
});

// Each result is held against the contract, setting by setting, after a few random edits of what the form shows
test('random edits of real plugins send what was edited and nothing else', () => {
	let seed = 7;
	const random = (n: number) => {
		seed = (seed * 1103515245 + 12345) % 2147483648;
		return Math.floor((seed / 2147483648) * n);
	};
	const pick = <T>(list: T[]): T => list[random(list.length)];
	const some = (f: ConfigField): ConfigValue => {
		if (f.type === 'object' && f.fields) {
			if (f.is_array) return [some({ ...f, is_array: false }), {}].slice(random(3));
			return Object.fromEntries(f.fields.filter(() => random(2)).map((x) => [x.name, some(x)]));
		}
		if (f.type === 'bool') return !random(2);
		if (f.type === 'int') return random(99);
		if (f.type === 'multiselect') return ['a', 'b'].slice(random(3));
		if (f.name === 'catalog_type') return pick(['rest', 'glue']);
		if (f.name === 'branches') return pick(['all', 'active']);
		return pick(['', 'text', 's3://b/k', MASK]);
	};
	const leaves = (v: ConfigValue, at = ''): [string, string][] =>
		v && typeof v === 'object' && !Array.isArray(v)
			? Object.entries(v).flatMap(([k, x]) => leaves(x, at ? `${at}.${k}` : k))
			: v === undefined
				? []
				: [[at, JSON.stringify(v)]];
	let edits = 0;
	for (let round = 0; round < 6000; round++) {
		const plugin = pick(Object.keys(real));
		const spec = specOf(plugin);
		const saved: ConfigObject = { unknown: { x: null } };
		for (const f of spec) if (!random(3)) saved[f.name] = random(9) ? some(f) : null;
		const page = random(4) ? new Page(spec, saved) : new Page(spec, saved, false).load();
		const shownAt = (f: ConfigField) => !f.hidden && !shouldHideField(f, page.config);
		const visibleBefore = spec.filter(shownAt).map((f) => f.name);
		for (let i = random(4); i > 0; i--) {
			let f = pick(spec.filter(shownAt));
			let path = f.name;
			while (f.type === 'object' && f.fields && !f.is_array) {
				f = pick(f.fields);
				path += `.${f.name}`;
			}
			page.set(path, some(f));
			edits++;
		}
		const sent = new Map(leaves(page.sent()));
		const before = new Map(leaves(saved));
		const why = `${plugin} ${JSON.stringify(saved)} ${page.touched}`;
		const mine = (path: string) =>
			path === 'source_type' || page.touched.some((t) => path === t || path.startsWith(`${t}.`));
		for (const [path, value] of sent) {
			if (mine(path)) continue;
			// Kafka reads tls as a whole, so an edit beside the switch may send it as shown
			if (path === 'tls.enabled' && page.touched.some((t) => t.startsWith('tls.'))) continue;
			// A null that stood for a whole group gives way to the group
			assert.equal(value, before.get(path), `${path} was not touched: ${why}`);
		}
		const visible = (name: string) =>
			shownAt(spec.find((f) => f.name === name) ?? ({} as ConfigField));
		for (const [path, value] of before) {
			const top = path.split('.')[0];
			if (mine(path) || sent.get(path) === value) continue;
			if (value === 'null' && page.touched.some((t) => t.startsWith(`${path}.`))) continue;
			assert.ok(visibleBefore.includes(top) && !visible(top), `${path} was lost: ${why}`);
		}
		for (const path of page.touched) {
			const value = page.at(path);
			if (value === undefined || !visible(path.split('.')[0])) continue;
			const group = path.split('.')[0];
			for (const [at, v] of leaves(value, path)) {
				// Left empty in a group that was not saved, as the form opened, it chose nothing, and the group is not sent when nothing else in it was chosen
				if (
					(v === '""' || v === '[]') &&
					path !== group &&
					!String(opensWith(page, path) ?? '') &&
					!saved[group] &&
					![...sent.keys()].some((k) => k.startsWith(`${group}.`))
				)
					continue;
				assert.equal(sent.get(at), v, `${path} was edited: ${why}`);
			}
		}
	}
	assert.ok(edits > 5000);
});

// What follows fails.

test('a setting that a changed mode brings into view goes back as it was saved', () => {
	const saved = {
		catalog_type: 'rest',
		uri: 'http://c',
		credentials: null,
		include_tags: 'team'
	};
	assert.deepEqual(edit('iceberg', saved).set('catalog_type', 'glue').sent(), {
		catalog_type: 'glue',
		credentials: null,
		include_tags: 'team'
	});
});

test(
	'the branch of a path is not shown as another',
	{
		todo: 'the form shows main, though the plugin reads the branch the path names while ref is not saved'
	},
	() => {
		const page = edit('dbt', { target_path: 'git::https://g/r//target?ref=develop' });
		assert.notEqual(page.at('git_source.ref'), 'main');
	}
);

test('an edit that is no path leaves source_type alone', () => {
	const old = { target_path: '/dbt/target', project_name: 'shop' };
	const git = {
		target_path: 'target',
		source_type: 'git',
		git_source: { url: 'https://g/r', token: MASK }
	};
	// The plugin reads the saved repository here; once source_type says local it looks for a folder on its own machine
	assert.deepEqual(edit('dbt', git).set('project_name', 'x').sent(), {
		...git,
		project_name: 'x'
	});
	assert.deepEqual(edit('dbt', old).set('project_name', 'x').sent(), {
		...old,
		project_name: 'x'
	});
});

test("saved AWS keys are not shown as the server's own credentials", () => {
	for (const credentials of [{ id: 'AKIA', secret: MASK, region: 'eu-west-1' }, { profile: 'x' }]) {
		const page = edit('s3', { credentials });
		assert.notEqual(page.at('credentials.use_default'), true);
		const id = specOf('s3')
			.find((f) => f.name === 'credentials')
			?.fields?.find((f) => f.name === 'id');
		assert.ok(id && !shouldHideField(id, page.config.credentials as ConfigObject));
	}
});

test('a list shows its default', () => {
	const page = edit('mssql', { host: 'h' });
	assert.deepEqual(page.at('exclude_databases'), ['master', 'model', 'msdb', 'tempdb']);
});

test('Kafka shows that TLS is on', () => {
	assert.equal(edit('kafka', { bootstrap_servers: 'k:9093' }).at('tls.enabled'), true);
});

/** Whether the Kafka plugin connects with TLS, by loadConfig and the README: on without tls, off for an empty one, on beside any other setting unless enabled says otherwise. */
const kafkaUsesTLS = (config: ConfigObject) => {
	const tls = config.tls as ConfigObject | null | undefined;
	if (!tls) return true;
	if ('enabled' in tls) return tls.enabled === true;
	return ['cert_path', 'key_path', 'ca_cert_path', 'skip_verify'].some((key) => tls[key]);
};

test('Kafka shows TLS as the saved config has it', () => {
	const shapes = [undefined, null, {}, { skip_verify: false }, { ca_cert_path: '/ca.pem' }];
	for (const tls of [...shapes, { enabled: false, ca_cert_path: '/ca.pem' }, { enabled: null }]) {
		const saved: ConfigObject = tls === undefined ? {} : { tls };
		assert.equal(edit('kafka', saved).at('tls.enabled') === true, kafkaUsesTLS(saved));
	}
});

test('Kafka connects as the form shows after any edit of TLS', () => {
	const shapes = [undefined, null, {}, { skip_verify: false }, { ca_cert_path: '/ca.pem' }];
	const edits: [string, ConfigValue][][] = [
		[['ca_cert_path', '/new.pem']],
		// Typed and taken out again
		[
			['ca_cert_path', '/new.pem'],
			['ca_cert_path', '']
		],
		[['ca_cert_path', '']],
		// Switched on and off again
		[
			['skip_verify', true],
			['skip_verify', false]
		],
		[['enabled', false]],
		[['enabled', true]]
	];
	const wrong: string[] = [];
	for (const tls of shapes) {
		for (const steps of edits) {
			const page = edit('kafka', tls === undefined ? {} : { tls });
			for (const [name, value] of steps) page.set(`tls.${name}`, value);
			const sent = page.sent();
			const shown = page.at('tls.enabled') === true;
			if (shown !== kafkaUsesTLS(sent))
				wrong.push(
					`${JSON.stringify(tls)}, ${JSON.stringify(steps)}: shows ${shown}, sends ${JSON.stringify(sent.tls)}`
				);
		}
	}
	assert.deepEqual(wrong, []);
});
