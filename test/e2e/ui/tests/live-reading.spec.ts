import { test, expect, type Page } from '@playwright/test';

// One switch lets people and agents read live data while a source is connected. A real one needs a plugin with tools installed, so a made-up plugin, what it can do and the rule for models are answered here; the Go tests cover what the server allows.

const LABEL = 'Let people and agents read live data through this source';
const PLUGIN = {
	id: 'kelp', name: 'Kelp', description: 'Catalogs a Kelp server.',
	tools: [{ name: 'query_logs', title: 'Query logs', reversibility: 'read_only' }, { name: 'list_alerts', title: 'List alerts', reversibility: 'read_only' }, { name: 'silence', title: 'Silence an alert', reversibility: 'reversible' }],
	config_spec: [
		{ name: 'host', type: 'string', label: 'Address', description: 'Where Kelp listens.', required: true, sensitive: false },
		{ name: 'token', type: 'password', label: 'Token', description: 'Signs in.', required: false, sensitive: true },
		{ name: 'folders', type: 'string', label: 'Folders to read', description: 'Which folders may be read.', required: false, sensitive: false, group: 'Tools' }
	]
};

async function fakeSource(page: Page, can: object = { allowed: true }) {
	const seen = { asked: [] as string[], saved: [] as unknown[], rules: [] as unknown[], triggered: 0 };
	let held = true;
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), PLUGIN] } });
	});
	await page.route('**/api/v1/ingestion/validate', (route) => route.fulfill({ json: { valid: true } }));
	await page.route('**/api/v1/ingestion/test-connection', (route) => route.fulfill({ json: { valid: true, result: { succeeded: true, duration_ms: 1, assets: 0, tables: 0, lineage: 0 } } }));
	await page.route('**/api/v1/ingestion/schedules', (route) => (route.request().method() === 'POST' ? route.fulfill({ status: 201, json: { id: 'p1', name: 'kelp-home' } }) : route.fallback()));
	await page.route('**/api/v1/ingestion/schedules/p1/trigger', (route) => {
		seen.triggered = seen.saved.length;
		return route.fulfill({ json: {} });
	});
	await page.route('**/api/v1/pipeline-tools/check', (route) => {
		seen.asked.push(route.request().postData() ?? '');
		return route.fulfill({ json: can });
	});
	await page.route('**/api/v1/pipeline-tools/p1', (route) => {
		if (route.request().method() === 'PUT') seen.saved.push(route.request().postDataJSON());
		return route.fulfill({ json: { pipeline_id: 'p1', can: { switch: { allowed: true } }, tools: PLUGIN.tools.map((t) => ({ ...t, read_only: t.reversibility === 'read_only', on: false })), triggers: [] } });
	});
	await page.route('**/api/v1/assistant/status', (route) => route.fulfill({ json: { available: true, model: 'claude-opus', connection: 'Claude', tool_results_held: held } }));
	await page.route('**/api/v1/models/sensitive-data', (route) => {
		if (route.request().method() === 'PUT') {
			seen.rules.push(route.request().postDataJSON());
			held = false;
		}
		return route.fulfill({ json: { allowed: 'local', untraced: held ? 'sensitive' : 'allowed', continue_on: '', chosen: true } });
	});
	return seen;
}

async function configure(page: Page) {
	await page.goto('/pipelines/new?plugin=kelp');
	await page.getByRole('textbox', { name: 'Pipeline name' }).fill('kelp-home');
	await page.getByRole('button', { name: 'Continue' }).click();
	await page.getByRole('textbox', { name: 'Address' }).fill('kelp.example.test');
	await page.getByRole('textbox', { name: 'Token' }).fill('s3cret');
}

test.afterEach(async ({ page }) => {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
});

test('one switch lets people read a new source, and the model be sent what it returns', async ({ page }) => {
	const seen = await fakeSource(page);
	await configure(page);
	const live = page.getByRole('switch', { name: LABEL });
	await expect(live).toBeEnabled();
	await expect(live).not.toBeChecked();
	await expect(page.getByRole('textbox', { name: 'Folders to read' })).toBeHidden();
	await live.click();
	await expect(page.getByRole('textbox', { name: 'Folders to read' })).toBeVisible();

	await expect(page.getByText('claude-opus may not have it')).toBeVisible();
	await page.getByRole('button', { name: 'Allow for every source' }).click();
	await expect(page.getByText('Allowed for every source.')).toBeVisible();
	expect(seen.rules).toEqual([{ allowed: 'local', untraced: 'allowed', continue_on: '' }]);

	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect.poll(() => seen.saved).toEqual([{ tools: ['query_logs', 'list_alerts'], triggers: {}, reads_only: true }]);
	await expect.poll(() => seen.triggered, 'reading is on before the first run').toBe(1);
	expect(seen.asked.join()).not.toContain('s3cret');
});

test('a source left alone switches nothing on', async ({ page }) => {
	const seen = await fakeSource(page);
	await configure(page);
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect(page).not.toHaveURL(/pipelines\/new/);
	expect(seen.saved).toEqual([]);
	expect(seen.rules).toEqual([]);
});

test('a source that cannot have it says why in the words of the server', async ({ page }) => {
	await fakeSource(page, { allowed: false, code: 'not_eligible', reason: 'Kelp needs a stored sign-in for this' });
	await configure(page);
	await expect(page.getByText('Kelp needs a stored sign-in for this')).toBeVisible();
	await expect(page.getByRole('switch', { name: LABEL })).toBeDisabled();
});
