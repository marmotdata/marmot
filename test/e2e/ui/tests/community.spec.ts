import { test, expect, type APIRequestContext, type Page, type Route } from '@playwright/test';
import { api, call, createViewer, pageText, permissionPattern, signIn, type Viewer } from './fixtures';

// Community plugins in the console: the third-party notice; browse, review and approve; an update that asks for more, one with a warning and one that goes back a version; the pipeline form asking once to allow a local host and connecting a plugin with the github sign-in to GitHub; a refused run explained once on the pipeline page; the turned-off state; a viewer who can't approve. The registry, the signature check and the sandbox need a published plugin and a sandboxed runtime, so the community API is answered here with a fixture plugin, kelp-data/warehouse, while the console under test is the real one.

const ID = 'kelp-data/warehouse';
const DIGEST_1 = `sha256:${'1'.repeat(64)}`;
const DIGEST_2 = `sha256:${'2'.repeat(64)}`;

const status = {
	enabled: true,
	ready: true,
	sandbox_level: 'gvisor',
	minimum_level: 'gvisor',
	platform: 'linux',
	registry_url: 'https://plugins.example.test'
};

const identity = {
	issuer: 'https://token.actions.githubusercontent.com',
	signer_workflow: 'kelp-data/warehouse/.github/workflows/release.yml',
	source_repository: 'kelp-data/warehouse'
};

function entry(versions: string[]) {
	return {
		namespace: 'kelp-data',
		name: 'warehouse',
		display_name: 'Kelp warehouse',
		description: 'Catalogs the tables of a Kelp warehouse.',
		tier: 'community',
		rank: 10,
		repository: { url: 'https://github.com/kelp-data/warehouse', id: 1001, owner_id: 2002 },
		oci: 'ghcr.io/kelp-data/warehouse',
		identity,
		versions: versions.map((version, i) => ({ version, digest: i === 0 ? DIGEST_1 : DIGEST_2 })),
		status: { state: 'listed' }
	};
}

const NOTICE =
	"Community plugins are published by their authors, not the Marmot project. The Marmot project does not review, maintain or support them and is not responsible for what they do. Marmot checks each release's signature and runs it in a sandbox, but read its permissions and source before you install it.";
const PUBLISHED_BY = 'Published by kelp-data, not the Marmot project.';

const basePermissions = { network: [{ host: 'api.kelp.example', port: 443 }] };
const grownPermissions = { network: [{ host: 'api.kelp.example', port: 443 }, { host: 'files.kelp.example', port: 443 }] };

function record(version: string, digest: string) {
	return {
		id: ID,
		version,
		digest,
		oci_repository: 'ghcr.io/kelp-data/warehouse',
		source_repository: 'kelp-data/warehouse',
		signer_workflow: identity.signer_workflow,
		owner_id: '2002',
		repository_id: '1001',
		tier: 'community',
		permissions: basePermissions,
		manifest: '',
		enabled: true,
		approved_by: 'admin',
		approved_at: '2026-12-01T00:00:00Z',
		updated_at: '2026-12-01T00:00:00Z'
	};
}

function review(version: string, digest: string, permissions: object, extra: object = {}) {
	return {
		id: ID,
		namespace: 'kelp-data',
		name: 'warehouse',
		display_name: 'Kelp warehouse',
		version,
		digest,
		oci_repository: 'ghcr.io/kelp-data/warehouse',
		repository: { name: 'kelp-data/warehouse', url: 'https://github.com/kelp-data/warehouse', id: '1001', owner_id: '2002' },
		workflow: identity.signer_workflow,
		tier: 'community',
		signature_verified: true,
		permissions,
		lines: [],
		warnings: [],
		notices: [],
		manifest: '',
		...extra
	};
}

interface Fake {
	records: ReturnType<typeof record>[];
	versions: string[];
	status: typeof status | (Omit<typeof status, 'enabled'> & { enabled: boolean });
	posts: { path: string; body: Record<string, unknown> }[];
	// update replaces the review of the update, for the journeys about what an update says.
	update?: ReturnType<typeof review>;
}

// fakeCommunity answers every community plugin request the console makes from the state in fake, recording what it posts.
async function fakeCommunity(page: Page, fake: Fake): Promise<void> {
	await page.route('**/api/v1/plugins/community**', async (route: Route) => {
		const req = route.request();
		const path = new URL(req.url()).pathname.replace('/api/v1/plugins/community', '');
		const body = req.postData() ? (JSON.parse(req.postData() ?? '{}') as Record<string, unknown>) : {};
		if (req.method() === 'POST') fake.posts.push({ path, body });
		const json = (data: unknown) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(data) });
		if (req.method() === 'GET' && path === '') return json({ status: fake.status, plugins: fake.records });
		if (req.method() === 'GET' && path === '/registry') return json({ plugins: [entry(fake.versions)], not_allowed: [] });
		if (path === '/resolve') return json(review('1.2.0', DIGEST_1, basePermissions));
		if (req.method() === 'POST' && path === '') {
			fake.records = [record('1.2.0', DIGEST_1)];
			return json(fake.records[0]);
		}
		if (path === '/kelp-data/warehouse/update/resolve') {
			if (fake.update) return json({ ...fake.update, installed: fake.records[0] });
			return json(review('1.3.0', DIGEST_2, grownPermissions, { installed: fake.records[0], growth: { network: [{ host: 'files.kelp.example', port: 443 }] } }));
		}
		if (path === '/kelp-data/warehouse/update') {
			fake.records = [{ ...record('1.3.0', DIGEST_2), permissions: grownPermissions }];
			return json(fake.records[0]);
		}
		if (path === '/kelp-data/warehouse/sign-ins') return json({ redirect_uri: '', sign_ins: [] });
		if (path === '/allowances/needs') {
			// Only a pipeline whose settings name a host needs one allowed; a GitHub pipeline names none.
			const named = typeof (body.config as Record<string, unknown> | undefined)?.host === 'string';
			const confirmed = !named || fake.posts.some((p) => p.path === '/allowances');
			return json({ needs: confirmed ? [] : [{ kind: 'host', value: 'localhost:5433' }], private_hosts_allowed: true });
		}
		if (path === '/allowances') return json({});
		return route.fulfill({ status: 404, contentType: 'application/json', body: '{"error":"not found"}' });
	});
}

function newFake(over: Partial<Fake> = {}): Fake {
	return { records: [], versions: ['1.2.0'], status, posts: [], ...over };
}

// A journey that ends on a page still loading, such as the pipeline list after a create, can leave a routed request in flight; it is not part of what the journey checks, so it is dropped rather than failing the test as it ends.
test.afterEach(async ({ page }) => {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
});

test('browse the registry, review a plugin and approve it', async ({ page }) => {
	const fake = newFake();
	await fakeCommunity(page, fake);
	await page.goto('/settings/plugins?tab=community');
	// The third-party notice heads the tab.
	await expect(page.getByTestId('community-notice').first()).toHaveText(NOTICE);

	await page.getByRole('searchbox', { name: 'Search community plugins' }).fill('kelp');
	const card = page.getByTestId('community-card').filter({ hasText: ID });
	await expect(card).toBeVisible();
	await card.click();

	const blade = page.getByTestId('community-review');
	await expect(blade.getByText('Published by kelp-data on GitHub')).toBeVisible();
	await expect(blade.getByText('Signature verified')).toBeVisible();
	await expect(blade.getByText('Connects to api.kelp.example, port 443')).toBeVisible();
	await expect(blade.getByText('What the sandbox stops')).toBeVisible();
	// The notice is said again right above the button that installs the plugin.
	await expect(blade.getByTestId('community-notice')).toHaveText(NOTICE);
	await blade.getByRole('button', { name: 'Approve and install' }).click();

	const row = page.getByTestId('community-row').filter({ hasText: ID });
	await expect(row).toBeVisible();
	await expect(row.getByText(PUBLISHED_BY)).toBeVisible();
	const approve = fake.posts.find((p) => p.path === '');
	expect(approve?.body).toMatchObject({ ref: ID, digest: DIGEST_1, permissions: basePermissions });
});

test('an update that asks for more shows only what it adds and needs approving again', async ({ page }) => {
	const fake = newFake({ records: [record('1.2.0', DIGEST_1)], versions: ['1.2.0', '1.3.0'] });
	await fakeCommunity(page, fake);
	await page.goto('/settings/plugins?tab=community');

	const row = page.getByTestId('community-row').filter({ hasText: ID });
	await expect(row.getByText('Update available')).toBeVisible();
	await row.getByRole('button', { name: 'Update to 1.3.0' }).click();

	const blade = page.getByTestId('community-review');
	await expect(blade.getByText('What this version adds').first()).toBeVisible();
	await expect(blade.getByText('Connects to files.kelp.example, port 443')).toBeVisible();
	// The diff lists only what grew, not the host the approved version could already reach.
	await expect(blade.getByText('Connects to api.kelp.example, port 443')).toHaveCount(0);
	expect(fake.posts.some((p) => p.path.endsWith('/update'))).toBe(false);
	await blade.getByRole('button', { name: 'Approve update' }).click();

	await expect(row.getByText('Update available')).toHaveCount(0);
	const update = fake.posts.find((p) => p.path.endsWith('/update'));
	expect(update?.body).toMatchObject({ digest: DIGEST_2, permissions: grownPermissions, allow_downgrade: false });
});

test('an update that asks for nothing more but carries a warning opens the review', async ({ page }) => {
	const fake = newFake({
		records: [record('1.2.0', DIGEST_1)],
		versions: ['1.2.0', '1.3.0'],
		update: review('1.3.0', DIGEST_2, basePermissions, { notices: [{ kind: 'new_publisher' }] })
	});
	await fakeCommunity(page, fake);
	await page.goto('/settings/plugins?tab=community');

	const row = page.getByTestId('community-row').filter({ hasText: ID });
	await row.getByRole('button', { name: 'Update to 1.3.0' }).click();

	const blade = page.getByTestId('community-review');
	await expect(blade.getByText('The publisher is new to the plugin registry.')).toBeVisible();
	expect(fake.posts.some((p) => p.path.endsWith('/update'))).toBe(false);
	await blade.getByRole('button', { name: 'Approve update' }).click();
	await expect(row.getByText('Update available')).toHaveCount(0);
});

test('going back to an older version says so and is asked for when approved', async ({ page }) => {
	const fake = newFake({
		records: [record('1.2.0', DIGEST_1)],
		versions: ['1.2.0', '1.3.0'],
		update: review('1.1.0', DIGEST_2, basePermissions, { notices: [{ kind: 'downgrade', value: '1.2.0' }] })
	});
	await fakeCommunity(page, fake);
	await page.goto('/settings/plugins?tab=community');

	const row = page.getByTestId('community-row').filter({ hasText: ID });
	await row.getByRole('button', { name: 'Update to 1.3.0' }).click();

	const blade = page.getByTestId('community-review');
	await expect(blade.getByText("Version 1.1.0 isn't newer than the approved 1.2.0.", { exact: false })).toBeVisible();
	expect(fake.posts.some((p) => p.path.endsWith('/update'))).toBe(false);
	await blade.getByRole('button', { name: 'Approve update' }).click();
	await expect(row.getByText('Update available')).toHaveCount(0);
	const update = fake.posts.find((p) => p.path.endsWith('/update'));
	expect(update?.body).toMatchObject({ digest: DIGEST_2, allow_downgrade: true });
});

test('the pipeline form asks once, at save time, to allow a local host', async ({ page }) => {
	const fake = newFake({ records: [record('1.2.0', DIGEST_1)] });
	await fakeCommunity(page, fake);
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		const plugin = {
			id: ID,
			name: 'Kelp warehouse',
			description: 'Catalogs the tables of a Kelp warehouse.',
			config_spec: [{ name: 'host', type: 'string', label: 'Host', description: 'Where the warehouse listens.', required: true, sensitive: false }]
		};
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), plugin] } });
	});
	await page.route('**/api/v1/ingestion/validate', (route) => route.fulfill({ json: { valid: true } }));
	const created: Record<string, unknown>[] = [];
	await page.route('**/api/v1/ingestion/schedules', async (route) => {
		if (route.request().method() !== 'POST') return route.fallback();
		created.push(JSON.parse(route.request().postData() ?? '{}'));
		await route.fulfill({ status: 201, json: {} });
	});

	// The picker says who publishes a community plugin.
	await page.goto('/pipelines/new');
	await expect(page.getByRole('listitem').filter({ hasText: 'Kelp warehouse' }).getByText(PUBLISHED_BY)).toBeVisible();

	await page.goto(`/pipelines/new?plugin=${encodeURIComponent(ID)}`);
	await page.getByRole('textbox', { name: 'Pipeline name' }).fill('kelp-local');
	await page.getByRole('button', { name: 'Continue' }).click();
	await page.getByRole('textbox', { name: 'Host' }).fill('localhost:5433');
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline' }).click();

	const confirm = page.getByTestId('allowance-confirm');
	await expect(confirm.getByText('This pipeline connects to localhost:5433. Allow?')).toBeVisible();
	expect(created).toHaveLength(0);
	await expect(page.getByTestId('allowance-confirm')).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Allow and create pipeline' }).click();

	await expect.poll(() => created.length).toBe(1);
	expect(fake.posts.find((p) => p.path === '/allowances')?.body).toEqual({ pipeline: 'kelp-local', plugin_id: ID, hosts: ['localhost:5433'], paths: [] });
	expect(created[0]).toMatchObject({ name: 'kelp-local', plugin_id: ID, config: { host: 'localhost:5433' } });
});

test('the pipeline form connects a plugin that declares the github sign-in to GitHub', async ({ page }) => {
	const githubPermissions = { network: [{ host: 'api.github.com', port: 443 }], sign_in: [{ type: 'github' }] };
	const fake = newFake({ records: [{ ...record('1.2.0', DIGEST_1), permissions: githubPermissions }] });
	await fakeCommunity(page, fake);
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		const plugin = {
			id: ID,
			name: 'Kelp warehouse',
			description: 'Catalogs the tables of a Kelp warehouse.',
			config_spec: [
				{ name: 'token', type: 'string', label: 'Access token', description: 'A GitHub token.', required: false, sensitive: true },
				{ name: 'connection', type: 'string', label: 'Connection', description: '', required: false, sensitive: true, hidden: true }
			]
		};
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), plugin] } });
	});
	await page.route('**/api/v1/integrations/github', (route) => route.fulfill({ json: { available: true, kind: 'app', can_set_up: false } }));
	// GitHub's side is a page on the console's own origin that answers the opener the way Marmot's callback does.
	const origin = new URL(process.env.MARMOT_URL ?? '').origin;
	await page.route('**/api/v1/integrations/github/connect', (route) => route.fulfill({ json: { url: `${origin}/e2e-github-callback` } }));
	await page.context().route('**/e2e-github-callback', (route) =>
		route.fulfill({
			contentType: 'text/html',
			body: `<script>window.opener.postMessage({ type: 'marmot:github-callback', code: 'code-1', state: 'state-1' }, location.origin); window.close();</script>`
		})
	);
	const redeemed: Record<string, unknown>[] = [];
	await page.route('**/api/v1/integrations/github/redeem', async (route) => {
		redeemed.push(JSON.parse(route.request().postData() ?? '{}'));
		await route.fulfill({ json: { grant: 'grant-1', installation: { id: 7, account: 'kelp-data', account_type: 'Organization' }, repositories: 2 } });
	});
	await page.route('**/api/v1/ingestion/validate', (route) => route.fulfill({ json: { valid: true } }));
	const created: Record<string, unknown>[] = [];
	await page.route('**/api/v1/ingestion/schedules', async (route) => {
		if (route.request().method() !== 'POST') return route.fallback();
		created.push(JSON.parse(route.request().postData() ?? '{}'));
		await route.fulfill({ status: 201, json: {} });
	});

	await page.goto(`/pipelines/new?plugin=${encodeURIComponent(ID)}`);
	await page.getByRole('textbox', { name: 'Pipeline name' }).fill('kelp-github');
	await page.getByRole('button', { name: 'Continue' }).click();
	// Pasting a token is still on offer next to connecting.
	await expect(page.getByRole('button', { name: 'Use an access token' })).toBeVisible();
	await page.getByRole('button', { name: 'Connect to GitHub' }).click();
	await expect(page.getByText('Connected', { exact: true })).toBeVisible();
	expect(redeemed).toEqual([{ code: 'code-1', state: 'state-1' }]);
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline' }).click();

	await expect.poll(() => created.length).toBe(1);
	// The plugin has no owner setting, so connecting sets none.
	expect(created[0]).toMatchObject({ name: 'kelp-github', plugin_id: ID, config: { connection: 'grant-1' } });
	expect((created[0].config as Record<string, unknown>).owner).toBeUndefined();
});

test('a run refused for a missing allowance is explained once, with the way to allow it', async ({ page }) => {
	const fake = newFake({ records: [record('1.2.0', DIGEST_1)] });
	await fakeCommunity(page, fake);
	const pipeline = {
		id: 'e2e-kelp-pipeline',
		mrn: 'mrn://pipeline/kelp-local',
		name: 'kelp-local',
		plugin_id: ID,
		config: { host: 'localhost:5433' },
		cron_expression: '',
		enabled: true
	};
	const run = {
		id: 'e2e-kelp-run',
		schedule_id: pipeline.id,
		pipeline_name: pipeline.name,
		source_name: 'warehouse',
		run_id: 'e2e-kelp-run',
		status: 'failed',
		error_message: 'Pipeline kelp-local needs approval to connect to localhost:5433: allow it when saving the pipeline',
		assets_created: 0,
		assets_updated: 0,
		assets_deleted: 0,
		created_by: 'admin',
		created_at: '2026-12-01T00:00:00Z'
	};
	await page.route(`**/api/v1/ingestion/schedules/${pipeline.id}`, (route) => route.fulfill({ json: pipeline }));
	await page.route('**/api/v1/ingestion/runs?*', (route) => route.fulfill({ json: { runs: [run], total: 1 } }));

	await page.goto(`/runs/${pipeline.id}`);
	const notice = page.getByTestId('community-run-needs');
	await expect(notice.getByText('Pipeline kelp-local needs approval to connect to localhost:5433')).toBeVisible();
	await expect(notice.getByRole('button', { name: 'Review and allow' })).toBeVisible();
	await expect(page.getByText('The last run of this pipeline failed.')).toHaveCount(0);
	await expect(page.getByText(/needs approval to connect to localhost:5433/)).toHaveCount(1);
});

test('turned off, the Community tab says why and names the setting', async ({ page }) => {
	const ctx = await api();
	const live = await call<{ status: { enabled: boolean } }>(ctx, 'GET', '/api/v1/plugins/community');
	await ctx.dispose();
	if (live.status.enabled) {
		// A target that turns community plugins on can't show this state from its own answer, so the fixture says they are off.
		await fakeCommunity(page, newFake({ status: { ...status, enabled: false } }));
	}
	await page.goto('/settings/plugins?tab=community');
	const off = page.getByTestId('community-disabled');
	await expect(off.getByText('Community plugins are turned off')).toBeVisible();
	await expect(off.getByText(/plugins\.community\.enabled/)).toBeVisible();
	await expect(off.getByRole('link')).toBeVisible();
});

test.describe('a viewer', () => {
	test.use({ storageState: { cookies: [], origins: [] } });

	let ctx: APIRequestContext;
	let viewer: Viewer;

	test.beforeAll(async () => {
		ctx = await api();
		viewer = await createViewer(ctx);
	});

	test.afterAll(async () => {
		await viewer?.cleanup();
		await ctx?.dispose();
	});

	test('sees the registry, is told to ask an administrator and sees no permission names', async ({ page }) => {
		await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
		await fakeCommunity(page, newFake());
		await page.goto('/settings/plugins?tab=community');

		// Said once by the registry and once by the install-by-reference form.
		await expect(page.getByText('Ask an administrator to approve community plugins.')).toHaveCount(2);
		await expect(page.getByTestId('community-card').filter({ hasText: ID })).toBeVisible();
		expect((await pageText(page)).match(permissionPattern) ?? []).toEqual([]);
	});
});
