import { test, expect, type Page } from '@playwright/test';
import { api, call, createViewer, signIn } from './fixtures';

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

async function fakeSource(page: Page, can: object = { allowed: true }, status: object = {}, plugin: object = {}) {
	const seen = { asked: [] as string[], saved: [] as unknown[], rules: [] as unknown[], triggered: 0 };
	let held = true;
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), { ...PLUGIN, ...plugin }] } });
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
	await page.route('**/api/v1/assistant/status', (route) => route.fulfill({ json: { available: true, model: 'claude-opus', connection: 'Claude', location: 'external', tool_results_held: held, ...status } }));
	await page.route('**/api/v1/models/sensitive-data', (route) => {
		if (route.request().method() === 'PUT') {
			seen.rules.push(route.request().postDataJSON());
			held = false;
		}
		return route.fulfill({ json: { allowed: 'local', untraced: held ? 'sensitive' : 'allowed', continue_on: '', chosen: true } });
	});
	return seen;
}

async function open(page: Page) {
	await page.goto('/pipelines/new?plugin=kelp');
	await page.getByRole('textbox', { name: 'Pipeline name' }).fill('kelp-home');
	await page.getByRole('button', { name: 'Continue' }).click();
}

async function configure(page: Page) {
	await open(page);
	await page.getByRole('textbox', { name: 'Address' }).fill('kelp.example.test');
	await page.getByRole('textbox', { name: 'Token' }).fill('s3cret');
}

/** Opens the chat on an answer that stopped over live data, and gives back what is asked there. */
async function stoppedAnswer(page: Page): Promise<string[]> {
	const asked: string[] = [];
	const message = (id: number, role: string, body: object) => ({ id, role, body, created_at: '2026-12-29T10:00:00Z' });
	const messages = [message(1, 'user', { text: 'Which topics are there?' }), message(2, 'error', { code: 'sensitive_data', text: 'Marmot did not send this to Claude.', tool_result: true }), message(3, 'navigate', { path: '/settings/models', label: 'Models in Settings' })];
	await page.route('**/api/v1/assistant/conversations/c1', (route) => route.fulfill({ json: { id: 'c1', title: 'Topics', messages, actions: [], updated_at: '2026-12-29T10:00:00Z' } }));
	await page.route('**/api/v1/assistant/messages', (route) => {
		asked.push(route.request().postDataJSON().text);
		return route.fulfill({ contentType: 'text/event-stream', body: '' });
	});
	await page.addInitScript(() => sessionStorage.setItem('marmot:assistant', JSON.stringify({ open: true, conversationId: 'c1' })));
	return asked;
}

// Playwright's tabs are always in sight, so the page is told that it went and came back.
const look = (page: Page, state: 'hidden' | 'visible') =>
	page.evaluate((s) => {
		Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => s });
		Object.defineProperty(document, 'hidden', { configurable: true, get: () => s === 'hidden' });
		document.dispatchEvent(new Event('visibilitychange'));
	}, state);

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

	const held = page.getByText("Claude runs outside your network, so Marmot won't give it live data.");
	await expect(held).toBeVisible();
	await page.getByRole('button', { name: 'Allow…' }).click();
	// The dialog's words and buttons are slotted into it, so they are found on the page
	await expect(page.getByRole('heading', { name: 'Let outside models have live data?' })).toBeVisible();
	for (const line of ['What tools, alerts, webhooks, queries and runs of pipelines, jobs or agents return', 'Messages bots post in a thread, and forwarded ones', "Other text Marmot can't trace, such as query results, documents and pages", 'Text with email addresses', 'It goes for every source, and for agents too.']) await expect(page.getByText(line)).toBeVisible();
	expect(seen.rules, 'nothing is allowed before the person confirms').toEqual([]);
	await page.getByRole('button', { name: 'Allow', exact: true }).click();
	await expect(held).toBeHidden();
	await expect(live).toBeFocused();
	expect(seen.rules).toEqual([{ allowed: 'local', untraced: 'allowed', continue_on: '' }]);

	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline', exact: true }).click();
	await expect.poll(() => seen.saved).toEqual([{ tools: ['query_logs', 'list_alerts'], triggers: {}, reads_only: true }]);
	await expect.poll(() => seen.triggered, 'reading is on before the first run').toBe(1);
	expect(seen.asked.join()).not.toContain('s3cret');
});

test('an answer that stopped over live data goes on from the chat once it is allowed', async ({ page }) => {
	const seen = await fakeSource(page);
	const asked = await stoppedAnswer(page);
	await page.goto('/');
	await expect(page.getByText("Claude runs outside your network, so Marmot won't give it live data.")).toBeVisible();
	await expect(page.getByText('Marmot did not send this')).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Models in Settings' })).toHaveCount(0);
	await page.getByRole('button', { name: 'Allow…' }).click();
	await page.getByRole('button', { name: 'Allow', exact: true }).click();
	await expect(page.getByRole('button', { name: 'Ask again' })).toBeFocused();
	await page.keyboard.press('Enter');
	await expect.poll(() => asked).toEqual(['Which topics are there?']);
	expect(seen.rules).toHaveLength(1);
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

test('nothing is refused before the connection is filled in', async ({ page }) => {
	await fakeSource(page, { allowed: false, code: 'not_eligible', reason: 'Kelp needs an address it can be reached at' });
	await open(page);
	await expect(page.getByText('Fill in the connection first.')).toBeVisible();
	await expect(page.getByText('Kelp needs an address')).toHaveCount(0);
	await page.getByRole('textbox', { name: 'Address' }).fill('kelp.example.test');
	await expect(page.getByText('Kelp needs an address it can be reached at')).toBeVisible();
});

test('a source that answers queries has only the switch for that', async ({ page }) => {
	await fakeSource(page, { allowed: true }, {}, { supports_query: true });
	await configure(page);
	await expect(page.getByRole('switch', { name: 'Let agents and people query this source' })).toBeVisible();
	await expect(page.getByRole('switch', { name: LABEL })).toHaveCount(0);
});

test('the model agents run on is named where chat has one that may have live data', async ({ page }) => {
	await fakeSource(page, { allowed: true }, { tool_results_held: false, location: 'local', agents_held: { name: 'Far', location: 'external' } });
	await configure(page);
	await page.getByRole('switch', { name: LABEL }).click();
	await expect(page.getByText("Agents run on Far outside your network, so Marmot won't give them live data.")).toBeVisible();
	await expect(page.getByRole('button', { name: 'Allow…' })).toBeVisible();
	await expect(page.getByRole('link', { name: 'Check where it runs' })).toHaveCount(0);
});

test('a model nobody has placed can be checked instead of allowed', async ({ page }) => {
	await fakeSource(page, { allowed: true }, { location: undefined });
	await stoppedAnswer(page);
	await page.goto('/');
	await expect(page.getByText("Claude may run outside your network, so Marmot won't give it live data.")).toBeVisible();
	await expect(page.getByRole('button', { name: 'Allow…' })).toBeVisible();
	await expect(page.getByRole('link', { name: 'Check where it runs' })).toHaveAttribute('href', '/settings/models');
});

test('a rule in the configuration sends nobody to an administrator, and someone made one meanwhile can allow it', async ({ browser }) => {
	const ctx = await api();
	const viewer = await createViewer(ctx);
	const context = await browser.newContext({ storageState: { cookies: [], origins: [] } });
	const page = await context.newPage();
	try {
		const status = { tool_results_fixed: true };
		await page.clock.install();
		await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
		await fakeSource(page, { allowed: true }, status);
		await stoppedAnswer(page);
		await page.goto('/');
		const held = page.getByText("Claude runs outside your network, so Marmot won't give it live data.");
		const ask = page.getByText('An administrator can allow this.');
		await expect(held).toBeVisible();
		await expect(ask).toHaveCount(0);

		status.tool_results_fixed = false;
		await page.reload();
		await expect(ask).toBeVisible();
		await expect(page.getByRole('button', { name: 'Allow…' })).toHaveCount(0);
		await look(page, 'hidden');
		await call(ctx, 'PUT', `/api/v1/users/${viewer.id}`, { role_names: ['admin'] });
		await page.clock.fastForward('00:11');
		await look(page, 'visible');
		await expect(page.getByRole('button', { name: 'Allow…' })).toBeVisible();
		await expect(ask).toHaveCount(0);
		await page.unrouteAll({ behavior: 'ignoreErrors' });
	} finally {
		await context.close();
		await viewer.cleanup();
		await ctx.dispose();
	}
});

test('where an agent is made, the model it would stop on is named once', async ({ page }) => {
	await fakeSource(page, { allowed: true }, { tool_results_held: false, location: 'local', tool_results_held_from: ['far'], agents_held: { name: 'Far', location: 'external' } });
	const allowed = { allowed: true };
	await page.route('**/api/v1/tasks/capabilities', (route) => route.fulfill({ json: { enabled: true, model: 'Far', actions: true, events: [], can: { create: allowed, draft: allowed, manage_alert_sources: allowed } } }));
	await page.route('**/api/v1/task-drafts/d1', (route) => route.fulfill({ json: { id: 'd1', name: 'Watch the logs', prompt: 'Look for errors.', trigger: { type: 'manual' }, reads: [{ binding: { source: 'kelp-home', action: 'query_logs', title: 'Query logs', risk: 0, approvals: 0, approvers: [] }, plugin: 'kelp', reason: '', delivers_results: false }], model_warning: 'Its runs would stop, because of Far.', runs_on: { id: 'far', name: 'Far', default: true } } }));
	await page.goto('/agents/new?draft=d1');
	await expect(page.getByText("Far runs outside your network, so Marmot won't give it live data.")).toBeVisible();
	await expect(page.getByText('Its runs would stop')).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Allow…' })).toBeVisible();
});
