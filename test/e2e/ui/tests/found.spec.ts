import { test, expect, type Page } from '@playwright/test';

// What Marmot found and nobody has connected stands where people go to add a source. The plugins and what was found are given here, so neither a plugin nor a Docker host is needed.

const configSpec = [
	{ name: 'host', type: 'string', label: 'Host', description: 'Host.', required: true, sensitive: false },
	{ name: 'password', type: 'password', label: 'Password', description: 'Password.', required: false, sensitive: true }
];
const kelp = (name: string) => ({ id: `found-${name}`, plugin_id: 'kelp', name: 'Kelp', address: `${name}.example.test`, config: { host: `${name}.example.test` }, seen: { kind: 'container', name, host: 'nas' } });

async function fake(page: Page, names: string[], running: object[] = []) {
	const state = { names, running };
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), { id: 'kelp', name: 'Kelp', description: 'Catalogs a Kelp server.', category: 'database', config_spec: configSpec }] } });
	});
	await page.route('**/api/v1/ingestion/suggestions*', (route) => route.fulfill({ json: { suggestions: state.names.map(kelp).slice(0, Number(new URL(route.request().url()).searchParams.get('limit'))), total: state.names.length } }));
	await page.route('**/api/v1/ingestion/schedules?status=running*', (route) => route.fulfill({ json: { schedules: state.running, total: state.running.length } }));
	return state;
}

test.afterEach(async ({ page }) => {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
});

test('Add plugin shows what was found, moves only the page and opens the form on what is picked', async ({ page }) => {
	await page.setViewportSize({ width: 1360, height: 860 });
	await fake(page, ['kelp-db', 'kelp-two']);
	await page.goto('/runs');
	const row = page.locator('mm-list-item', { hasText: 'kelp-db' });
	await expect(row).toHaveCount(1);
	await page.getByRole('button', { name: 'Add plugin' }).click();
	await page.waitForTimeout(1000);
	await expect(row).toBeInViewport();
	await expect(page.getByRole('button', { name: /^Account menu for / })).toBeInViewport({ ratio: 1 });
	expect(await page.evaluate(() => [document.querySelector('mm-app-shell')!.scrollTop, document.scrollingElement!.scrollTop])).toEqual([0, 0]);

	await row.click();
	await expect(page.getByRole('textbox', { name: 'Host' })).toHaveValue('kelp-db.example.test');
	await expect(page.locator('[data-field-path="password"] input')).toBeFocused();
	await expect(page.getByText(/A link filled in/)).toHaveCount(0);
	await page.goBack();
	await expect(page.getByRole('heading', { name: 'Plugins', level: 1 })).toBeVisible();
});

test('Home says what was found, and nothing once there is nothing', async ({ page }) => {
	const state = await fake(page, ['kelp-db', 'kelp-two', 'kelp-three']);
	// A source is connected already and no model is, so the setup stands at its second step
	await page.route('**/api/v1/assets/summary', (r) => r.fulfill({ json: { types: { Table: { count: 3 } }, providers: { PostgreSQL: 3 } } }));
	await page.route('**/api/v1/assistant/status', (r) => r.fulfill({ json: { available: false, reason: 'no_model' } }));
	await page.addInitScript(() => {
		if (sessionStorage.getItem('new')) return;
		for (const key of Object.keys(localStorage)) if (key.startsWith('marmot.home.')) localStorage.removeItem(key);
		sessionStorage.setItem('new', 'yes');
	});
	await page.goto('/');
	await expect(page.getByText('Found, not connected: kelp-db and 2 more')).toBeVisible();
	state.names = ['kelp-db'];
	await page.reload();
	await expect(page.getByText('Found, not connected: kelp-db', { exact: true })).toBeVisible();
	// Once the setup is over it stands under what needs attention
	await expect(page.getByText('Set up Marmot')).toBeVisible();
	await page.getByRole('button', { name: 'Skip' }).click();
	await expect(page.getByRole('heading', { name: 'Connect an AI client' })).toBeVisible();
	await page.getByRole('button', { name: 'Skip' }).click();
	await expect(page.getByText('Set up Marmot')).toHaveCount(0);
	await expect(page.getByRole('link', { name: 'Found, not connected: kelp-db' })).toBeVisible();
	state.names = [];
	await page.reload();
	await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
	await expect(page.locator('mm-panel[loading]')).toHaveCount(0);
	await expect(page.getByText(/Found, not connected/)).toHaveCount(0);
});

test('ignoring by keyboard goes on to the next row, with Undo one Tab away', async ({ page }) => {
	const names = ['kelp-db', 'kelp-two', 'kelp-three', 'kelp-four'];
	const state = await fake(page, names);
	await page.route('**/api/v1/ingestion/suggestions/**', (route) => {
		const [, name, restore] = /found-([\w-]+)(\/restore)?$/.exec(route.request().url())!;
		state.names = names.filter((n) => (n === name ? !!restore : state.names.includes(n)));
		return route.fulfill({ status: 204 });
	});
	await page.goto('/runs');
	const actions = (name: string) => page.locator(`mm-menu-button[data-found="found-${name}"]`);
	const undo = page.getByRole('button', { name: 'Undo' });
	const ignore = async (name: string) => {
		await expect(actions(name)).toBeFocused();
		await page.keyboard.press('Enter');
		await expect(page.getByRole('menuitem', { name: 'Ignore' })).toBeFocused();
		await page.keyboard.press('Enter');
		await expect(actions(name)).toHaveCount(0);
	};
	await actions('kelp-two').focus();
	await ignore('kelp-two');
	await expect(actions('kelp-three')).toBeFocused();
	await page.keyboard.press('Tab');
	await expect(undo).toBeFocused();
	await expect(undo).toBeInViewport({ ratio: 1 });
	// It would have gone after 8 seconds
	await page.waitForTimeout(9000);
	await expect(undo).toBeFocused();
	await page.keyboard.press('Enter');
	await expect(actions('kelp-two')).toBeVisible();
	await expect(actions('kelp-three')).toBeFocused();

	// The last row goes back to the one before it, and with none left Undo has the focus
	state.names = ['kelp-db', 'kelp-two'];
	await page.reload();
	await actions('kelp-two').focus();
	await ignore('kelp-two');
	await ignore('kelp-db');
	await expect(undo).toBeFocused();
	await page.keyboard.press('Enter');
	await expect(actions('kelp-db')).toBeVisible();
});

test('while the first run of Docker is under way the list says so, and fills itself', async ({ page }) => {
	const state = await fake(page, [], [{ id: 'd1', name: 'Docker here', plugin_id: 'docker', asset_count: 0 }]);
	await page.goto('/pipelines/new');
	const line = page.getByText('Marmot is still reading Docker here. What it finds will show here.');
	await expect(line).toBeVisible();
	state.names = ['kelp-db'];
	state.running = [];
	await expect(page.locator('mm-list-item', { hasText: 'kelp-db' })).toBeVisible();
	await expect(line).toHaveCount(0);

	// A later run adds nothing that has to be waited for
	state.names = [];
	state.running = [{ id: 'd1', name: 'Docker here', plugin_id: 'docker', asset_count: 40 }];
	await page.reload();
	await expect(page.locator('mm-list-item', { hasText: 'Kelp' })).toBeVisible();
	await expect(line).toHaveCount(0);
});

test('a change asks for a reload only where it shows', async ({ page }) => {
	const now = new Date().toISOString();
	const event = (name: string, data: unknown) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
	await page.route('**/api/v1/assistant/status', (r) => r.fulfill({ json: { available: true, model: 'Stand-in' } }));
	let id = 0;
	await page.route('**/api/v1/assistant/messages', (r) => {
		const action = { id: `a${++id}`, conversation_id: 'c1', operation: 'postGlossary', method: 'POST', path: '/api/v1/glossary/', body: { name: 'Kelp' }, summary: 'Create a term', reason: '', destructive: false, status: 'done', created_at: now, expires_at: now };
		return r.fulfill({
			contentType: 'text/event-stream',
			body: event('conversation', { id: 'c1', title: 'Term', created_at: now, updated_at: now }) + event('message', { id: ++id, role: 'user', body: { text: 'add kelp' }, created_at: now }) + event('action', action) + event('message', { id: ++id, role: 'assistant', body: { text: 'Added it.' }, created_at: now }) + event('done', {})
		});
	});
	const notice = page.getByText('Marmot changed something. Reload the page to see it.');
	for (const [path, shows] of [['/runs', 0], ['/glossary', 1]] as const) {
		await page.goto(path);
		await page.evaluate(() => sessionStorage.clear());
		await page.reload();
		await page.getByRole('button', { name: 'Ask Marmot' }).first().click();
		const box = page.getByPlaceholder(/^Ask a question, or/);
		await box.fill('add kelp');
		await box.press('Enter');
		await expect(page.getByText('Added it.')).toBeVisible();
		await expect(notice).toHaveCount(shows);
	}
	// The next page has read the change
	await page.getByRole('link', { name: 'Plugins', exact: true }).click();
	await expect(page.getByRole('button', { name: 'Add plugin' })).toBeVisible();
	await expect(notice).toHaveCount(0);
});

test('the drawer on Home opens the form on what is picked, and leaves ignoring to the page', async ({ page }) => {
	await fake(page, ['kelp-db', 'kelp-two']);
	await page.goto('/');
	await page.getByRole('button', { name: 'Connect to Marmot' }).click();
	await page.getByRole('tab', { name: 'Source' }).click();
	const row = page.locator('mm-drawer mm-list-item', { hasText: 'kelp-db' });
	await expect(row).toBeVisible();
	await expect(row.locator('mm-menu-button')).toHaveCount(0);
	await row.click();
	await expect(page.getByRole('textbox', { name: 'Host' })).toHaveValue('kelp-db.example.test');
	await expect(page.locator('mm-drawer')).toHaveCount(0);
});

for (const path of ['/runs', '/pipelines/new']) {
	test(`what is ignored comes back with Undo, on ${path}`, async ({ page }) => {
		const state = await fake(page, ['kelp-db', 'kelp-two']);
		const calls: string[] = [];
		await page.route('**/api/v1/ingestion/suggestions/**', (route) => {
			calls.push(`${route.request().method()} ${new URL(route.request().url()).pathname}`);
			const back = route.request().url().endsWith('/restore');
			state.names = back ? ['kelp-db', 'kelp-two'] : ['kelp-two'];
			return route.fulfill({ status: 204 });
		});
		await page.goto(path);
		const row = page.locator('mm-list-item', { hasText: 'kelp-db' });
		await expect(row).toBeVisible();
		await row.locator('mm-menu-button').click();
		await page.getByRole('menuitem', { name: 'Ignore' }).click();
		await expect(row).toHaveCount(0);
		await expect(page.locator('mm-list-item', { hasText: 'kelp-two' })).toBeVisible();
		await page.getByRole('button', { name: 'Undo' }).click();
		await expect(row).toBeVisible();
		await expect(page).toHaveURL(new RegExp(`${path}$`));
		expect(calls).toEqual(['DELETE /api/v1/ingestion/suggestions/found-kelp-db', 'POST /api/v1/ingestion/suggestions/found-kelp-db/restore']);
	});
}
