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

test.afterEach(async ({ page }) => {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
});

/** Opens the home page with no conversation to go on with, as the server knows none of those made up here. */
async function newVisit(page: Page) {
	await page.goto('/');
	if (!(await page.evaluate(() => sessionStorage.length))) return;
	await page.evaluate(() => sessionStorage.clear());
	await page.reload();
}

/** Everything the browser sends or keeps, looked through for the password. */
async function fake(page: Page, { offers, plugin, refused, silent }: { offers?: string; plugin?: object; refused?: number; silent?: boolean } = {}) {
	// On a new Marmot its setup stands where the question box will be
	await page.addInitScript(() => localStorage.setItem('marmot.home.setup-hidden', '1'));
	const requests: string[] = [];
	page.on('request', (r) => requests.push(`${r.method()} ${r.url()} ${r.postData() ?? ''} ${JSON.stringify(r.headers())}`));
	const logged: string[] = [];
	page.on('console', (m) => logged.push(m.text()));
	const now = new Date().toISOString();
	const event = (name: string, data: unknown) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
	await page.route('**/api/v1/assistant/status', (r) => r.fulfill({ json: { available: true, model: 'Stand-in' } }));
	let id = 0;
	await page.route('**/api/v1/assistant/messages', (r) => {
		const { text } = r.request().postDataJSON() as { text: string };
		if (refused) return r.fulfill({ status: refused, json: { error: 'refused' } });
		return r.fulfill({
			contentType: 'text/event-stream',
			body: event('conversation', { id: 'c1', title: 'Connect', created_at: now, updated_at: now }) + event('message', { id: ++id, role: 'user', body: { text }, created_at: now }) + (silent ? event('message', { id: ++id, role: 'error', body: { code: 'model_failed' }, created_at: now }) : event('message', { id: ++id, role: 'assistant', body: { text: 'Its page is ready.' }, created_at: now })) + (offers ? event('message', { id: ++id, role: 'navigate', body: { path: offers, label: 'Add PostgreSQL' }, created_at: now }) : '') + event('done', {})
		});
	});
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: { id: string }[] };
		const given = { id: 'postgresql', name: 'PostgreSQL', description: 'Catalogs PostgreSQL.', config_spec: configSpec, ...plugin };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []).filter((p) => p.id !== given.id), given] } });
	});
	await page.route('**/api/v1/ingestion/**', (route) => {
		if (route.request().method() === 'GET') return route.fallback();
		return route.fulfill(/validate$/.test(route.request().url()) ? { json: { valid: true } } : { status: 201, json: { id: 'kelp-1' } });
	});
	const holds = async () => requests.concat(logged, page.url(), await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state]))).filter((s) => s.includes(PASSWORD));
	return { requests, holds };
}

async function paste(page: Page, message: string) {
	await newVisit(page);
	const box = page.getByRole('textbox', { name: /ask marmot/i }).first();
	await box.fill(message);
	await box.press('Enter');
	await expect(page.getByText('Its page is ready.')).toBeVisible();
}

for (const width of [1440, 390]) {
	test(`a pasted password goes into the form and nowhere else, ${width} px wide`, async ({ page }) => {
		await page.setViewportSize({ width, height: 600 });
		const { requests, holds } = await fake(page, { plugin: { supports_query: true } });
		await paste(page, PASTE);
		await expect(page.getByText('postgres://reader:…@db.kelp.test:5433/shop')).toBeVisible();
		await page.getByRole('link', { name: 'Connect db.kelp.test:5433' }).click();

		await expect(page.getByText('Filled in from what you pasted: Host, Port, User, Password and Database. Check it before you connect.')).toBeVisible();
		await expect(page.getByRole('textbox', { name: 'Host' })).toHaveValue('db.kelp.test');
		await expect(page.locator('[data-field-path="host"] input')).toBeFocused();
		await expect(page.locator('[data-field-path="host"] input')).toBeInViewport({ ratio: 1 });
		await expect(page.locator('[data-field-path="password"] input')).toHaveValue(PASSWORD);
		expect(await holds()).toEqual([]);

		await page.getByRole('button', { name: 'Check and continue' }).click();
		// The same schedule as a connection that Marmot prepared
		await expect(page.getByRole('switch', { name: 'Run on a schedule' })).toBeChecked();
		await page.getByRole('button', { name: 'Create pipeline' }).click();
		await expect.poll(() => requests.some((r) => r.startsWith('POST') && r.includes('/ingestion/schedules ') && r.includes(PASSWORD))).toBe(true);
		// Once it is connected the page forgets it
		await page.goBack();
		await expect(page.getByRole('link', { name: 'Connect db.kelp.test:5433' })).toHaveCount(0);
	});
}

test('the filled form is the one way on, and a button for another source stays', async ({ page }) => {
	for (const [plugin, left] of [['postgresql', 0], ['mysql', 1]] as const) {
		await page.unrouteAll({ behavior: 'ignoreErrors' });
		await fake(page, { offers: `/pipelines/new?plugin=${plugin}` });
		await paste(page, PASTE);
		await expect(page.getByRole('link', { name: 'Connect db.kelp.test:5433' })).toHaveCount(1);
		await expect(page.getByRole('link', { name: 'Add PostgreSQL' })).toHaveCount(left);
	}
	// Without an answer it is there as well
	await page.unrouteAll({ behavior: 'ignoreErrors' });
	const { holds } = await fake(page, { silent: true });
	await newVisit(page);
	const box = page.getByRole('textbox', { name: /ask marmot/i }).first();
	await box.fill(PASTE);
	await box.press('Enter');
	await page.getByRole('link', { name: 'Connect db.kelp.test:5433' }).click();
	await expect(page.locator('[data-field-path="password"] input')).toHaveValue(PASSWORD);
	expect(await holds()).toEqual([]);
});

test('a link that names another host gets nothing of what was pasted', async ({ page }) => {
	const { holds } = await fake(page, { offers: '/pipelines/new?plugin=postgresql&set.host=other.kelp.test' });
	await paste(page, PASTE);
	await page.getByRole('link', { name: 'Add PostgreSQL' }).click();
	await expect(page.getByRole('textbox', { name: 'Host' })).toHaveValue('other.kelp.test');
	await expect(page.locator('[data-field-path="password"] input')).toHaveValue('');
	expect(await holds()).toEqual([]);
});

test('the password stays out of a later message that has it again', async ({ page }) => {
	const { holds } = await fake(page);
	await paste(page, PASTE);
	const box = page.getByPlaceholder(/^Ask a question, or/);
	await box.fill(`it says login failed, is ${PASSWORD} right for reader?`);
	await box.press('Enter');
	await expect(page.getByText('it says login failed, is … right for reader?')).toBeVisible();
	expect(await holds()).toEqual([]);
});

test('with two addresses pasted the password of either stays here, and an answer that only looks like one is sent as written', async ({ page }) => {
	const { requests, holds } = await fake(page);
	await paste(page, PASTE);
	const box = page.getByPlaceholder(/^Ask a question, or/);
	let answers = 1;
	const say = async (message: string, shown: string) => {
		await box.fill(message);
		await box.press('Enter');
		await expect(page.getByText(shown)).toBeVisible();
		await expect(page.getByText('Its page is ready.')).toHaveCount(++answers);
	};
	// The second password has the first one in it
	const second = `${PASSWORD}-Two`;
	await say(`mysql://writer:${second}@two.kelp.test:3306/shop`, 'mysql://writer:…@two.kelp.test:3306/shop');
	await say(`the first one is ${PASSWORD}`, 'the first one is …');
	await say(`and the second ${second}`, 'and the second …');
	await expect(page.getByText(/Sent without the password/)).toHaveCount(4);
	for (const answer of ['Kestrel78green', 'use Reader_2026!', 'kestrel77']) await say(answer, answer);
	await expect(page.getByText(/Sent without the password/)).toHaveCount(4);
	const sent = requests.filter((q) => q.includes('/assistant/messages'));
	expect(sent.filter((q) => /Kestrel78green|Reader_2026!|"kestrel77"/.test(q))).toHaveLength(3);
	expect(await holds()).toEqual([]);
});

test('a message that could not be sent comes back without the password', async ({ page }) => {
	const { holds } = await fake(page, { refused: 500 });
	await page.goto('/');
	const box = page.getByRole('textbox', { name: /ask marmot/i }).first();
	await box.fill(PASTE);
	await box.press('Enter');
	const again = page.getByPlaceholder(/^Ask a question, or/);
	await expect(again).toHaveValue(PASTE.replace(PASSWORD, '…'));
	expect(await holds()).toEqual([]);
});

test('a setting that is not kept secret never gets an address with the password in it', async ({ page }) => {
	const uri = { name: 'connection_uri', label: 'Connection URI' };
	for (const sensitive of [false, true]) {
		await page.unrouteAll({ behavior: 'ignoreErrors' });
		await fake(page, { plugin: { id: 'mongodb', name: 'MongoDB', config_spec: [text(uri.name, uri.label, { sensitive, type: sensitive ? 'password' : 'string' })] } });
		await paste(page, `mongodb+srv://reader:${PASSWORD}@c0.kelp.test/shop`);
		await page.getByRole('link', { name: 'Connect c0.kelp.test' }).click();
		if (!sensitive) await page.getByRole('button', { name: 'Continue' }).click();
		const field = page.locator('[data-field-path="connection_uri"] input');
		await expect(field).toHaveValue(sensitive ? `mongodb+srv://reader:${PASSWORD}@c0.kelp.test/shop` : '');
		if (sensitive) await expect(field).toHaveAttribute('type', 'password');
		await expect(page.getByText(PASSWORD)).toHaveCount(0);
	}
});

test('an ordinary question is sent as it was written', async ({ page }) => {
	const { requests } = await fake(page);
	await paste(page, 'Who owns the orders table?');
	expect(requests.some((r) => r.includes('Who owns the orders table?'))).toBe(true);
	await expect(page.getByText(/Sent without the password/)).toHaveCount(0);
});

for (const from of ['/runs', '/pipelines/new']) {
	test(`a connection pasted in the search for a plugin opens the form as the chat does, from ${from}`, async ({ page }) => {
		const { requests, holds } = await fake(page);
		await newVisit(page);
		await page.goto(from);
		const box = page.getByRole('searchbox', { name: 'Search plugins' }).or(page.getByRole('textbox', { name: 'Search plugins' })).first();
		await box.fill(PASTE);
		await expect(page.getByText('No plugins match')).toHaveCount(0);
		await page.getByRole('button', { name: 'Connect db.kelp.test:5433' }).click();
		await expect(page.getByText('Filled in from what you pasted: Host, Port, User, Password and Database. Check it before you connect.')).toBeVisible();
		await expect(page.locator('[data-field-path="password"] input')).toHaveValue(PASSWORD);
		expect(await holds()).toEqual([]);
		expect(requests.filter((r) => r.includes('/assistant/messages'))).toEqual([]);
		// Back at the plugins the search no longer holds it
		await page.getByRole('button', { name: 'Back' }).click();
		await page.getByRole('button', { name: 'Back' }).click();
		await expect(box).toHaveValue('');
	});
}

test('another database on the same host, or the plugin picked by itself, gets nothing of what was pasted', async ({ page }) => {
	const { holds } = await fake(page);
	await page.route('**/api/v1/ingestion/suggestions*', (route) =>
		route.fulfill({ json: { suggestions: [{ id: 'other', plugin_id: 'postgresql', name: 'PostgreSQL', address: 'db.kelp.test:6000', config: { host: 'db.kelp.test', port: 6000 }, seen: { kind: 'container', name: 'other-db', host: 'nas' } }], total: 1 } })
	);
	const password = page.locator('[data-field-path="password"] input');
	const port = page.locator('[data-field-path="port"] input');
	// Pasted in the chat, where the button to its form stays
	await paste(page, PASTE);
	await page.getByRole('link', { name: 'Plugins', exact: true }).click();
	await page.locator('mm-list-item', { hasText: 'other-db' }).click();
	await expect(port).toHaveValue('6000');
	await expect(password).toHaveValue('');
	// Pasted in the search, which fills one form
	await page.getByRole('link', { name: 'Plugins', exact: true }).first().click();
	await page.getByPlaceholder('Search plugins').fill(PASTE);
	await page.getByRole('button', { name: 'Connect db.kelp.test:5433' }).click();
	await expect(password).toHaveValue(PASSWORD);
	await page.goBack();
	await page.getByRole('link', { name: /^PostgreSQL/ }).first().click();
	await expect(page.getByRole('textbox', { name: 'Pipeline name' })).toBeVisible();
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(password).toHaveValue('');
	expect(await holds()).toEqual([]);
});
