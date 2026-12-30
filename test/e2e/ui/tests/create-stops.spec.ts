import { test, expect, type Page } from '@playwright/test';

// A server without TLS, or one that turns the login down, met when a pipeline is created without a connection test. A real one needs a plugin installed, so the connection test is answered here for a made-up plugin; the Go tests cover what it answers.

const PLUGIN = 'kelp';
const configSpec = [
	{ name: 'host', type: 'string', label: 'Address', description: 'Where Kelp listens.', required: true, sensitive: false },
	{ name: 'user', type: 'string', label: 'User', description: 'Who signs in.', required: false, sensitive: false },
	{ name: 'ssl_mode', type: 'string', label: 'SSL Mode', description: 'How to encrypt.', required: false, sensitive: false, default: 'disable', options: [{ label: 'disable', value: 'disable' }, { label: 'require', value: 'require' }] }
];

async function fakeSource(page: Page, refuses?: string, id = PLUGIN) {
	const source = { tested: [] as unknown[], created: [] as unknown[] };
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), { id, name: 'Kelp', description: 'Catalogs a Kelp server.', config_spec: configSpec }] } });
	});
	await page.route('**/api/v1/ingestion/validate', (route) => route.fulfill({ json: { valid: true } }));
	await page.route('**/api/v1/ingestion/test-connection', async (route) => {
		const { config } = JSON.parse(route.request().postData() ?? '{}') as { config: Record<string, unknown> };
		source.tested.push(config.ssl_mode);
		const counts = { duration_ms: 12, assets: 0, tables: 0, lineage: 0 };
		const result = refuses ? { succeeded: false, error: refuses } : config.ssl_mode === 'require' ? { succeeded: false, error: 'server refused TLS connection', less_safe: { reason: 'plaintext', setting: 'ssl_mode', value: 'disable' } } : { succeeded: true };
		await route.fulfill({ json: { valid: true, result: { ...counts, ...result } } });
	});
	await page.route('**/api/v1/ingestion/schedules', async (route) => {
		if (route.request().method() !== 'POST') return route.fallback();
		source.created.push((JSON.parse(route.request().postData() ?? '{}') as { config: Record<string, unknown> }).config.ssl_mode);
		await route.fulfill({ status: 201, json: {} });
	});
	return source;
}

async function create(page: Page, sslMode: string, id = PLUGIN) {
	await page.goto(`/pipelines/new?plugin=${encodeURIComponent(id)}`);
	await page.getByRole('textbox', { name: 'Pipeline name' }).fill('kelp-home');
	await page.getByRole('button', { name: 'Continue' }).click();
	await page.getByRole('textbox', { name: 'Address' }).fill('kelp.example.test');
	if (sslMode !== 'disable') {
		await page.getByRole('combobox', { name: 'SSL Mode' }).click();
		await page.getByRole('option', { name: sslMode }).click();
	}
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
}

test.afterEach(async ({ page }) => {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
});

test('creating a pipeline stops at a server without TLS, and one press goes on without it', async ({ page }) => {
	const source = await fakeSource(page);
	await create(page, 'require');
	await expect(page.getByText('This server answered without TLS.')).toBeVisible();
	expect(source.created).toHaveLength(0);
	await expect(page.getByRole('button', { name: 'Turn off TLS and create pipeline' })).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Turn off TLS and create pipeline' }).click();
	await expect.poll(() => source.created).toEqual(['disable']);
	expect(source.tested).toEqual(['require', 'disable']);
});

test('creating again leaves the encryption as it was asked for', async ({ page }) => {
	const source = await fakeSource(page);
	await create(page, 'require');
	await expect(page.getByText('This server answered without TLS.')).toBeVisible();
	await expect(page.getByRole('button', { name: 'Turn off TLS and create pipeline' })).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect.poll(() => source.created).toEqual(['require']);
});

test('creating a pipeline stops once at a login the source turned down', async ({ page }) => {
	const source = await fakeSource(page, 'pinging database: FATAL: password authentication failed for user "marmot" (SQLSTATE 28P01)');
	await create(page, 'require');
	await expect(page.getByText('password authentication failed')).toBeVisible();
	await expect(page.getByText('press Create pipeline to create it anyway')).toBeVisible();
	expect(source.created).toHaveLength(0);
	await expect(page.getByText('press Create pipeline to create it anyway')).toBeInViewport();
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect.poll(() => source.created).toEqual(['require']);
});

test('a community plugin is not started before the question what it may reach is answered', async ({ page }) => {
	const id = 'kelp/kelp';
	const source = await fakeSource(page, 'password authentication failed', id);
	let allowed = false;
	await page.route('**/api/v1/plugins/community/allowances/needs', (route) => route.fulfill({ json: { needs: allowed ? [] : [{ kind: 'host', value: 'kelp.example.test' }], private_hosts_allowed: true } }));
	await page.route('**/api/v1/plugins/community/allowances', (route) => {
		allowed = true;
		return route.fulfill({ json: {} });
	});
	await create(page, 'require', id);
	await expect(page.getByTestId('allowance-confirm')).toBeVisible();
	expect(source.tested).toEqual([]);
	await expect(page.getByTestId('allowance-confirm')).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Allow and create pipeline' }).click();
	await expect(page.getByText('press Create pipeline to create it anyway')).toBeInViewport();
	expect(source.tested).toEqual(['require']);
	expect(source.created).toHaveLength(0);
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect.poll(() => source.created).toEqual(['require']);
	expect(source.tested).toEqual(['require']);
});

test('creating a pipeline does not stop at a source that can not be reached', async ({ page }) => {
	const source = await fakeSource(page, 'dial tcp 10.0.0.5:5432: connect: connection refused');
	await create(page, 'require');
	await expect.poll(() => source.created).toEqual(['require']);
});

test('going back while the connection is looked at creates nothing', async ({ page }) => {
	const source = await fakeSource(page);
	let asked = 0;
	await page.route('**/api/v1/ingestion/test-connection', () => void asked++);
	await create(page, 'require');
	await expect.poll(() => asked).toBe(1);
	await expect(page.getByText('Checking the connection…')).toBeVisible();
	await page.getByRole('button', { name: 'Back', exact: true }).click();
	await expect(page.getByText('Checking the connection…')).toHaveCount(0);
	await page.getByRole('textbox', { name: 'Address' }).fill('other.example.test');
	await page.waitForTimeout(6000);
	expect(source.created).toHaveLength(0);
	await expect(page.getByRole('textbox', { name: 'Address' })).toHaveValue('other.example.test');
	await expect(page.getByRole('button', { name: 'Check and continue' })).toBeEnabled();
});

test('a pipeline that could not be saved is saved at the next press without another look', async ({ page }) => {
	const source = await fakeSource(page, 'dial tcp 10.0.0.5:5432: connect: connection refused');
	let refused = 0;
	await page.route('**/api/v1/ingestion/schedules', (route) => (route.request().method() === 'POST' && !refused++ ? route.fulfill({ status: 409, json: { error: 'That name is taken.' } }) : route.fallback()));
	await create(page, 'disable');
	await expect(page.getByText('That name is taken.')).toBeVisible();
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect.poll(() => source.created).toHaveLength(1);
	expect(source.tested).toEqual(['disable']);
});

test('settings that were tested on the page are not looked at again', async ({ page }) => {
	const source = await fakeSource(page);
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
	await page.getByRole('button', { name: 'Test connection' }).click();
	await expect(page.getByText('Marmot connected with these settings.')).toBeVisible();
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect.poll(() => source.created).toHaveLength(1);
	expect(source.tested).toHaveLength(1);
});

test('someone who starts to leave and stays can still create the pipeline', async ({ page }) => {
	const source = await fakeSource(page);
	await page.route('**/api/v1/ingestion/test-connection', async (route) => {
		await new Promise((r) => setTimeout(r, 1500));
		await route.fallback();
	});
	page.on('dialog', (d) => d.dismiss());
	await create(page, 'disable');
	await expect(page.getByRole('switch', { name: 'Run on a schedule' })).toBeDisabled();
	await page.evaluate(() => {
		window.addEventListener('beforeunload', (e) => e.preventDefault(), { once: true });
		window.location.reload();
	});
	const again = page.getByRole('button', { name: 'Create pipeline', exact: true });
	await expect(again).toBeEnabled();
	await page.waitForTimeout(2500);
	expect(source.created).toHaveLength(0);
	await again.click();
	await expect.poll(() => source.created).toHaveLength(1);
});

test('the look leaves out the details of what the source holds, and the pipeline keeps them', async ({ page }) => {
	await fakeSource(page);
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		const columns = { name: 'include_columns', type: 'bool', label: 'Include columns', description: 'Whether to read columns.', required: false, sensitive: false, default: true };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), { id: PLUGIN, name: 'Kelp', description: 'Catalogs a Kelp server.', config_spec: [...configSpec, columns] }] } });
	});
	const sent: unknown[] = [];
	page.on('request', (r) => {
		if (r.method() === 'POST' && /ingestion\/(test-connection|schedules)$/.test(r.url())) sent.push((r.postDataJSON() as { config: { include_columns: boolean } }).config.include_columns);
	});
	await create(page, 'disable');
	await expect.poll(() => sent).toEqual([false, true]);
});

test('going on without TLS says that the connection is checked, leaves out the details and waits for five seconds at most', async ({ page }) => {
	await fakeSource(page);
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		const columns = { name: 'include_columns', type: 'bool', label: 'Include columns', description: 'Whether to read columns.', required: false, sensitive: false, default: true };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), { id: PLUGIN, name: 'Kelp', description: 'Catalogs a Kelp server.', config_spec: [...configSpec, columns] }] } });
	});
	const sent: unknown[] = [];
	page.on('request', (r) => {
		if (r.method() !== 'POST' || !/ingestion\/(test-connection|schedules)$/.test(r.url())) return;
		const { config } = r.postDataJSON() as { config: { ssl_mode: string; include_columns: boolean } };
		sent.push([config.ssl_mode, config.include_columns]);
	});
	// Without TLS the source never answers
	await page.route('**/api/v1/ingestion/test-connection', (route) => (route.request().postData()?.includes('"disable"') ? undefined : route.fallback()));
	await create(page, 'require');
	await expect(page.getByRole('button', { name: 'Turn off TLS and create pipeline' })).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Turn off TLS and create pipeline' }).click();
	await expect(page.getByText('Checking the connection…')).toBeVisible();
	await expect.poll(() => sent, { timeout: 9000 }).toEqual([['require', false], ['disable', false], ['disable', true]]);
});

for (const [what, slow, step] of [['Test connection', 1500, 'configure'], ['Create pipeline', 1500, 'schedule']] as const) {
	test(`an answer for other settings is never shown, ${what}`, async ({ page }) => {
		const source = await fakeSource(page);
		await page.route('**/api/v1/ingestion/test-connection', async (route) => {
			await new Promise((r) => setTimeout(r, slow));
			await route.fallback();
		});
		const asked: string[] = [];
		page.on('request', (r) => {
			if (r.method() === 'POST' && r.url().endsWith('/test-connection')) asked.push((r.postDataJSON() as { config: { host: string } }).config.host);
		});
		await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
		const address = page.getByRole('textbox', { name: 'Address' });
		if (step === 'configure') {
			await page.getByRole('button', { name: 'Test connection' }).click();
		} else {
			await page.getByRole('button', { name: 'Check and continue' }).click();
			await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
		}
		await expect.poll(() => asked).toEqual(['kelp.example.test']);
		if (step === 'schedule') await page.getByRole('button', { name: 'Back', exact: true }).click();
		await address.fill('other.example.test');
		await page.waitForTimeout(slow + 1000);
		await expect(page.getByText('Marmot connected with these settings.')).toHaveCount(0);
		await expect(page.getByRole('button', { name: 'Test connection' })).toBeEnabled();
		// The new address is looked at in its own right
		await page.getByRole('button', { name: 'Check and continue' }).click();
		await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
		await expect.poll(() => source.created).toHaveLength(1);
		expect(asked).toEqual(['kelp.example.test', 'other.example.test']);
	});
}

test('going back while going on without TLS and changing the address shows no answer for the old one', async ({ page }) => {
	const source = await fakeSource(page);
	await create(page, 'require');
	await expect(page.getByText('This server answered without TLS.')).toBeVisible();
	await page.route('**/api/v1/ingestion/test-connection', async (route) => {
		await new Promise((r) => setTimeout(r, 1500));
		await route.fallback();
	});
	await expect(page.getByRole('button', { name: 'Turn off TLS and create pipeline' })).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Turn off TLS and create pipeline' }).click();
	await page.getByRole('button', { name: 'Back', exact: true }).click();
	await page.getByRole('textbox', { name: 'Address' }).fill('other.example.test');
	await page.waitForTimeout(2500);
	await expect(page.getByText(/Marmot connected with these settings|answered without TLS/)).toHaveCount(0);
	// The protection was given up for the first address only
	await expect(page.getByRole('combobox', { name: 'SSL Mode' })).toContainText('require');
	expect(source.created).toHaveLength(0);
});

test('a change of tags or filters does not ask the same source again', async ({ page }) => {
	const source = await fakeSource(page, 'password authentication failed');
	await create(page, 'require');
	await expect(page.getByText('press Create pipeline to create it anyway')).toBeVisible();
	const include = page.getByRole('textbox', { name: 'Include' });
	await include.fill('^shop_');
	await include.press('Enter');
	await expect(page.getByText('press Create pipeline to create it anyway')).toBeVisible();
	await expect(page.getByText('press Create pipeline to create it anyway')).toBeInViewport();
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect.poll(() => source.created).toHaveLength(1);
	expect(source.tested).toHaveLength(1);
});

test('that the connection is checked is said beside the button pressed', async ({ page }) => {
	for (const width of [1440, 390]) {
		await page.setViewportSize({ width, height: 844 });
		await page.unrouteAll({ behavior: 'ignoreErrors' });
		await fakeSource(page);
		await create(page, 'require');
		await expect(page.getByText('This server answered without TLS.')).toBeVisible();
		await page.route('**/api/v1/ingestion/test-connection', () => undefined);
		const go = page.getByRole('button', { name: 'Turn off TLS and create pipeline' });
		await expect(go).toBeInViewport({ ratio: 1 });
		await go.click();
		const words = page.getByText('Checking the connection…');
		await expect(words).toBeInViewport();
		const [button, text] = [await go.boundingBox(), await words.boundingBox()];
		expect(Math.abs(button!.y - text!.y)).toBeLessThan(60);
	}
});

test('a warning kept on the page while its button is at work does not come back for settings that were never tried', async ({ page }) => {
	const source = await fakeSource(page);
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
	const user = page.getByRole('textbox', { name: 'User' });
	await user.fill('marmot');
	await page.getByRole('combobox', { name: 'SSL Mode' }).click();
	await page.getByRole('option', { name: 'require' }).click();
	await page.getByRole('button', { name: 'Test connection' }).click();
	await page.route('**/api/v1/ingestion/test-connection', async (route) => {
		await new Promise((r) => setTimeout(r, 1500));
		await route.fallback();
	});
	await page.getByRole('button', { name: 'Turn off TLS and test again' }).click();
	await user.fill('marmotx');
	await user.fill('marmot');
	await page.waitForTimeout(2500);
	await expect(page.getByText('This server answered without TLS.')).toHaveCount(0);
	const before = source.tested.length;
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect.poll(() => source.created).toEqual(['disable']);
	expect(source.tested.length).toBeGreaterThan(before);
});

test('a kind of button that waits keeps its colour with the pointer on it', async ({ page }) => {
	await fakeSource(page);
	await page.route('**/api/v1/ingestion/test-connection', () => undefined);
	await create(page, 'disable');
	const button = page.locator('mm-button[loading]');
	const colours = async () => button.evaluate((e) => { const { backgroundColor, opacity } = getComputedStyle(e.shadowRoot!.querySelector('[part~=button]')!); return backgroundColor + opacity; });
	for (const variant of ['primary', 'danger', 'secondary', 'ghost']) {
		await button.evaluate((e, v) => e.setAttribute('variant', v), variant);
		await page.mouse.move(2, 2);
		await page.waitForTimeout(300);
		const away = await colours();
		expect(away).toMatch(/\)1$/);
		await button.hover();
		await page.waitForTimeout(300);
		expect(await colours(), variant).toBe(away);
	}
});

test('a filter added while the connection is tested leaves the answer and takes only its numbers away', async ({ page }) => {
	await fakeSource(page);
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
	await page.getByRole('button', { name: 'Test connection' }).click();
	const works = page.getByText('Marmot connected with these settings.');
	await expect(works).toBeVisible();
	await expect(page.getByText('Tables it can see')).toBeVisible();
	await page.getByRole('button', { name: 'Check and continue' }).click();
	const include = page.getByRole('textbox', { name: 'Include' });
	await include.fill('^shop_');
	await include.press('Enter');
	await page.getByRole('button', { name: 'Back', exact: true }).click();
	await expect(works).toBeVisible();
	await expect(page.getByText('Tables it can see')).toHaveCount(0);
});

test('a login turned down before is not saved without a word after another one was tried', async ({ page }) => {
	const source = await fakeSource(page, 'pinging database: FATAL: password authentication failed (SQLSTATE 28P01)');
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
	for (const user of ['first', 'second', 'first']) {
		await page.getByRole('textbox', { name: 'User' }).fill(user);
		await page.getByRole('button', { name: 'Check and continue' }).click();
		await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
		await expect(page.getByText('password authentication failed')).toBeVisible();
		await page.getByRole('button', { name: 'Back', exact: true }).click();
	}
	expect(source.created).toHaveLength(0);
});

const refusedLogin = 'pinging database: FATAL: password authentication failed (SQLSTATE 28P01)';
const createButton = (page: Page) => page.getByRole('button', { name: 'Create pipeline', exact: true });

test('a tag added after a stop leaves the page where the person is', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await fakeSource(page, refusedLogin);
	await create(page, 'disable');
	await expect(page.getByText('password authentication failed')).toBeInViewport();
	const tags = page.getByRole('textbox', { name: 'Tags' });
	// Down to the button and back to the tags, as a person fills in the rest of the step
	await createButton(page).scrollIntoViewIfNeeded();
	await tags.click();
	await page.waitForTimeout(300);
	const before = (await tags.boundingBox())!.y;
	await page.keyboard.type('shop');
	await page.keyboard.press('Enter');
	await page.waitForTimeout(500);
	expect(Math.abs((await tags.boundingBox())!.y - before)).toBeLessThan(40);
});

for (const [what, refuses] of [['a success', undefined], ['a refused login', refusedLogin]] as const) {
	test(`a filter added below ${what} leaves the page where the person is while a pipeline is edited`, async ({ page }) => {
		await page.setViewportSize({ width: 1440, height: 640 });
		await fakeSource(page, refuses);
		await page.route('**/api/v1/ingestion/schedules/kelp-1', (route) => route.fulfill({ json: { id: 'kelp-1', mrn: 'mrn://pipeline/kelp', name: 'kelp', plugin_id: PLUGIN, config: { host: 'kelp.example.test' }, cron_expression: '', enabled: true } }));
		await page.goto('/pipelines/kelp-1/edit');
		await page.getByRole('button', { name: 'Test connection' }).click();
		await expect(page.getByText(refuses ? 'password authentication failed' : 'Marmot connected with these settings.')).toBeVisible();
		await page.waitForTimeout(300);
		const include = page.getByRole('textbox', { name: 'Include' });
		await include.click();
		await page.waitForTimeout(300);
		await page.keyboard.type('^shop_');
		await page.keyboard.press('Enter');
		await page.waitForTimeout(500);
		await expect(include).toBeInViewport();
	});
}

test('a setting changed and put back leaves the page where the person is', async ({ page }) => {
	await page.setViewportSize({ width: 1440, height: 640 });
	await fakeSource(page);
	const more = Array.from({ length: 12 }, (_, i) => ({ name: `path_${i}`, type: 'string', label: `Path ${i}`, description: 'Where files are.', required: false, sensitive: false }));
	const details = { name: 'include_columns', type: 'bool', label: 'Include columns', description: 'Catalogs columns.', required: false, sensitive: false, default: true };
	const plugin = { id: PLUGIN, name: 'Kelp', description: 'Catalogs a Kelp server.', origin: 'local', config_spec: [...configSpec, ...more, details] };
	await page.route('**/api/v1/plugins', (route) => route.fulfill({ json: { plugins: [plugin] } }));
	await page.route('**/api/v1/ingestion/schedules/kelp-1', (route) => route.fulfill({ json: { id: 'kelp-1', mrn: 'mrn://pipeline/kelp', name: 'kelp', plugin_id: PLUGIN, config: { host: 'kelp.example.test' }, cron_expression: '', enabled: true } }));
	await page.goto('/pipelines/kelp-1/edit');
	await page.getByRole('button', { name: 'Test connection' }).click();
	const works = page.getByText('Marmot connected with these settings.');
	await expect(works).toBeVisible();
	await page.waitForTimeout(300);
	const columns = page.getByRole('switch', { name: 'Include columns' });
	await columns.click();
	await page.waitForTimeout(300);
	await columns.click();
	await expect(works).toHaveCount(1);
	await page.waitForTimeout(500);
	await expect(columns).toBeInViewport();
});

test('each answer comes into view once, also one with the same words as before', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 640 });
	await fakeSource(page, refusedLogin);
	await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
	const words = page.getByText('password authentication failed');
	for (let i = 0; i < 3; i++) {
		await page.getByRole('button', { name: 'Test connection' }).click();
		await expect(words).toBeInViewport();
		await page.waitForTimeout(300);
		// Down to the button, which stands under the form
		await page.getByRole('button', { name: 'Test connection' }).scrollIntoViewIfNeeded();
		await expect(words).not.toBeInViewport();
	}
});

const answersAfter = (page: Page, ms: number) =>
	page.route('**/api/v1/ingestion/test-connection', async (route) => {
		await new Promise((r) => setTimeout(r, ms));
		await route.fallback();
	});

test('after a stop the keyboard is still on the button, and Enter or the space bar creates the pipeline', async ({ page }) => {
	for (const key of ['Enter', ' ']) {
		await page.unrouteAll({ behavior: 'ignoreErrors' });
		const source = await fakeSource(page, refusedLogin);
		await answersAfter(page, 800);
		await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
		await page.getByRole('button', { name: 'Check and continue' }).click();
		await createButton(page).focus();
		await page.keyboard.press(key);
		await expect(page.getByText('password authentication failed')).toBeInViewport();
		await expect(createButton(page)).toBeFocused();
		expect(source.created).toHaveLength(0);
		await page.keyboard.press(key);
		await expect.poll(() => source.created).toHaveLength(1);
	}
});

test('a press begun before the answer was there does not go on, and the next one does at once', async ({ page }) => {
	const source = await fakeSource(page, refusedLogin);
	await answersAfter(page, 900);
	await create(page, 'require');
	const box = (await createButton(page).boundingBox())!;
	await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
	await page.mouse.down();
	await expect(page.getByText('password authentication failed')).toBeVisible();
	// The finger is still down as the answer comes, and lets go on the button wherever that is by now
	const after = (await createButton(page).boundingBox())!;
	await page.mouse.move(after.x + after.width / 2, after.y + after.height / 2);
	await page.mouse.up();
	await page.waitForTimeout(500);
	expect(source.created).toHaveLength(0);
	// As a screen reader presses it, without a pointer or a key
	await createButton(page).evaluate((b) => (b as HTMLElement).click());
	await expect.poll(() => source.created).toHaveLength(1);
});

test('a press that is the rest of a double one reaches nothing a stop has brought', async ({ page }) => {
	const second = async (name: string) => {
		const box = (await page.getByRole('button', { name, exact: true }).boundingBox())!;
		await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
		await page.mouse.down({ clickCount: 2 });
		await page.mouse.up({ clickCount: 2 });
		await page.waitForTimeout(500);
	};
	const source = await fakeSource(page);
	await create(page, 'require');
	await expect(page.getByText('This server answered without TLS.')).toBeVisible();
	await second('Turn off TLS and create pipeline');
	await second('Create pipeline');
	expect(source.created).toHaveLength(0);
	await expect(page.getByRole('button', { name: 'Turn off TLS and create pipeline' })).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Turn off TLS and create pipeline' }).click();
	await expect.poll(() => source.created).toEqual(['disable']);

	await page.unrouteAll({ behavior: 'ignoreErrors' });
	const id = 'kelp/kelp';
	await fakeSource(page, undefined, id);
	let allowed = 0;
	await page.route('**/api/v1/plugins/community/allowances/needs', (route) => route.fulfill({ json: { needs: [{ kind: 'host', value: 'kelp.example.test' }], private_hosts_allowed: true } }));
	await page.route('**/api/v1/plugins/community/allowances', (route) => { allowed++; return route.fulfill({ json: {} }); });
	await create(page, 'disable', id);
	await expect(page.getByTestId('allowance-confirm')).toBeVisible();
	await second('Allow and create pipeline');
	expect(allowed).toBe(0);
	await expect(page.getByTestId('allowance-confirm')).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Allow and create pipeline' }).click();
	await expect.poll(() => allowed).toBe(1);
});

test('the question before a community plugin comes into view on a small screen, and one press answers it', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 640 });
	const id = 'kelp/kelp';
	const source = await fakeSource(page, undefined, id);
	await page.route('**/api/v1/plugins/community/allowances/needs', (route) => route.fulfill({ json: { needs: [{ kind: 'host', value: 'kelp.example.test' }], private_hosts_allowed: true } }));
	await page.route('**/api/v1/plugins/community/allowances', (route) => route.fulfill({ json: {} }));
	await create(page, 'disable', id);
	await expect(page.getByTestId('allowance-confirm')).toBeInViewport({ ratio: 1 });
	await expect(page.getByRole('button', { name: 'Allow and create pipeline' })).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Allow and create pipeline' }).click();
	await expect.poll(() => source.created).toHaveLength(1);
});


for (const width of [1440, 390]) {
	test(`a link is typed in one go below an answer, and the page stays where it is, at ${width} px`, async ({ page }) => {
		await page.setViewportSize({ width, height: 640 });
		const source = await fakeSource(page, refusedLogin);
		let links: unknown;
		page.on('request', (r) => {
			if (r.method() === 'POST' && r.url().endsWith('/ingestion/schedules')) links = (r.postDataJSON() as { config: Record<string, unknown> }).config.external_links;
		});
		await create(page, 'disable');
		await expect(page.getByText('password authentication failed')).toBeInViewport();
		await createButton(page).scrollIntoViewIfNeeded();
		const name = page.getByRole('textbox', { name: 'Name 1' });
		await name.click();
		await page.waitForTimeout(300);
		const before = (await name.boundingBox())!.y;
		await page.keyboard.type('wiki', { delay: 60 });
		await page.waitForTimeout(300);
		await expect(name).toHaveValue('wiki');
		await expect(name).toBeFocused();
		expect(Math.abs((await name.boundingBox())!.y - before)).toBeLessThan(40);
		await page.keyboard.press('Tab');
		await page.keyboard.type('https://wiki.example.test', { delay: 20 });
		await createButton(page).click();
		await expect.poll(() => source.created).toHaveLength(1);
		expect(links).toEqual([{ name: 'wiki', url: 'https://wiki.example.test' }]);
	});
}

for (const what of ['answer', 'question'] as const) {
	test(`a long ${what} brought into view leaves the bar at the top on the screen`, async ({ page }) => {
		await page.setViewportSize({ width: 844, height: 390 });
		const id = what === 'question' ? 'kelp/kelp' : PLUGIN;
		await fakeSource(page, what === 'answer' ? `${refusedLogin} ${'why it was so '.repeat(120)}` : undefined, id);
		const needs = Array.from({ length: 9 }, (_, i) => ({ kind: 'host', value: `kelp-${i}.example.test` }));
		await page.route('**/api/v1/plugins/community/allowances/needs', (route) => route.fulfill({ json: { needs, private_hosts_allowed: true } }));
		await create(page, 'disable', id);
		await expect(what === 'answer' ? page.getByText('password authentication failed') : page.getByTestId('allowance-confirm')).toBeVisible();
		await page.waitForTimeout(500);
		await expect(page.getByRole('link', { name: 'Marmot', exact: true }).or(page.getByRole('button', { name: 'Ask Marmot' })).first()).toBeInViewport({ ratio: 1 });
	});
}

for (const [what, error, banner] of [['a long answer', `${refusedLogin} ${'why it was so '.repeat(120)}`, false], ['a short answer under a banner', refusedLogin, true]] as const) {
	test(`the last step opens at the start of ${what}`, async ({ page }) => {
		await fakeSource(page, error);
		if (banner) {
			await page.route('**/api/v1/ui/config', async (route) => {
				const res = await route.fetch();
				await route.fulfill({ response: res, json: { ...(await res.json()), banner: { enabled: true, dismissible: false, variant: 'info', message: 'Maintenance on Sunday.', id: 'kelp' } } });
			});
		}
		for (const [width, height] of [[1440, 900], [390, 844], [320, 480]]) {
			await page.setViewportSize({ width, height });
			await page.goto(`/pipelines/new?plugin=${PLUGIN}&set.host=kelp.example.test`);
			await page.getByRole('button', { name: 'Test connection' }).click();
			await expect(page.getByText('password authentication failed')).toBeVisible();
			if (banner) await expect(page.getByText('Maintenance on Sunday.')).toBeVisible();
			await page.waitForTimeout(300);
			await page.getByRole('button', { name: 'Check and continue' }).click();
			await expect(createButton(page)).toBeVisible();
			await page.waitForTimeout(500);
			const callout = page.locator('mm-callout', { hasText: 'password authentication failed' });
			const { top, under, end } = await callout.evaluate((e) => {
				const screen = document.querySelector<HTMLElement & { mainElement: HTMLElement }>('mm-app-shell')!.mainElement.getBoundingClientRect();
				return { top: e.getBoundingClientRect().top, under: screen.top, end: screen.bottom };
			});
			expect(top, `${width}`).toBeGreaterThanOrEqual(under);
			expect(top, `${width}`).toBeLessThan(end - 80);
		}
	});
}
