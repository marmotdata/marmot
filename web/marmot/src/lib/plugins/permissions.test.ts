// Table tests for the plain-language permission lines and the update diff. Run with `pnpm run test:unit`, which `pnpm run lint` includes.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
	growthLines,
	needsReapproval,
	offersGitHubConnect,
	permissionLines,
	resourceChange,
	type PermissionGrowth,
	type Permissions,
	type Resources
} from './permissions.ts';

const texts = (p: Permissions, pipeline?: string) =>
	permissionLines(p, pipeline).map((l) => l.text);

const lineCases: { name: string; permissions: Permissions; pipeline?: string; want: string[] }[] = [
	{ name: 'nothing declared', permissions: {}, want: [] },
	{
		name: 'a wildcard host',
		permissions: { network: [{ host: '*.snowflakecomputing.com', port: 443 }] },
		want: ['Connects to any host under snowflakecomputing.com, port 443']
	},
	{
		name: 'a fixed host',
		permissions: { network: [{ host: 'api.example.com', port: 443 }] },
		want: ['Connects to api.example.com, port 443']
	},
	{
		name: 'any public host on one port',
		permissions: { network: [{ any_public_host: true, port: 443 }] },
		want: ['Can connect to any host on the public internet, port 443']
	},
	{
		name: 'any public host on every port',
		permissions: { network: [{ any_public_host: true }] },
		want: ['Can connect to any host on the public internet']
	},
	{
		name: 'the host from config with a fixed port',
		permissions: { network: [{ from_config: 'host', port: 5432 }] },
		want: ['Connects to the host you set in each pipeline, port 5432']
	},
	{
		name: 'the host and port from config with a default',
		permissions: {
			network: [{ from_config: 'host', port_from_config: 'port', default_port: 5432 }]
		},
		want: [
			'Connects to the host and port you set in each pipeline; with no port set, on the port the host names or the usual port of an http, https, ws or wss address, otherwise port 5432'
		]
	},
	{
		name: 'the host and port from config without a default',
		permissions: { network: [{ from_config: 'host', port_from_config: 'port' }] },
		want: ['Connects to the host and port you set in each pipeline']
	},
	{
		name: 'the host from config with a default port',
		permissions: { network: [{ from_config: 'url', default_port: 443 }] },
		want: [
			'Connects to the host you set in each pipeline, on the port the host names or the usual port of an http, https, ws or wss address, otherwise port 443'
		]
	},
	{
		name: 'the host from config alone',
		permissions: { network: [{ from_config: 'url' }] },
		want: ['Connects to the host you set in each pipeline']
	},
	{
		name: 'files to read and to change',
		permissions: {
			files: [{ from_config: 'path' }, { from_config: 'database', access: 'read_write' }]
		},
		want: [
			'Can read files at the path you set in each pipeline',
			'Can change files at the path you set in each pipeline'
		]
	},
	{
		name: 'sign-ins',
		permissions: {
			sign_in: [
				{
					type: 'oauth2',
					authorize_url: 'https://grafana.example.com/oauth/authorize',
					token_url: 'https://grafana.example.com/oauth/token',
					token_field: 'token'
				},
				{ type: 'github' },
				{ type: 'aws' },
				{ type: 'gcp' },
				{ type: 'azure' }
			]
		},
		want: [
			'Signs in through grafana.example.com when you connect a pipeline',
			'Signs in through GitHub, limited to the repositories you choose',
			'Signs in to AWS with the role or keys you set in each pipeline',
			'Signs in to Google Cloud with the identity you set in each pipeline',
			'Signs in to Entra ID with the identity you set in each pipeline'
		]
	},
	{
		name: 'capabilities in the SDK order whatever order they are declared in',
		permissions: { capabilities: ['tools', 'query', 'glossary', 'documentation'] },
		want: [
			'Adds documentation to the assets it discovers',
			'Creates glossary terms',
			'Can run queries against the systems you connect it to',
			'Adds tools that AI agents can call'
		]
	},
	{
		name: 'workload identity names the pipeline when it is known',
		permissions: { capabilities: ['workload_identity'] },
		pipeline: 'grafana-prod',
		want: ['Signs in to the hosts it connects to as Marmot pipeline grafana-prod']
	},
	{
		name: 'workload identity without a pipeline',
		permissions: { capabilities: ['workload_identity'] },
		want: ['Signs in to the hosts it connects to as the Marmot pipeline that runs it']
	},
	{
		name: 'a capability this console does not know',
		permissions: { capabilities: ['lineage_hints'] },
		want: ['Uses the lineage hints capability']
	},
	{
		name: 'resources',
		permissions: { resources: { memory: '4GiB', processes: 1 } },
		want: ['Expects to need up to 4GiB of memory', 'Expects to run up to 1 process at once']
	},
	{
		name: 'network, files, sign-ins, capabilities and resources in that order',
		permissions: {
			capabilities: ['query'],
			resources: { processes: 8 },
			sign_in: [{ type: 'github' }],
			files: [{ from_config: 'path' }],
			network: [{ host: 'api.github.com', port: 443 }]
		},
		want: [
			'Connects to api.github.com, port 443',
			'Can read files at the path you set in each pipeline',
			'Signs in through GitHub, limited to the repositories you choose',
			'Can run queries against the systems you connect it to',
			'Expects to run up to 8 processes at once'
		]
	}
];

for (const c of lineCases) {
	test(`permissionLines: ${c.name}`, () => {
		assert.deepEqual(texts(c.permissions, c.pipeline), c.want);
	});
}

test('permissionLines: every line carries the rule as the manifest writes it', () => {
	const lines = permissionLines({
		network: [
			{ from_config: 'host', port_from_config: 'port', default_port: 5432 },
			{ any_public_host: true, port: 443 },
			{ any_public_host: true }
		],
		files: [{ from_config: 'path' }]
	});
	assert.deepEqual(
		lines.map((l) => l.rule),
		[
			'from_config: host, port_from_config: port, default_port: 5432',
			'any_public_host: true, port: 443',
			'any_public_host: true',
			'from_config: path, access: read'
		]
	);
});

const growthCases: {
	name: string;
	growth: PermissionGrowth | null;
	want: string[];
	reapprove: boolean;
}[] = [
	{ name: 'no growth', growth: null, want: [], reapprove: false },
	{ name: 'empty growth', growth: {}, want: [], reapprove: false },
	{
		name: 'a new host',
		growth: { network: [{ host: 'api.example.com', port: 443 }] },
		want: ['Connects to api.example.com, port 443'],
		reapprove: true
	},
	{
		name: 'any public host',
		growth: { network: [{ any_public_host: true, port: 443 }] },
		want: ['Can connect to any host on the public internet, port 443'],
		reapprove: true
	},
	{
		name: 'write access where only reading was approved',
		growth: { files: [{ from_config: 'path', access: 'read_write' }] },
		want: ['Can change files at the path you set in each pipeline'],
		reapprove: true
	},
	{
		name: 'changed tools and triggers',
		growth: { tools_changed: true, triggers_changed: true },
		want: ['Changes the tools it adds for AI agents', 'Changes when it starts runs'],
		reapprove: true
	},
	{
		name: 'resources alone need no new approval',
		growth: { resources: { memory: '8GiB' } },
		want: [],
		reapprove: false
	}
];

for (const c of growthCases) {
	test(`growthLines: ${c.name}`, () => {
		assert.deepEqual(
			growthLines(c.growth).map((l) => l.text),
			c.want
		);
		assert.equal(needsReapproval(c.growth), c.reapprove);
	});
}

const resourceCases: { name: string; before?: Resources; after?: Resources; want: string[] }[] = [
	{ name: 'neither declares any', want: [] },
	{ name: 'unchanged', before: { memory: '1GiB' }, after: { memory: '1GiB' }, want: [] },
	{
		name: 'more memory',
		before: { memory: '1GiB' },
		after: { memory: '4GiB' },
		want: ['Expects to need up to 4GiB of memory']
	},
	{
		name: 'declared for the first time',
		after: { processes: 2 },
		want: ['Expects to run up to 2 processes at once']
	}
];

for (const c of resourceCases) {
	test(`resourceChange: ${c.name}`, () => {
		assert.deepEqual(
			resourceChange(c.before, c.after).map((l) => l.text),
			c.want
		);
	});
}

const connectSpec = [
	{ name: 'token', sensitive: true },
	{ name: 'connection', hidden: true, sensitive: true }
];

const connectCases: {
	name: string;
	pluginId: string;
	spec: { name: string; hidden?: boolean; sensitive?: boolean }[];
	approved?: Permissions;
	want: boolean;
}[] = [
	{ name: 'the core github plugin', pluginId: 'github', spec: connectSpec, want: true },
	{
		name: 'a community plugin that declares the github sign-in',
		pluginId: 'kelp-data/repos',
		spec: connectSpec,
		approved: { sign_in: [{ type: 'github' }] },
		want: true
	},
	{
		name: 'a community plugin with only an oauth2 sign-in',
		pluginId: 'kelp-data/repos',
		spec: connectSpec,
		approved: { sign_in: [{ type: 'oauth2', token_field: 'token' }] },
		want: false
	},
	{
		name: 'a community plugin whose approval is not known',
		pluginId: 'kelp-data/repos',
		spec: connectSpec,
		want: false
	},
	{
		name: 'a core plugin other than github, whatever it declares',
		pluginId: 'gitlab',
		spec: connectSpec,
		approved: { sign_in: [{ type: 'github' }] },
		want: false
	},
	{
		name: 'a github sign-in without the hidden connection setting',
		pluginId: 'kelp-data/repos',
		spec: [
			{ name: 'token', sensitive: true },
			{ name: 'connection', sensitive: true }
		],
		approved: { sign_in: [{ type: 'github' }] },
		want: false
	},
	{
		name: 'the core github plugin without a connection setting',
		pluginId: 'github',
		spec: [{ name: 'token', sensitive: true }],
		want: false
	}
];

for (const c of connectCases) {
	test(`offersGitHubConnect: ${c.name}`, () => {
		assert.equal(offersGitHubConnect(c.pluginId, c.spec, c.approved), c.want);
	});
}
