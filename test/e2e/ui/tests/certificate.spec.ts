import { test, expect, type Page } from '@playwright/test';

// A source with a self-made certificate in the pipeline form: trusting it in one press after a connection test, being stopped at it when creating without a test, a source that can't be reached not holding a pipeline up and a changed certificate that is never offered for one press. A real source with such a certificate needs a plugin installed, so the connection test is answered here for a made-up plugin that has the setting; the Go tests cover the test itself over real TLS.

const PLUGIN = 'kelp';
const FIRST = Array(32).fill('AB').join(':');
const SECOND = Array(32).fill('CD').join(':');
const SECRET = 'kelp-e2e-token';

const configSpec = [
	{ name: 'host', type: 'string', label: 'Address', description: 'Where Kelp listens.', required: true, sensitive: false },
	{ name: 'token', type: 'string', label: 'Token', description: 'A Kelp token.', required: true, sensitive: true },
	{ name: 'certificate_fingerprint', type: 'string', label: 'Certificate fingerprint', description: 'The certificate to trust.', required: false, sensitive: false }
];

interface Source {
	// fingerprint is what the source shows, none when it can't be reached.
	fingerprint?: string;
	// refuses is why the source turns down who connects, once its certificate is trusted.
	refuses?: string;
	// ranBefore is whether the pipeline worked before without trusting any certificate.
	ranBefore?: boolean;
	tested: Record<string, unknown>[];
	created: Record<string, unknown>[];
}

// answer is a connection test's answer, with the counts the server always sends.
const answer = (result: object) => ({ valid: true, result: { duration_ms: 12, assets: 0, tables: 0, lineage: 0, ...result } });

async function fakeSource(page: Page, over: Partial<Source> = {}): Promise<Source> {
	const source: Source = { fingerprint: FIRST, tested: [], created: [], ...over };
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		const plugin = { id: PLUGIN, name: 'Kelp', description: 'Catalogs a Kelp server.', config_spec: configSpec };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), plugin] } });
	});
	await page.route('**/api/v1/ingestion/validate', (route) => route.fulfill({ json: { valid: true } }));
	await page.route('**/api/v1/ingestion/test-connection', async (route) => {
		const { config } = JSON.parse(route.request().postData() ?? '{}') as { config: Record<string, unknown> };
		source.tested.push(config);
		if (!source.fingerprint) return route.fulfill({ json: answer({ succeeded: false, error: 'connection refused' }) });
		if (config.certificate_fingerprint === source.fingerprint && source.refuses) return route.fulfill({ json: answer({ succeeded: false, error: source.refuses }) });
		if (config.certificate_fingerprint === source.fingerprint) return route.fulfill({ json: answer({ succeeded: true, assets: 3 }) });
		const certificate = {
			fingerprint: source.fingerprint,
			changed: !!config.certificate_fingerprint || !!source.ranBefore,
			...(source.ranBefore ? { ran_before: true } : {}),
			product: 'Kelp',
			where: 'the one Kelp prints when it starts',
			...(config.certificate_fingerprint ? { trusted_fingerprint: config.certificate_fingerprint, trusted_by: 'Alice', trusted_at: '2026-12-03T09:00:00Z' } : {})
		};
		await route.fulfill({ json: answer({ succeeded: false, error: 'not trusted', certificate }) });
	});
	await page.route('**/api/v1/ingestion/schedules', async (route) => {
		if (route.request().method() !== 'POST') return route.fallback();
		source.created.push(JSON.parse(route.request().postData() ?? '{}'));
		await route.fulfill({ status: 201, json: {} });
	});
	return source;
}

async function fillForm(page: Page): Promise<void> {
	await page.goto(`/pipelines/new?plugin=${PLUGIN}`);
	await page.getByRole('textbox', { name: 'Pipeline name' }).fill('kelp-home');
	await page.getByRole('button', { name: 'Continue' }).click();
	await page.getByRole('textbox', { name: 'Address' }).fill('https://kelp.example.test');
	await page.locator('[data-field-path="token"] input').fill(SECRET);
}

const trust = (page: Page) => page.getByRole('button', { name: 'Trust this certificate' });

// The page writes a date in the browser's language.
test.use({ locale: 'en-GB' });

test.afterEach(async ({ page }) => {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
});

test('one press trusts the certificate a connection test met and tests again', async ({ page }) => {
	const source = await fakeSource(page);
	await fillForm(page);
	await page.getByRole('button', { name: 'Test connection' }).click();
	await expect(page.getByText('Is this your Kelp?')).toBeVisible();
	await expect(page.getByText('the one Kelp prints when it starts')).toBeVisible();
	await expect(page.getByText(FIRST)).toBeVisible();
	await trust(page).click();
	await expect(page.getByText('Marmot connected with these settings.')).toBeVisible();
	expect(source.tested.map((c) => c.certificate_fingerprint || '')).toEqual(['', FIRST]);

	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline' }).click();
	await expect.poll(() => source.created.length).toBe(1);
	expect(source.created[0]).toMatchObject({ config: { certificate_fingerprint: FIRST, token: SECRET } });
});

test('creating a pipeline without a test stops at the certificate once', async ({ page }) => {
	const source = await fakeSource(page);
	await fillForm(page);
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline' }).click();
	await expect(page.getByText('Is this your Kelp?')).toBeVisible();
	expect(source.created).toHaveLength(0);
	await expect(trust(page)).toBeInViewport({ ratio: 1 });
	await trust(page).click();
	await expect.poll(() => source.created.length).toBe(1);
	expect(source.created[0]).toMatchObject({ config: { certificate_fingerprint: FIRST, token: SECRET } });
});

test('creating again without trusting saves the pipeline and trusts nothing', async ({ page }) => {
	const source = await fakeSource(page);
	await fillForm(page);
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline' }).click();
	await expect(trust(page)).toBeVisible();
	await expect(trust(page)).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Create pipeline' }).click();
	await expect.poll(() => source.created.length).toBe(1);
	expect((source.created[0].config as Record<string, unknown>).certificate_fingerprint || '').toBe('');
});

test('a source that can not be reached does not hold a new pipeline up', async ({ page }) => {
	const source = await fakeSource(page, { fingerprint: undefined });
	await fillForm(page);
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline' }).click();
	await expect.poll(() => source.created.length).toBe(1);
	expect(source.tested).toHaveLength(1);
});

test('a changed certificate shows both fingerprints and no button to trust it', async ({ page }) => {
	await fakeSource(page, { fingerprint: SECOND });
	await fillForm(page);
	await page.getByRole('textbox', { name: 'Certificate fingerprint' }).fill(FIRST);
	await page.getByRole('button', { name: 'Test connection' }).click();
	await expect(page.getByText('This is not the certificate Alice trusted on 3 Dec 2026.')).toBeVisible();
	await expect(page.getByText(FIRST)).toBeVisible();
	await expect(page.getByText(SECOND)).toBeVisible();
	await expect(trust(page)).toHaveCount(0);
});

test('emptying the setting does not make a changed certificate a first one', async ({ page }) => {
	const source = await fakeSource(page);
	await fillForm(page);
	await page.getByRole('button', { name: 'Test connection' }).click();
	await trust(page).click();
	await expect(page.getByText('Marmot connected with these settings.')).toBeVisible();

	source.fingerprint = SECOND;
	await page.getByRole('textbox', { name: 'Certificate fingerprint' }).fill('');
	await page.getByRole('button', { name: 'Test connection' }).click();
	await expect(page.getByText('This is not the certificate you trusted before.')).toBeVisible();
	await expect(page.getByText(FIRST)).toBeVisible();
	await expect(trust(page)).toHaveCount(0);

	// Nor does editing another setting as well.
	await page.getByRole('textbox', { name: 'Address' }).fill('https://kelp.example.test/');
	await page.getByRole('button', { name: 'Test connection' }).click();
	await expect(page.getByText('This is not the certificate you trusted before.')).toBeVisible();
	await expect(trust(page)).toHaveCount(0);
});

test('a trusted certificate is remembered when the test that follows fails', async ({ page }) => {
	const source = await fakeSource(page, { refuses: 'wrong token' });
	await fillForm(page);
	await page.getByRole('button', { name: 'Test connection' }).click();
	await trust(page).click();
	await expect(page.getByText('wrong token')).toBeVisible();

	source.fingerprint = SECOND;
	await page.getByRole('textbox', { name: 'Certificate fingerprint' }).fill('');
	await page.getByRole('button', { name: 'Test connection' }).click();
	await expect(page.getByText('This is not the certificate you trusted before.')).toBeVisible();
	await expect(trust(page)).toHaveCount(0);
});

test('a fingerprint typed by hand counts as trusted once its test connects', async ({ page }) => {
	const source = await fakeSource(page);
	await fillForm(page);
	const setting = page.getByRole('textbox', { name: 'Certificate fingerprint' });
	await setting.fill(FIRST);
	await page.getByRole('button', { name: 'Test connection' }).click();
	await expect(page.getByText('Marmot connected with these settings.')).toBeVisible();

	source.fingerprint = SECOND;
	await setting.fill('');
	await page.getByRole('button', { name: 'Test connection' }).click();
	await expect(page.getByText('This is not the certificate you trusted before.')).toBeVisible();
	await expect(trust(page)).toHaveCount(0);
});

test('a source that never answers holds a new pipeline up for five seconds at most', async ({ page }) => {
	const source = await fakeSource(page);
	await page.route('**/api/v1/ingestion/test-connection', () => {});
	await fillForm(page);
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline' }).click();
	await expect.poll(() => source.created.length, { timeout: 9000 }).toBe(1);
});

test('a run that stopped at a certificate leads to where it is trusted', async ({ page }) => {
	const source = await fakeSource(page);
	const pipeline = {
		id: 'e2e-kelp-home',
		mrn: 'mrn://pipeline/kelp-home',
		name: 'kelp-home',
		plugin_id: PLUGIN,
		config: { host: 'https://kelp.example.test', token: '********' },
		cron_expression: '',
		enabled: true
	};
	const run = {
		id: 'e2e-kelp-home-run',
		schedule_id: pipeline.id,
		pipeline_name: pipeline.name,
		source_name: PLUGIN,
		run_id: 'e2e-kelp-home-run',
		status: 'failed',
		error_message: 'The certificate is not trusted.',
		certificate_not_trusted: true,
		assets_created: 0,
		assets_updated: 0,
		assets_deleted: 0,
		created_by: 'admin',
		created_at: '2026-12-01T00:00:00Z'
	};
	await page.route(`**/api/v1/ingestion/schedules/${pipeline.id}`, (route) => route.fulfill({ json: pipeline }));
	await page.route('**/api/v1/ingestion/runs?*', (route) => route.fulfill({ json: { runs: [run], total: 1 } }));

	await page.goto(`/runs/${pipeline.id}`);
	await page.getByText('Check the certificate').click();
	await expect(page.getByText('Is this your Kelp?')).toBeVisible();
	await trust(page).click();
	await expect(page.getByText('Marmot connected with these settings.')).toBeVisible();
	await expect(page.getByRole('textbox', { name: 'Certificate fingerprint' })).toHaveValue(FIRST);
	expect(source.tested.map((c) => c.certificate_fingerprint || '')).toEqual(['', FIRST]);
});

// savedPipeline answers for a pipeline that trusts nothing, and for saving it with status and error.
async function savedPipeline(page: Page, status: number, error: string): Promise<string> {
	const pipeline = {
		id: 'e2e-kelp-saved',
		mrn: 'mrn://pipeline/kelp-saved',
		name: 'kelp-saved',
		plugin_id: PLUGIN,
		config: { host: 'https://kelp.example.test', token: '********' },
		cron_expression: '',
		enabled: true
	};
	await page.route(`**/api/v1/ingestion/schedules/${pipeline.id}`, (route) =>
		route.request().method() === 'PUT' ? route.fulfill({ status, json: { error } }) : route.fulfill({ json: pipeline })
	);
	return pipeline.id;
}

test('a pipeline that worked without trusting a certificate gets a warning and no button', async ({ page }) => {
	await fakeSource(page, { ranBefore: true });
	const id = await savedPipeline(page, 200, '');
	await page.goto(`/pipelines/${id}/edit?test=1`);
	await expect(page.getByText('This pipeline used to work without trusting a certificate.')).toBeVisible();
	await expect(page.getByText(FIRST)).toBeVisible();
	await expect(page.getByText('Is this your Kelp?')).toHaveCount(0);
	await expect(trust(page)).toHaveCount(0);
});

test('the check a run links to is answered although this Marmot loads the plugin only then', async ({ page }) => {
	const source = await fakeSource(page);
	const plugin = { id: PLUGIN, name: 'Kelp', description: 'Catalogs a Kelp server.' };
	await page.route('**/api/v1/plugins', (route) => route.fulfill({ json: { plugins: [plugin] } }));
	await page.route(`**/api/v1/plugins/installs/${PLUGIN}`, async (route) => {
		await new Promise((r) => setTimeout(r, 1000));
		const columns = { name: 'include_columns', type: 'bool', label: 'Include columns', description: 'Whether to read columns.', required: false, sensitive: false, default: true };
		await route.fulfill({ json: { ...plugin, config_spec: [...configSpec, columns] } });
	});
	const id = await savedPipeline(page, 200, '');
	await page.goto(`/pipelines/${id}/edit?test=1`);
	await expect(page.getByText('Is this your Kelp?')).toBeVisible();
	expect(source.tested).toHaveLength(1);
});

test('the check a run links to is made for a plugin without settings too', async ({ page }) => {
	const source = await fakeSource(page);
	const plugin = { id: PLUGIN, name: 'Kelp', description: 'Catalogs a Kelp server.', config_spec: [] };
	await page.route('**/api/v1/plugins', (route) => route.fulfill({ json: { plugins: [plugin] } }));
	await page.route(`**/api/v1/plugins/installs/${PLUGIN}`, (route) => route.fulfill({ json: plugin }));
	const id = await savedPipeline(page, 200, '');
	await page.goto(`/pipelines/${id}/edit?test=1`);
	await expect(page.getByText('Marmot could not connect')).toBeVisible();
	await expect(page.getByText('not trusted')).toBeInViewport();
	expect(source.tested).toHaveLength(1);
});

test('saving over a certificate someone else just changed says so and keeps the form', async ({ page }) => {
	await fakeSource(page);
	const sentence = 'Someone else changed the certificate this pipeline trusts while it was being saved.';
	const id = await savedPipeline(page, 409, sentence);
	await page.goto(`/pipelines/${id}/edit`);
	await page.getByRole('textbox', { name: 'Certificate fingerprint' }).fill(SECOND);
	await page.getByRole('button', { name: /^Save/ }).click();
	await expect(page.getByText(sentence)).toBeVisible();
	await expect(page.getByRole('textbox', { name: 'Certificate fingerprint' })).toHaveValue(SECOND);
});
