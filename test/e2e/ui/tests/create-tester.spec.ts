import { test, expect, type Page } from '@playwright/test';

// What someone may do while creating a pipeline looks at its source: go back, leave, reload, press twice. The source is made up and answers as slowly as each test asks.

const PLUGIN = 'kelp';
const configSpec = [
	{ name: 'host', type: 'string', label: 'Address', description: 'Where Kelp listens.', required: true, sensitive: false },
	{ name: 'tls', type: 'select', label: 'TLS', description: 'How to encrypt.', required: false, sensitive: false, default: 'true', options: ['false', 'true', 'skip-verify'].map((v) => ({ label: v, value: v })) }
];
type Answer = { succeeded: boolean; error?: string; less_safe?: object };
const REFUSED: Answer = { succeeded: false, error: "Error 1045 (28000): Access denied for user 'marmot'@'10.0.0.2' (using password: YES)" };
const PLAIN: Answer = { succeeded: false, error: 'TLS requested but server does not support TLS', less_safe: { reason: 'plaintext', setting: 'tls', value: 'false' } };
const OK: Answer = { succeeded: true };
const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));

async function fake(page: Page, answer: (tls: unknown, nth: number) => Answer, lookMs: number, saveMs = 0) {
	const s = { looks: 0, created: [] as Record<string, unknown>[] };
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), { id: PLUGIN, name: 'Kelp', description: 'Catalogs a Kelp server.', config_spec: configSpec }] } });
	});
	await page.route('**/api/v1/ingestion/validate', (r) => r.fulfill({ json: { valid: true } }));
	await page.route('**/api/v1/ingestion/test-connection', async (r) => {
		const { config } = r.request().postDataJSON() as { config: Record<string, unknown> };
		const a = answer(config.tls, ++s.looks);
		await wait(lookMs);
		await r.fulfill({ json: { valid: true, result: { duration_ms: 9, assets: 0, tables: 0, lineage: 0, ...a } } }).catch(() => {});
	});
	await page.route('**/api/v1/ingestion/schedules', async (r) => {
		if (r.request().method() !== 'POST') return r.fallback();
		s.created.push(r.request().postDataJSON() as Record<string, unknown>);
		await wait(saveMs);
		await r.fulfill({ status: 201, json: {} }).catch(() => {});
	});
	return s;
}
async function toLast(page: Page) {
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await expect(create(page)).toBeVisible();
}
const create = (page: Page) => page.getByRole('button', { name: 'Create pipeline', exact: true });
test.afterEach(async ({ page }) => {
	if (!page.isClosed()) await page.unrouteAll({ behavior: 'ignoreErrors' });
});

for (const [name, answer] of [['refused', () => REFUSED], ['fine', () => OK]] as const) {
	test(`the button Back, ${name}`, async ({ page }) => {
		const s = await fake(page, answer, 1500);
		await toLast(page);
		await create(page).click();
		await expect.poll(() => s.looks).toBe(1);
		await page.getByRole('button', { name: 'Back', exact: true }).click();
		await wait(2500);
		expect(s.created).toHaveLength(0);
	});
	test(`a step of the stepper and forward again, ${name}`, async ({ page }) => {
		const s = await fake(page, answer, 2500);
		await toLast(page);
		await create(page).click();
		await expect.poll(() => s.looks).toBe(1);
		await page.getByRole('button', { name: 'Back', exact: true }).click();
		await page.getByRole('button', { name: 'Check and continue' }).click();
		await expect(create(page)).toBeVisible();
		await wait(3500);
		expect(s.created).toHaveLength(0);
	});
	test(`a link to another page, ${name}`, async ({ page }) => {
		const s = await fake(page, answer, 1500);
		await toLast(page);
		await create(page).click();
		await expect.poll(() => s.looks).toBe(1);
		await page.getByRole('link', { name: 'Cancel' }).or(page.getByRole('button', { name: 'Cancel' })).first().click();
		await expect(page).toHaveURL(/\/runs/);
		await wait(2500);
		expect(s.created).toHaveLength(0);
		await expect(page).toHaveURL(/\/runs/);
	});
	test(`the browser's back, ${name}`, async ({ page }) => {
		const s = await fake(page, answer, 1500);
		await page.goto('/runs');
		await page.evaluate((to) => { const a = document.createElement('a'); a.href = to; document.body.append(a); a.click(); a.remove(); }, `/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
		await page.getByRole('button', { name: 'Check and continue' }).click();
		await create(page).click();
		await expect.poll(() => s.looks).toBe(1);
		await page.goBack();
		await expect(page).toHaveURL(/\/runs/);
		await wait(2500);
		expect(s.created).toHaveLength(0);
	});
	test(`a reload, ${name}`, async ({ page }) => {
		const s = await fake(page, answer, 1500);
		await toLast(page);
		await create(page).click();
		await expect.poll(() => s.looks).toBe(1);
		await page.reload();
		await wait(2500);
		expect(s.created).toHaveLength(0);
	});
	test(`the tab closed, ${name}`, async ({ page, context }) => {
		const s = await fake(page, answer, 1500);
		await toLast(page);
		await create(page).click();
		await expect.poll(() => s.looks).toBe(1);
		const other = await context.newPage();
		await page.close({ runBeforeUnload: true });
		await other.waitForTimeout(2500);
		expect(s.created).toHaveLength(0);
	});
}

// The next page's code is fetched as the link is followed, and that can take longer than the source does
// Until the next page is there this one lives on, and must not go on to create
test('a link to a page that is slow to load', async ({ page }) => {
	const s = await fake(page, () => OK, 1200);
	await toLast(page);
	await page.route('**/_app/immutable/**', async (r) => { await wait(4000); await r.continue().catch(() => {}); });
	await create(page).click();
	await expect.poll(() => s.looks).toBe(1);
	await page.locator('a[href="/glossary"], a[href="/settings"], a[href="/metrics"], a[href="/discover"]').first().click();
	await wait(6500);
	expect(s.created).toHaveLength(0);
});

for (const [name, look, gap] of [['a slow source', 1500, 120], ['a source that answers at once', 0, 120], ['a source that answers at once, quick fingers', 0, 60], ['a source 40 ms away', 40, 200], ['a source at once, slow fingers', 0, 350]] as const) {
	test(`pressing twice stops at a refused login, ${name}`, async ({ page }) => {
		const s = await fake(page, () => REFUSED, look);
		await toLast(page);
		await create(page).scrollIntoViewIfNeeded();
		await wait(300);
		const box = (await create(page).boundingBox())!;
		await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
		for (const count of [1, 2]) {
			await page.mouse.down({ clickCount: count });
			await page.mouse.up({ clickCount: count });
			if (count === 1) await wait(gap);
		}
		await wait(look + 1200);
		expect(s.created).toHaveLength(0);
		await expect(page.getByText('Access denied')).toBeVisible();
		await create(page).click();
		await expect.poll(() => s.created.length).toBe(1);
	});
	test(`pressing Enter twice stops at a refused login, ${name}`, async ({ page }) => {
		const s = await fake(page, () => REFUSED, look);
		await toLast(page);
		await create(page).focus();
		await page.keyboard.press('Enter');
		await wait(gap);
		await page.keyboard.press('Enter');
		await wait(look + 1200);
		expect(s.created).toHaveLength(0);
	});
}

test('pressing twice at a source that is fine creates one', async ({ page }) => {
	for (const look of [0, 300]) {
		const s = await fake(page, () => OK, look, 800);
		await toLast(page);
		await create(page).dblclick();
		await wait(2500);
		expect(s.created).toHaveLength(1);
		await page.unrouteAll({ behavior: 'ignoreErrors' });
	}
});

test('the TLS button does nothing while the first press is saving', async ({ page }) => {
	const s = await fake(page, (tls) => (tls === 'false' ? OK : PLAIN), 50, 3000);
	await toLast(page);
	await create(page).click();
	const go = page.getByRole('button', { name: 'Turn off TLS and create pipeline' });
	await expect(go).toBeVisible();
	await expect(go).toBeInViewport({ ratio: 1 });
	await create(page).click();
	await expect.poll(() => s.created.length).toBe(1);
	await go.click({ force: true, timeout: 1500 }).catch(() => {});
	await go.evaluate((b) => (b as HTMLElement).click()).catch(() => {});
	await go.focus().catch(() => {});
	await page.keyboard.press('Enter');
	await wait(4000);
	expect(s.created.map((c) => (c.config as { tls: string }).tls)).toEqual(['true']);
	expect(s.looks).toBe(1);
});

test('the TLS button pressed twice, and then Back while it tests', async ({ page }) => {
	let s = await fake(page, (tls) => (tls === 'false' ? OK : PLAIN), 300, 500);
	await toLast(page);
	await create(page).click();
	await expect(page.getByRole('button', { name: 'Turn off TLS and create pipeline' })).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Turn off TLS and create pipeline' }).dblclick();
	await wait(2000);
	expect(s.created.map((c) => (c.config as { tls: string }).tls)).toEqual(['false']);
	await page.unrouteAll({ behavior: 'ignoreErrors' });
	s = await fake(page, (tls) => (tls === 'false' ? OK : PLAIN), 1500);
	await toLast(page);
	await create(page).click();
	await expect(page.getByRole('button', { name: 'Turn off TLS and create pipeline' })).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Turn off TLS and create pipeline' }).click();
	await expect.poll(() => s.looks).toBe(2);
	await page.getByRole('button', { name: 'Back', exact: true }).click();
	await wait(2500);
	expect(s.created).toHaveLength(0);
});

test('a source that takes longer than ten seconds is created once', async ({ page }) => {
	const s = await fake(page, () => REFUSED, 14_000);
	await toLast(page);
	const from = Date.now();
	await create(page).click();
	await expect.poll(() => s.created.length, { timeout: 20_000 }).toBe(1);
	await wait(6000);
	expect(s.created).toHaveLength(1);
	expect(s.looks).toBe(1);
});

// Schedule, filters and links stand on the same step as the button, and nothing says they are closed while the source is looked at
test('what is changed on the step while the source is looked at is saved, or can not be changed', async ({ page }) => {
	const s = await fake(page, () => OK, 4000);
	await toLast(page);
	await create(page).click();
	await expect.poll(() => s.looks).toBe(1);
	const include = page.getByRole('textbox', { name: /include/i }).or(page.getByRole('combobox', { name: /include/i })).first();
	const editable = (await include.count()) > 0 && (await include.isEnabled());
	if (!editable) return;
	await include.click();
	await page.keyboard.type('^shop_');
	await page.keyboard.press('Enter');
	await expect(page.getByText('^shop_', { exact: true }).first()).toBeVisible();
	expect(s.created).toHaveLength(0);
	await expect.poll(() => s.created.length, { timeout: 8000 }).toBe(1);
	expect((s.created[0].config as { filter: { include: string[] } }).filter.include).toEqual(['^shop_']);
});

// MySQL, MariaDB, PostgreSQL and their relatives open with encryption off, so most people meet a wrong password this way
test('a refused login stops once with encryption off as well', async ({ page }) => {
	const s = await fake(page, () => REFUSED, 100);
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
	await page.getByRole('combobox', { name: 'TLS' }).click();
	await page.getByRole('option', { name: 'false' }).click();
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await create(page).click();
	await wait(1500);
	expect(s.created).toHaveLength(0);
	await create(page).click();
	await expect.poll(() => s.created.length).toBe(1);
});
