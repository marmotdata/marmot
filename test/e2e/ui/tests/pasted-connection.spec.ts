import { test, expect, type Page } from '@playwright/test';

// A connection string pasted to Ask Marmot: its password stays in the browser, and the form for the source opens with it filled in. The plugin's settings and Marmot's answers are given here, so neither a plugin nor a model is needed.

const PASSWORD = 'Kestrel77blue';
const PASTE = `can you connect postgres://reader:${PASSWORD}@db.kelp.test:5433/shop?`;
const text = (name: string, label: string, over = {}) => ({ name, type: 'string', label, description: `${label}.`, required: false, sensitive: false, ...over });
const configSpec = [
	text('host', 'Host', { required: true }),
	text('port', 'Port', { type: 'int', default: 5432 }),
	text('user', 'User'),
	text('password', 'Password', { type: 'password', sensitive: true }),
	text('query_database', 'Database')
];

/** Everything the browser sends or keeps, looked through for the password. */
async function fake(page: Page, offers?: string) {
	const requests: string[] = [];
	page.on('request', (r) => requests.push(`${r.method()} ${r.url()} ${r.postData() ?? ''} ${JSON.stringify(r.headers())}`));
	const logged: string[] = [];
	page.on('console', (m) => logged.push(m.text()));
	const now = new Date().toISOString();
	const event = (name: string, data: unknown) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
	await page.route('**/api/v1/assistant/status', (r) => r.fulfill({ json: { available: true, model: 'Stand-in' } }));
	await page.route('**/api/v1/assistant/messages', (r) => {
		const { text } = r.request().postDataJSON() as { text: string };
		return r.fulfill({
			contentType: 'text/event-stream',
			body: event('conversation', { id: 'c1', title: 'Connect', created_at: now, updated_at: now }) + event('message', { id: 1, role: 'user', body: { text }, created_at: now }) + event('message', { id: 2, role: 'assistant', body: { text: 'Its page is ready.' }, created_at: now }) + (offers ? event('message', { id: 3, role: 'navigate', body: { path: offers, label: 'Add PostgreSQL' }, created_at: now }) : '') + event('done', {})
		});
	});
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: { id: string }[] };
		const plugin = { id: 'postgresql', name: 'PostgreSQL', description: 'Catalogs PostgreSQL.', config_spec: configSpec };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []).filter((p) => p.id !== plugin.id), plugin] } });
	});
	await page.route('**/api/v1/ingestion/**', (route) => {
		if (route.request().method() === 'GET') return route.fallback();
		return route.fulfill(/validate$/.test(route.request().url()) ? { json: { valid: true } } : { status: 201, json: { id: 'kelp-1' } });
	});
	const holds = async () => requests.concat(logged, page.url(), await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state]))).filter((s) => s.includes(PASSWORD));
	return { requests, holds };
}

async function paste(page: Page, message: string) {
	await page.goto('/');
	const box = page.getByRole('textbox', { name: /ask marmot/i }).first();
	await box.fill(message);
	await box.press('Enter');
	await expect(page.getByText('Its page is ready.')).toBeVisible();
}

for (const width of [1440, 390]) {
	test(`a pasted password goes into the form and nowhere else, ${width} px wide`, async ({ page }) => {
		await page.setViewportSize({ width, height: 844 });
		const { requests, holds } = await fake(page);
		await paste(page, PASTE);
		await expect(page.getByText('postgres://reader:…@db.kelp.test:5433/shop')).toBeVisible();
		await page.getByRole('link', { name: 'Connect db.kelp.test:5433' }).click();

		await expect(page.getByText('Filled in from what you pasted: Host, Port, User, Password and Database.')).toBeVisible();
		await expect(page.getByRole('textbox', { name: 'Host' })).toHaveValue('db.kelp.test');
		await expect(page.locator('[data-field-path="password"] input')).toHaveValue(PASSWORD);
		expect(await holds()).toEqual([]);

		await page.getByRole('button', { name: 'Check and continue' }).click();
		await page.getByRole('button', { name: 'Create pipeline' }).click();
		await expect.poll(() => requests.some((r) => r.startsWith('POST') && r.includes('/ingestion/schedules ') && r.includes(PASSWORD))).toBe(true);
		// Once it is connected the page forgets it
		await page.goBack();
		await expect(page.getByText(/The password wasn't sent/)).toHaveCount(0);
	});
}

test('a link that names another host gets nothing of what was pasted', async ({ page }) => {
	const { holds } = await fake(page, '/pipelines/new?plugin=postgresql&set.host=other.kelp.test');
	await paste(page, PASTE);
	await page.getByRole('link', { name: 'Add PostgreSQL' }).click();
	await expect(page.getByRole('textbox', { name: 'Host' })).toHaveValue('other.kelp.test');
	await expect(page.locator('[data-field-path="password"] input')).toHaveValue('');
	expect(await holds()).toEqual([]);
});

test('an ordinary question is sent as it was written', async ({ page }) => {
	const { requests } = await fake(page);
	await paste(page, 'Who owns the orders table?');
	expect(requests.some((r) => r.includes('Who owns the orders table?'))).toBe(true);
	await expect(page.getByText(/The password wasn't sent/)).toHaveCount(0);
});
