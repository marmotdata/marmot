import { expect, test, type Locator, type Page } from '@playwright/test';
import { checkA11y } from './a11y';
import { api, createViewer, pageText, permissionPattern, signIn } from './fixtures';

// What a new Marmot asks for on Home. Everything the page goes by is given here, so that a Marmot of any age can be shown as new.

type Json = Record<string, unknown>;
const found = (name: string) => ({ id: `found-${name}`, plugin_id: 'kelp', name: 'Kelp', address: `${name}.example.test`, config: { host: `${name}.example.test` }, seen: { kind: 'container', name, host: 'nas' } });
const shop = { id: 'p1', name: 'shop', plugin_id: 'kelp', created_by: 'u1', last_run_status: 'running' };
const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString();

async function fake(page: Page) {
	const state = {
		status: { available: false, reason: 'no_model' } as Json,
		pipelines: [] as Json[],
		runs: [] as Json[],
		suggestions: [] as Json[],
		models: [] as Json[],
		apps: [] as Json[],
		queries: { marmot: 0, clients: 0 },
		summary: { types: {}, providers: {} } as Json,
		sent: [] as string[]
	};
	// The browser starts as one that never opened this Marmot, and then keeps what it is told to
	await page.addInitScript(() => {
		if (sessionStorage.getItem('new')) return;
		for (const key of Object.keys(localStorage)) if (key.startsWith('marmot.home.')) localStorage.removeItem(key);
		sessionStorage.setItem('new', 'yes');
	});
	const answer = (path: string | RegExp, json: (url: URL) => unknown) =>
		page.route(path, (route) => (route.request().method() === 'GET' ? route.fulfill({ json: json(new URL(route.request().url())) }) : route.fallback()));
	await answer('**/api/v1/assistant/status', () => state.status);
	await answer('**/api/v1/assets/summary', () => state.summary);
	await answer('**/api/v1/ingestion/schedules?*', (url) => ({ schedules: url.searchParams.get('status') === 'running' ? [] : state.pipelines, total: 0 }));
	await answer('**/api/v1/ingestion/runs?*', () => ({ runs: state.runs, total: state.runs.length }));
	await answer('**/api/v1/ingestion/suggestions*', () => ({ suggestions: state.suggestions, total: state.suggestions.length }));
	await answer('**/api/v1/users/me/connected-apps', () => ({ apps: state.apps }));
	await answer('**/api/v1/users/me/recent*', () => ({ items: [] }));
	await answer('**/api/v1/assets/my-assets*', () => ({ assets: [] }));
	await answer('**/api/v1/metrics/top-assets*', () => []);
	await answer('**/api/v1/assets/stale*', () => ({ assets: [], total: 0 }));
	await answer('**/api/v1/home/needs', () => ({ rows: [], looked: [], unread: [] }));
	await answer(/\/api\/v1\/land(\?|$)/, () => ({ state: 'ready', things: 0, places: [] }));
	await answer('**/api/v1/query/history*', (url) => {
		const total = url.searchParams.get('caller') ? state.queries.marmot : state.queries.clients;
		return { queries: total ? [{ id: 'q', started_at: ago(1), completed_at: ago(1) }] : [], total };
	});
	await answer('**/api/v1/models', () => ({ models: [], managed: false }));
	await answer('**/api/v1/models/found', () => ({ models: state.models, ollama_address: 'http://localhost:11434/v1' }));
	await answer('**/api/v1/models/sensitive-data', () => ({ allowed: 'any', untraced: 'allowed', continue_on: '', chosen: true }));
	await answer('**/api/v1/plugins', () => ({ plugins: [{ id: 'kelp', name: 'Kelp', config_spec: [] }, { id: 'postgresql', name: 'PostgreSQL', config_spec: [] }] }));
	const model = { id: 'm1', name: 'stand-in', protocol: 'openai', base_url: 'http://localhost:1/v1', model: 'stand-in', context_tokens: 65536, location: 'local' };
	await page.route('**/api/v1/models/offered', (route) => route.fulfill({ json: { models: [{ id: 'stand-in', context_tokens: 65536 }], suggested: 'stand-in', base_url: model.base_url } }));
	await page.route('**/api/v1/models/suggest-location', (route) => route.fulfill({ json: { location_suggested: 'local', location_reason: '', location_reason_code: 'this_machine' } }));
	await page.route('**/api/v1/models/test', (route) => route.fulfill({ json: { ok: true, message: '', latency_ms: 1, server_context_tokens: 65536 } }));
	await page.route('**/api/v1/models', (route) => {
		if (route.request().method() !== 'POST') return route.fallback();
		state.sent.push(route.request().postData() ?? '');
		state.status = { available: true, model: 'stand-in' };
		return route.fulfill({ status: 201, json: { ...model, last_test_ok: true } });
	});
	return state;
}

const steps = (page: Page) => page.locator('mm-panel', { hasText: 'Connect an AI client' });
const open = (page: Page) => steps(page).locator('[aria-current="step"]');
const skip = (page: Page) => open(page).getByRole('button', { name: 'Skip' });
const box = (page: Page) => page.getByRole('textbox', { name: 'Ask Marmot' });

test.afterEach(async ({ page }) => {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
});

test('a new Marmot asks for one thing at a time, and every step can be skipped and gone back to', async ({ page }) => {
	await fake(page);
	await page.goto('/');
	await expect(open(page)).toHaveCount(1);
	await expect(open(page).getByRole('heading', { name: 'Connect a source' })).toBeVisible();
	await expect(steps(page).getByText('1 of 3')).toBeVisible();
	await expect(open(page).getByText('Once one is connected, Marmot works out the rest by itself.')).toBeVisible();
	await expect(page.getByText('No model connected')).toHaveCount(0);
	await expect(page.getByText(/Run a query|Add context|Invite your team/)).toHaveCount(0);
	await checkA11y(page, '/ connecting a source');

	// By keyboard, with the cursor on the next step
	await skip(page).focus();
	await page.keyboard.press('Enter');
	await expect(open(page).getByRole('heading', { name: 'Connect a model' })).toBeFocused();
	await expect(steps(page).getByText('2 of 3')).toBeVisible();
	await expect(steps(page).getByText('Skipped')).toHaveCount(1);
	await checkA11y(page, '/ connecting a model');
	await steps(page).getByRole('button', { name: 'Connect a source' }).click();
	await expect(open(page).getByRole('heading', { name: 'Connect a source' })).toBeFocused();
	await skip(page).click();
	await skip(page).click();
	await expect(open(page).getByRole('heading', { name: 'Connect an AI client' })).toBeFocused();
	await expect(open(page).getByText(/claude mcp add --transport http marmot .*\/api\/v1\/mcp/)).toBeVisible();
	await checkA11y(page, '/ connecting a client');
	await skip(page).click();

	await expect(steps(page)).toHaveCount(0);
	await expect(page.getByText('Nothing is connected yet.')).toBeVisible();
	await expect(page.getByRole('link', { name: 'Connect a source' })).toHaveAttribute('href', '/pipelines/new');
	await expect(page.getByText('To ask questions here, Marmot needs a model.')).toBeVisible();
	await expect(page.getByRole('link', { name: 'Connect a model' })).toBeVisible();
	await expect(page.getByText('Connect an AI client')).toHaveCount(0);
	await checkA11y(page, '/ with every step skipped');
	await page.reload();
	await expect(page.getByText('To ask questions here, Marmot needs a model.')).toBeVisible();
	await expect(steps(page)).toHaveCount(0);
});

test('somebody who goes away comes back to the same step', async ({ page }) => {
	await fake(page);
	await page.goto('/');
	await skip(page).click();
	await expect(open(page).getByRole('heading', { name: 'Connect a model' })).toBeVisible();
	await page.getByRole('link', { name: 'Glossary', exact: true }).click();
	await expect(page).toHaveURL(/\/glossary/);
	await page.getByRole('link', { name: 'Home', exact: true }).click();
	await expect(open(page).getByRole('heading', { name: 'Connect a model' })).toBeVisible();
	await page.reload();
	await expect(open(page).getByRole('heading', { name: 'Connect a model' })).toBeVisible();
});

test('the source step leads with what was found, and without it takes an address or a name', async ({ page }) => {
	const state = await fake(page);
	state.suggestions = [found('kelp-db')];
	await page.goto('/');
	await expect(open(page).locator('mm-list-item', { hasText: 'kelp-db' })).toBeVisible();
	await expect(open(page).getByRole('searchbox')).toHaveCount(0);
	await expect(open(page).getByRole('link', { name: 'Connect another source' })).toBeVisible();

	state.suggestions = [];
	await page.reload();
	const field = open(page).getByRole('searchbox');
	await field.fill('postgres://reader:Kestrel77blue@db.kelp.test:5433/shop');
	await expect(open(page).getByRole('button', { name: 'Connect db.kelp.test:5433' })).toBeVisible();
	expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, location.href]))).not.toContain('Kestrel77blue');
	await field.fill('postgres');
	await expect(open(page).getByRole('link', { name: 'PostgreSQL' })).toHaveAttribute('href', '/pipelines/new?plugin=postgresql');
	await expect(open(page).getByRole('link', { name: 'See all sources' })).toHaveAttribute('href', '/pipelines/new');
});

test('the Docker that Marmot was given is no source yet, and a source that failed is said to have', async ({ page }) => {
	const state = await fake(page);
	state.pipelines = [{ id: 'd1', name: 'Docker on this machine', plugin_id: 'docker', last_run_status: 'succeeded' }];
	state.summary = { types: { Container: { count: 9 } }, providers: { Docker: 9 } };
	state.suggestions = [found('kelp-db')];
	await page.goto('/');
	await expect(open(page).locator('mm-list-item', { hasText: 'kelp-db' })).toBeVisible();

	state.pipelines = [{ ...shop, last_run_status: 'failed' }];
	state.summary = { types: {}, providers: {} };
	await page.reload();
	await expect(open(page).getByText("shop couldn't be read.")).toBeVisible();
	await expect(open(page).getByRole('link', { name: 'See why' })).toHaveAttribute('href', '/runs/p1');
});

test('a model that runs on the machine is connected with one press', async ({ page }) => {
	const state = await fake(page);
	state.pipelines = [shop];
	state.models = [{ service: 'Ollama', base_url: 'http://localhost:1/v1', model: 'stand-in', context_tokens: 65536, here: true }];
	await page.goto('/');
	await expect(steps(page).getByText('2 of 3')).toBeVisible();
	await open(page).getByRole('button', { name: /^Use stand-in on/ }).click();
	await expect(open(page).getByRole('heading', { name: 'Connect an AI client' })).toBeFocused();
	expect(state.sent).toHaveLength(1);
	await skip(page).click();
	await expect(box(page)).toBeFocused();
	await expect(steps(page)).toHaveCount(0);
});

test('a key goes through the dialog of Settings and stays nowhere', async ({ page }) => {
	const state = await fake(page);
	state.pipelines = [shop];
	await page.goto('/');
	await open(page).getByRole('button', { name: 'Connect a model' }).click();
	await expect(page.getByRole('dialog', { name: 'Add model' })).toBeVisible();
	await page.getByRole('textbox', { name: /^API key/ }).fill('kestrel-key-77');
	await page.getByRole('textbox', { name: /address/i }).fill('http://localhost:1/v1');
	await page.keyboard.press('Tab');
	await page.getByRole('button', { name: 'Add model' }).click();
	await expect(open(page).getByRole('heading', { name: 'Connect an AI client' })).toBeVisible();
	expect(state.sent.join()).toContain('kestrel-key-77');
	expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, location.href]))).not.toContain('kestrel-key-77');
});

test('a client that signs in meanwhile ends the setup by itself, and the command line does not', async ({ page }) => {
	const state = await fake(page);
	state.pipelines = [shop];
	await page.goto('/');
	await skip(page).click();
	await expect(open(page).getByRole('heading', { name: 'Connect an AI client' })).toBeVisible();
	state.apps = [{ client_id: 'c0', client_name: 'marmot-cli' }];
	await page.waitForResponse('**/users/me/connected-apps');
	await page.waitForResponse('**/users/me/connected-apps');
	await expect(open(page)).toBeVisible();
	state.apps.push({ client_id: 'c1', client_name: 'Claude Code' });
	await expect(steps(page)).toHaveCount(0);
});

test('a Marmot that has its source and model asks nothing, then or later', async ({ page }) => {
	const state = await fake(page);
	state.pipelines = [{ id: 'c', name: 'shop', plugin_id: 'kelp', managed_by: 'config' }];
	state.status = { available: true, model: 'stand-in' };
	await page.goto('/');
	await expect(box(page)).toBeVisible();
	await expect(steps(page)).toHaveCount(0);
	state.pipelines = [];
	await page.reload();
	await expect(page.getByText('Nothing is connected yet.')).toBeVisible();
	await expect(steps(page)).toHaveCount(0);
});

test('what is being read is told in the numbers of the run', async ({ page }) => {
	const state = await fake(page);
	state.pipelines = [shop];
	const run = { id: 'r1', schedule_id: 'p1', pipeline_name: 'shop', status: 'running', created_at: ago(9) };
	state.runs = [{ ...run, extracting_at: ago(5) }];
	await page.goto('/');
	const said = page.locator('.working');
	await expect(said).toHaveText('Reading shop.');
	state.summary = { types: { Table: { count: 1204 } }, providers: { Kelp: 1204 } };
	state.runs = [{ ...run, extracting_at: ago(5), writing_at: ago(1) }];
	await expect(said).toHaveText('Writing down what is in shop. 1,204 things in Marmot so far.');
	state.runs = [{ ...run, status: 'succeeded', finished_at: ago(1), assets_created: 1204, lineage_created: 1 }];
	await expect(said).toHaveText('shop is read: 1,204 things found. 1 link between them.');
	state.queries.marmot = 17;
	await expect(said).toContainText('Now counting what is in its tables: 17 queries so far.');
	await checkA11y(page, '/ while Marmot works things out');
	// A read that nobody waited for says nothing
	state.runs = [{ ...run, status: 'succeeded', finished_at: ago(3600), assets_created: 1204 }];
	await expect(said).toHaveCount(0);
});

test('without a model the map stands at the top under the greeting, and one line under it says what a model is for', async ({ page }) => {
	const state = await fake(page);
	state.pipelines = [{ ...shop, last_run_status: 'succeeded' }];
	state.summary = { types: { Table: { count: 40 } }, providers: { Kelp: 40 } };
	const place = (id: string, name: string) => ({ id, name, why: 'schema', mrn: `mrn://asset/schema/kelp/${id}`, things: 20, uses: 0, used_by: 0, changed: 0, queries: 0, failed: 0 });
	await page.route(/\/api\/v1\/land(\?|$)/, (route) => route.fulfill({ json: { state: 'ready', things: 40, places: [place('a', 'orders'), place('b', 'people')], roads: [], reads: {} } }));
	await page.goto('/');
	await skip(page).click();
	await skip(page).click();
	const map = page.getByRole('region', { name: 'What Marmot knows' });
	const line = page.getByText('To ask questions here, Marmot needs a model.');
	await expect(line).toBeVisible();
	await expect(map).toBeVisible();
	await expect(page.getByText('No model connected')).toHaveCount(0);
	const at = async (l: Locator) => (await l.boundingBox())!;
	const greeting = await at(page.getByRole('heading', { level: 1 }));
	// Only what waits for the person, one line here, stands between
	expect((await at(map)).y - (greeting.y + greeting.height)).toBeLessThan(140);
	expect((await at(line)).y).toBeGreaterThan((await at(map)).y);
	await expect(page.getByRole('link', { name: 'Connect a model' })).toHaveAttribute('href', '/settings/models');
	await checkA11y(page, '/ with a map and no model');
});

test('nothing is asked of somebody who may not do it', async ({ browser }) => {
	const ctx = await api();
	const viewer = await createViewer(ctx);
	const context = await browser.newContext({ storageState: { cookies: [], origins: [] } });
	const page = await context.newPage();
	try {
		await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
		await fake(page);
		await page.goto('/');
		await expect(page.getByText('Questions can be asked here once an administrator has set up a model.')).toBeVisible();
		await expect(page.getByText(/Ask an administrator to connect a source/)).toBeVisible();
		await expect(steps(page)).toHaveCount(0);
		await expect(page.getByRole('link', { name: /Connect a (source|model)/ })).toHaveCount(0);
		expect((await pageText(page)).match(permissionPattern) ?? []).toEqual([]);
		await checkA11y(page, '/ of an empty Marmot for a viewer');
	} finally {
		await context.close();
		await viewer.cleanup();
		await ctx.dispose();
	}
});

test('every step fits a phone', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	const state = await fake(page);
	state.suggestions = [found('a-database-with-quite-a-long-name-in-production')];
	await page.goto('/');
	for (const title of ['Connect a source', 'Connect a model', 'Connect an AI client']) {
		await expect(open(page).getByRole('heading', { name: title })).toBeVisible();
		expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
		await skip(page).click();
	}
});
