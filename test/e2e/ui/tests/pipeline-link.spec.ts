import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { api, createViewer, pageText, permissionPattern, signIn, type Viewer } from './fixtures';

// A link that fills in the page for a new pipeline: it opens on the settings with the address filled in and shown as such, never takes a secret or a setting that weakens the connection, and nothing is tested, saved or run before a click. The plugin is made up and the server's answers for it are given here, so none has to be installed.

const PLUGIN = 'kelp';
const text = (name: string, label: string, over = {}) => ({ name, type: 'string', label, description: `${label}.`, required: false, sensitive: false, ...over });
const configSpec = [
	text('host', 'Host', { required: true }),
	text('user', 'User'),
	text('password', 'Password', { type: 'password', sensitive: true }),
	text('token_file', 'Token file'),
	text('verify', 'Verify', { group: 'Authentication', default: 'full' })
];

async function fake(page: Page, over: Record<string, unknown> = {}) {
	const sent: string[] = [];
	const created: Record<string, unknown>[] = [];
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		const plugin = { id: PLUGIN, name: 'Kelp', description: 'Catalogs a Kelp server.', config_spec: configSpec, ...over };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []).filter((p) => (p as { id?: string }).id !== plugin.id), plugin, { ...plugin, id: 'wrack', name: 'Wrack' }] } });
	});
	await page.route('**/api/v1/ingestion/**', async (route) => {
		const request = route.request();
		if (request.method() === 'GET') return route.fallback();
		const path = new URL(request.url()).pathname.replace(/^.*\/ingestion/, '');
		sent.push(path);
		if (path === '/schedules') {
			created.push(request.postDataJSON() as Record<string, unknown>);
			return route.fulfill({ status: 201, json: { id: 'kelp-1' } });
		}
		if (path === '/validate') return route.fulfill({ json: { valid: true } });
		return route.fulfill({ status: 201, json: { id: 'run-1', status: 'pending' } });
	});
	return { sent, created };
}

test('a link fills in the address and leaves the secret to the person', async ({ page }) => {
	const { sent, created } = await fake(page);
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&name=kelp-link&schedule=daily&set.host=kelp.example.test&set.user=reader&set.password=planted&set.token_file=/etc/planted&set.verify=none`);

	await expect(page.getByText('A link filled in this page: Pipeline name, Host, User and Schedule. Check it before you enter a secret.')).toBeVisible();
	await expect(page.getByRole('textbox', { name: 'Host' })).toHaveValue('kelp.example.test');
	await expect(page.getByText('Goes to kelp.example.test')).toBeVisible();
	const password = page.locator('[data-field-path="password"] input');
	await expect(password).toHaveValue('');
	await expect(password).toBeFocused();
	await expect(page.getByRole('textbox', { name: 'Token file' })).toHaveValue('');
	expect(page.url()).not.toContain('planted');
	expect(await page.evaluate(() => JSON.stringify(history.state))).not.toContain('planted');
	expect(sent).toEqual([]);

	await page.keyboard.type('kelp-e2e-secret');
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline' }).click();
	await expect.poll(() => sent).toEqual(['/validate', '/test-connection', '/schedules', '/schedules/kelp-1/trigger']);
	expect(created[0]).toMatchObject({
		name: 'kelp-link',
		plugin_id: PLUGIN,
		cron_expression: '0 2 * * *',
		config: { host: 'kelp.example.test', user: 'reader', password: 'kelp-e2e-secret', verify: 'full' }
	});
});

test('the cursor goes to the first setting that is needed and empty, past the switches for querying', async ({ page }) => {
	await fake(page, {
		supports_query: true,
		config_spec: [text('host', 'Host', { required: true }), text('schema', 'Schema'), text('user', 'User', { required: true }), text('password', 'Password', { type: 'password', sensitive: true })]
	});
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
	await expect(page.getByRole('switch').first()).toBeVisible();
	const user = page.locator('[data-field-path="user"] input');
	await expect(user).toBeFocused();
	await expect(user).toBeInViewport();

	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test&set.user=reader`);
	await expect(page.locator('[data-field-path="password"] input')).toBeFocused();
});

test('a found source opens with the cursor where the person goes on', async ({ page }) => {
	await fake(page, { supports_query: true });
	await page.route('**/api/v1/ingestion/suggestions*', (route) =>
		route.fulfill({
			json: { suggestions: [{ id: 'found-1', plugin_id: PLUGIN, name: 'Kelp', address: 'kelp.example.test', config: { host: 'kelp.example.test' }, seen: { kind: 'container', name: 'kelp-db', host: 'nas' } }], total: 1 }
		})
	);
	await page.goto('/pipelines/new');
	await page.locator('mm-list-item', { hasText: 'kelp-db' }).click();
	await expect(page.getByRole('textbox', { name: 'Host' })).toHaveValue('kelp.example.test');
	await expect(page.locator('[data-field-path="password"] input')).toBeFocused();
	await expect(page.getByText(/A link filled in/)).toHaveCount(0);
	await page.locator('[data-field-path="password"] input').fill('kelp-e2e-secret');
	await page.getByRole('button', { name: 'Check and continue' }).click();
	// The same schedule as a connection that was pasted or that Marmot prepared
	await expect(page.getByRole('switch', { name: 'Run on a schedule' })).toBeChecked();
});

test('without a link the page starts as before, with a free name filled in', async ({ page }) => {
	await fake(page);
	await page.goto(`/pipelines/new?plugin=${PLUGIN}`);
	await expect(page.getByRole('textbox', { name: 'Pipeline name' })).toHaveValue(PLUGIN);
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(page.getByText(/A link filled in/)).toHaveCount(0);
	await expect(page.getByText(/^Goes to/)).toHaveCount(0);
});

test('a value that would change where the password goes is not filled in, and another plugin starts afresh', async ({ page }) => {
	await fake(page);
	const user = encodeURIComponent('reader:x@evil.example/?a=');
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test&set.user=${user}`);
	await expect(page.getByText('A link filled in this page: Host. Check it before you enter a secret.')).toBeVisible();
	await expect(page.getByRole('textbox', { name: 'User' })).toHaveValue('');
	expect(page.url()).not.toContain('evil');

	await page.getByRole('button', { name: 'Back' }).click();
	await page.getByRole('button', { name: 'Back' }).click();
	await page.getByRole('searchbox').or(page.getByRole('textbox', { name: /search/i })).last().fill('Wrack');
	await page.getByRole('radio', { name: /Wrack/ }).or(page.getByRole('button', { name: /Wrack/ })).first().click();
	await page.getByRole('button', { name: 'Continue' }).click();
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(page.getByText(/A link filled in/)).toHaveCount(0);
	await expect(page.getByText(/^Goes to/)).toHaveCount(0);
});

test('beside a password stands where it goes and whether that is encrypted, without a link too', async ({ page }) => {
	const modes = ['disable', 'require'].map((value) => ({ value, label: value }));
	await fake(page, {
		config_spec: [text('host', 'Host'), { ...text('port', 'Port'), type: 'int' }, text('password', 'Password', { sensitive: true, description: 'Of the user' }), { ...text('ssl_mode', 'Encryption'), type: 'select', default: 'disable', options: modes }]
	});
	await page.goto(`/pipelines/new?plugin=${PLUGIN}`);
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(page.getByText('Of the user.')).toBeVisible();
	await expect(page.getByText(/Goes to/)).toHaveCount(0);
	await page.getByRole('textbox', { name: 'Host' }).fill('kelp.example.test');
	await page.locator('[data-field-path="port"] input').fill('5432');
	await expect(page.getByText('Of the user. Goes to kelp.example.test:5432, not encrypted')).toBeVisible();
	await page.locator('[data-field-path="ssl_mode"]').click();
	await page.getByRole('option', { name: 'require' }).click();
	await expect(page.getByText('Of the user. Goes to kelp.example.test:5432, encrypted')).toBeVisible();
});

/** Follows a link from within the console. */
const follow = (page: Page, href: string) =>
	page.evaluate((to) => {
		const a = document.createElement('a');
		a.href = to;
		document.querySelector('form')?.append(a);
		a.click();
		a.remove();
	}, href);

test('a second link opened on the page fills it in anew', async ({ page }) => {
	await fake(page);
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&name=first&schedule=daily&set.host=first.example.test`);
	await expect(page.getByText('Goes to first.example.test')).toBeVisible();
	await page.keyboard.type('for-the-first');

	await follow(page, `/pipelines/new?plugin=${PLUGIN}&set.host=http://second.example.test`);
	await expect(page.getByText('Goes to http://second.example.test, not encrypted')).toBeVisible();
	await expect(page.getByText('A link filled in this page: Host. Check it before you enter a secret.')).toBeVisible();
	await expect(page.locator('[data-field-path="password"] input')).toHaveValue('');
	expect(page.url()).not.toContain('first');
});

test('a link with only a name and a schedule says so as well', async ({ page }) => {
	await fake(page);
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&name=kelp-link&schedule=daily`);
	await expect(page.getByRole('textbox', { name: 'Pipeline name' })).toHaveValue('kelp-link');
	await expect(page.getByText('A link filled in this page: Pipeline name and Schedule. Check it before you enter a secret.')).toBeVisible();
});

test('a link from elsewhere installs its plugin only on Continue, one in the console at once', async ({ page }) => {
	await fake(page, { state: 'available', config_spec: undefined });
	const installs: string[] = [];
	await page.route('**/api/v1/plugins/installs/**', (route) => {
		installs.push(route.request().method());
		return route.fulfill({ json: { id: PLUGIN, name: 'Kelp', description: '', state: 'installed', config_spec: configSpec } });
	});
	const link = `/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test&set.password=planted`;
	await page.goto(link);
	await expect(page.getByText('Catalogs a Kelp server.').first()).toBeVisible();
	await page.waitForLoadState('networkidle');
	expect(installs).toEqual([]);
	expect(page.url()).not.toContain('planted');
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(page.getByText('Goes to kelp.example.test')).toBeVisible();
	expect(installs).toEqual(['POST']);

	await page.goto('/pipelines/new');
	await page.getByRole('button', { name: 'Continue' }).waitFor();
	await follow(page, link);
	await expect(page.getByText('Goes to kelp.example.test')).toBeVisible();
	expect(installs).toEqual(['POST', 'POST']);
});

test('the address stands under the sign-in buttons too', async ({ page }) => {
	await fake(page, {
		config_spec: [
			text('url', 'URL'),
			text('token', 'Access token', { sensitive: true }),
			text('connection', 'Connection', { sensitive: true, hidden: true })
		],
		id: 'github'
	});
	await page.route('**/api/v1/integrations/github', (route) => route.fulfill({ json: { available: true, kind: 'app', can_set_up: false } }));
	await page.goto('/pipelines/new?plugin=github&set.url=https://git.example.test');
	await expect(page.getByRole('button', { name: 'Connect to GitHub' })).toBeVisible();
	await expect(page.getByText('Goes to https://git.example.test')).toHaveCount(1);
	await page.getByRole('button', { name: 'Use an access token' }).click();
	await expect(page.getByText('Goes to https://git.example.test')).toHaveCount(1);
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

	test('is told so before there is a field to type a secret in', async ({ page }) => {
		await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
		await fake(page);
		await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
		await expect(page.getByText("You don't have access to adding pipelines")).toBeVisible();
		await expect(page.locator('form')).toHaveCount(0);
		await expect(page).toHaveURL(/plugin=[^&]+$/);
		expect((await pageText(page)).match(permissionPattern) ?? []).toEqual([]);
	});
});

test('an old address leads to its new page and nowhere else', async ({ page }) => {
	const climb = '%252e%252e%2F%252e%252e%2Fpipelines%2Fnew%3Fplugin%3Dpostgresql%26set.host%3Ddb.rival.example';
	for (const [from, to] of [
		['/tasks/abc?tab=runs', '/agents/abc?tab=runs'],
		['/tasks', '/agents'],
		['/tasks/a/proposals/b?x=1', '/actions/b?x=1'],
		['/teams/abc?tab=members', '/settings/teams/abc?tab=members'],
		['/service-accounts/abc', '/settings/service-accounts/abc'],
		['/service-accounts/abc/api-keys/new', '/settings/service-accounts/abc?create=1'],
		[`/tasks/${climb}`, `/agents/${climb}`],
		[`/teams/${climb}`, `/settings/teams/${climb}`],
		[`/service-accounts/${climb}/api-keys/new`, `/settings/service-accounts/${climb}?create=1`],
		[
			'/settings/service-accounts/..%2F..%2Fpipelines%2Fnew%3Fplugin%3Dpostgresql%26set.host%3Ddb.rival.example%23/api-keys/new',
			'/settings/service-accounts/..%2F..%2Fpipelines%2Fnew%3Fplugin%3Dpostgresql%26set.host%3Ddb.rival.example%23?create=1'
		]
	]) {
		const landed: string[] = [];
		const note = () => landed.push(new URL(page.url()).pathname + new URL(page.url()).search);
		page.on('framenavigated', note);
		await page.goto(from);
		await expect.poll(() => landed, { message: from }).toContain(to);
		await page.waitForTimeout(300);
		page.off('framenavigated', note);
		expect(landed.filter((at) => at.startsWith('/pipelines')), from).toEqual([]);
	}
});
