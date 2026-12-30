import { expect, test, type Page } from '@playwright/test';
import { checkA11y } from './a11y';

// The dialog that connects a model, from Settings and from Home. What the services would answer is given here, so no key leaves the browser for one of them.

type Json = Record<string, any>;
const perModel = { allowed: 'per_model', untraced: 'sensitive', continue_on: '', chosen: false };
const hosted = { id: 'm1', name: 'Kelp', protocol: 'openai', base_url: 'https://api.deepseek.com', model: 'kelp-large', context_tokens: 65536, max_output_tokens: 0, effort: '', location: 'external', private_data: 'allowed', has_api_key: true, read_only: false };

async function fake(page: Page, { rule = perModel as Json, models = [] as Json[], where = {} as Record<string, Json>, slow = 0 } = {}) {
	const sent = { asked: [] as Json[], saved: [] as Json[] };
	const get = (path: string, json: unknown) => page.route(path, (r) => (r.request().method() === 'GET' ? r.fulfill({ json }) : r.fallback()));
	await get('**/api/v1/models', { models, managed: false });
	await get('**/api/v1/models/found', { models: [], ollama_address: 'http://localhost:11434/v1' });
	await get('**/api/v1/models/sensitive-data', rule);
	await get('**/api/v1/models/defaults', { chat_model_id: '', tasks_model_id: '', chat_in_use_id: models[0]?.id, tasks_in_use_id: models[0]?.id });
	await page.route('**/api/v1/models/offered', (r) => {
		const to = r.request().postDataJSON();
		sent.asked.push(to);
		return r.fulfill({ json: { models: ['kelp-large', 'kelp-small'].map((id) => ({ id, context_tokens: 65536 })), suggested: 'kelp-large', base_url: to.base_url } });
	});
	await page.route('**/api/v1/models/suggest-location', async (r) => {
		const { base_url, model } = r.request().postDataJSON();
		if (slow) await new Promise((done) => setTimeout(done, slow));
		const local = { location_suggested: 'local', location_reason: '', location_reason_code: 'this_machine' };
		const away = { location_suggested: 'external', location_reason: '', location_reason_code: 'not_your_network' };
		await r.fulfill({ json: where[model] ?? (/localhost/.test(base_url) ? local : away) });
	});
	await page.route('**/api/v1/models/test', (r) => r.fulfill({ json: { ok: true, message: '', latency_ms: 1, server_context_tokens: 65536 } }));
	const save = (r: any) => {
		const body = r.request().postDataJSON();
		sent.saved.push(body);
		return r.fulfill({ json: { ...hosted, ...body, id: 'm1', last_test_ok: true } });
	};
	await page.route('**/api/v1/models', (r) => (r.request().method() === 'POST' ? save(r) : r.fallback()));
	await page.route('**/api/v1/models/m1', save);
	return sent;
}

const dialog = (page: Page) => page.locator('mm-dialog').filter({ has: page.getByRole('radiogroup', { name: 'Who runs the model?' }) });
const runner = (page: Page, name: string) => dialog(page).getByRole('radio', { name });
const key = (page: Page) => dialog(page).getByRole('textbox', { name: /^API key/ });
const address = (page: Page) => dialog(page).getByRole('textbox', { name: 'Address' });
const box = (page: Page) => dialog(page).getByRole('checkbox', { name: "Don't send private data to this model" });
const save = (page: Page, name = 'Add model') => dialog(page).getByRole('button', { name }).click();
const settings = async (page: Page) => {
	await page.goto('/settings/models');
	await expect(runner(page, 'OpenAI')).toBeVisible();
};

test.afterEach(async ({ page }) => {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
});

test('nobody is chosen at first, and a key goes nowhere before somebody is', async ({ page }) => {
	const sent = await fake(page);
	await settings(page);
	await expect(dialog(page).getByRole('radio')).toHaveCount(10);
	await expect(dialog(page).getByRole('radio', { checked: true })).toHaveCount(0);
	await expect(address(page)).toHaveCount(0);
	await expect(box(page)).toHaveCount(0);
	await checkA11y(page, '/settings/models adding a model');
	await key(page).fill('sk-kestrel-77');
	await save(page);
	await expect(dialog(page).getByText('Choose who runs the model.')).toBeVisible();
	expect([sent.asked, sent.saved]).toEqual([[], []]);

	// It was typed for whoever is chosen now, and for nobody after them
	await runner(page, 'DeepSeek').check({ force: true });
	await expect(key(page)).toHaveValue('sk-kestrel-77');
	await expect.poll(() => sent.asked.length).toBe(1);
	expect(sent.asked[0]).toMatchObject({ base_url: 'https://api.deepseek.com', api_key: 'sk-kestrel-77' });
	await runner(page, 'Groq').check({ force: true });
	await expect(key(page)).toHaveValue('');
	await runner(page, 'Another service').check({ force: true });
	await address(page).fill('https://gateway.example.test/v1');
	await address(page).press('Tab');
	await expect.poll(() => sent.asked.length).toBe(2);
	expect(sent.asked[1].api_key).toBeUndefined();
});

for (const from of ['Settings', 'Home'])
	test(`a hosted model takes a choice and a key, from ${from}`, async ({ page }) => {
		const sent = await fake(page);
		if (from === 'Settings') await settings(page);
		else {
			await page.setViewportSize({ width: 390, height: 844 });
			await page.route('**/api/v1/assistant/status', (r) => r.fulfill({ json: { available: false, reason: 'no_model' } }));
			await page.route('**/api/v1/ingestion/schedules?*', (r) => r.fulfill({ json: { schedules: [{ id: 'p1', name: 'shop', plugin_id: 'kelp', last_run_status: 'running' }], total: 1 } }));
			await page.route('**/api/v1/users/me/connected-apps', (r) => r.fulfill({ json: { apps: [] } }));
			await page.goto('/');
			await page.getByRole('button', { name: 'Connect a model' }).last().click();
		}
		// By keyboard alone
		await runner(page, 'Anthropic').focus();
		await page.keyboard.press('ArrowRight');
		await expect(runner(page, 'DeepSeek')).toBeChecked();
		await page.keyboard.press('Tab');
		await expect(key(page)).toBeFocused();
		await page.keyboard.type('kestrel-key-77');
		await expect(dialog(page).getByRole('combobox', { name: 'Model' })).toHaveValue('kelp-large');
		await expect(address(page)).toBeHidden();
		await expect(box(page)).not.toBeChecked();
		await expect(dialog(page).getByText(/contract|Where it runs/).filter({ visible: true })).toHaveCount(0);
		await checkA11y(page, `connecting a hosted model from ${from}`);
		if (from === 'Home') {
			const wide = await dialog(page).evaluate((d) => d.scrollWidth > d.clientWidth + 1 || document.documentElement.scrollWidth > innerWidth);
			expect(wide, 'nothing is wider than a phone').toBe(false);
			await box(page).focus();
			await page.keyboard.press('Space');
			await expect(box(page)).toBeChecked();
		}
		await save(page);
		await expect.poll(() => sent.saved.length).toBe(1);
		expect(sent.saved[0]).toMatchObject({ protocol: 'openai', base_url: 'https://api.deepseek.com', model: 'kelp-large', location: 'external', private_data: from === 'Home' ? 'withheld' : 'allowed', api_key: 'kestrel-key-77' });
	});

test('a key whose service is certain chooses it, until a person does', async ({ page }) => {
	const sent = await fake(page);
	await settings(page);
	await key(page).fill(`sk-or-v1-${'0123456789abcdef'.repeat(4)}`);
	await expect(runner(page, 'OpenRouter')).toBeChecked();
	await expect.poll(() => sent.asked.at(-1)?.base_url).toBe('https://openrouter.ai/api/v1');
	await runner(page, 'Another service').check({ force: true });
	await expect(key(page)).toHaveValue('');
	await expect(address(page)).toHaveValue('');
});

test('a local model is asked nothing of private data, unless its name says that it runs elsewhere', async ({ page }) => {
	const elsewhere = { location_suggested: 'external', location_reason: '', location_reason_code: 'hosted_behind_local' };
	const sent = await fake(page, { where: { 'kelp:cloud': elsewhere }, slow: 500 });
	await settings(page);
	await runner(page, 'Your own machine or network').check({ force: true });
	await address(page).fill('http://localhost:1/v1');
	await address(page).press('Tab');
	const model = dialog(page).getByRole('combobox', { name: 'Model' });
	await expect(model).toHaveValue('kelp-large');
	await page.waitForTimeout(1200);
	await expect(box(page)).toHaveCount(0);

	// Found out only while saving, so the box is shown before anything is saved
	await model.fill('kelp:cloud');
	await page.keyboard.press('Escape');
	await model.press('Tab');
	await save(page);
	await expect(box(page)).toBeFocused();
	expect(sent.saved).toHaveLength(0);
	await save(page);
	await expect.poll(() => sent.saved.length).toBe(1);
	expect(sent.saved[0]).toMatchObject({ model: 'kelp:cloud', location: 'external', private_data: 'allowed' });
});

test('a local model is saved as local, with nothing said of private data', async ({ page }) => {
	const sent = await fake(page);
	await settings(page);
	await runner(page, 'Your own machine or network').check({ force: true });
	await address(page).fill('localhost:1/v1');
	await address(page).press('Tab');
	await expect(dialog(page).getByRole('combobox', { name: 'Model' })).toHaveValue('kelp-large');
	await save(page);
	await expect.poll(() => sent.saved.length).toBe(1);
	expect(sent.saved[0]).toMatchObject({ base_url: 'http://localhost:1/v1', location: 'local' });
	expect(sent.saved[0]).not.toHaveProperty('private_data');
});

test('a stricter rule for everyone ticks the box, holds it and says why', async ({ page }) => {
	const sent = await fake(page, { rule: { ...perModel, allowed: 'local', chosen: true } });
	await settings(page);
	await runner(page, 'Groq').check({ force: true });
	await key(page).fill('kestrel-key-77');
	await expect(box(page)).toBeChecked();
	await expect(box(page)).toBeDisabled();
	await expect(dialog(page).getByText('This Marmot only lets local models have it.')).toBeVisible();
	await expect(dialog(page).getByRole('combobox', { name: 'Model' })).toHaveValue('kelp-large');
	await save(page);
	await expect.poll(() => sent.saved.length).toBe(1);
	expect(sent.saved[0]).not.toHaveProperty('private_data');
});

test('a connected model keeps its choice, and another address asks again', async ({ page }) => {
	const sent = await fake(page, { models: [hosted] });
	await page.goto('/settings/models');
	const edit = async () => {
		await page.getByRole('button', { name: 'Actions for Kelp' }).click();
		await page.getByRole('menuitem', { name: 'Edit' }).click();
	};
	await edit();
	await expect(runner(page, 'DeepSeek')).toBeChecked();
	await expect(box(page)).not.toBeChecked();
	await dialog(page).getByRole('button', { name: 'More settings' }).click();
	await dialog(page).getByRole('textbox', { name: 'Name' }).fill('Kelp two');
	await save(page, 'Save model');
	await expect.poll(() => sent.saved.length).toBe(1);
	expect(sent.saved[0]).not.toHaveProperty('private_data');
	expect(sent.saved[0]).toMatchObject({ name: 'Kelp two', location: 'external' });

	await page.reload();
	await edit();
	await runner(page, 'OpenAI').check({ force: true });
	await expect(box(page)).toBeVisible();
	await save(page, 'Save model');
	await expect(dialog(page).getByText('This service needs a key.')).toBeVisible();
	expect(sent.saved, 'the stored key is for the other company').toHaveLength(1);
	expect(sent.asked.some((a) => a.base_url.includes('openai.com'))).toBe(false);
	await key(page).fill('kestrel-key-78');
	await box(page).check({ force: true });
	await expect(dialog(page).getByRole('combobox', { name: 'Model' })).toHaveValue('kelp-large');
	await save(page, 'Save model');
	await expect.poll(() => sent.saved.length).toBe(2);
	expect(sent.saved[1]).toMatchObject({ base_url: 'https://api.openai.com/v1', private_data: 'withheld', api_key: 'kestrel-key-78' });
});

const more = (page: Page) => dialog(page).getByRole('button', { name: 'More settings' });

test('a local model has the box under More settings, and a ticked one never goes away by itself', async ({ page }) => {
	const elsewhere = { location_suggested: 'external', location_reason: '', location_reason_code: 'hosted_behind_local' };
	const sent = await fake(page, { where: { 'kelp:cloud': elsewhere } });
	await settings(page);
	await runner(page, 'Your own machine or network').check({ force: true });
	await address(page).fill('http://localhost:1/v1');
	await address(page).press('Tab');
	const model = dialog(page).getByRole('combobox', { name: 'Model' });
	await expect(model).toHaveValue('kelp-large');
	await expect(box(page)).toBeHidden();
	await more(page).click();
	await expect(box(page)).toBeVisible();
	await expect(box(page)).not.toBeChecked();
	await more(page).click();

	// Ticked for a name that shows a hosted model, then the same proxy under a name that shows nothing
	await model.fill('kelp:cloud');
	await page.keyboard.press('Escape');
	await model.press('Tab');
	await expect(box(page)).toBeVisible();
	await box(page).check({ force: true });
	await model.fill('kelp-plain');
	await page.keyboard.press('Escape');
	await model.press('Tab');
	await page.waitForTimeout(800);
	await expect(box(page)).toBeVisible();
	await expect(box(page)).toBeChecked();
	await save(page);
	await expect.poll(() => sent.saved.length).toBe(1);
	expect(sent.saved[0]).toMatchObject({ model: 'kelp-plain', location: 'local', private_data: 'withheld' });
});

test('a model nobody said anything of is not opened by a change of its address', async ({ page }) => {
	const unplaced = { ...hosted, base_url: 'http://localhost:1/v1', location: undefined, private_data: undefined, has_api_key: false, location_suggested: 'local' };
	const sent = await fake(page, { models: [unplaced] });
	await page.goto('/settings/models');
	await page.getByRole('button', { name: 'Actions for Kelp' }).click();
	await page.getByRole('menuitem', { name: 'Edit' }).click();
	await expect(box(page)).toBeChecked();
	await address(page).fill('http://localhost:2/v1');
	await address(page).press('Tab');
	await page.waitForTimeout(800);
	await expect(box(page)).toBeChecked();
	await save(page, 'Save model');
	await expect.poll(() => sent.saved.length).toBe(1);
	expect(sent.saved[0]).toMatchObject({ base_url: 'http://localhost:2/v1', private_data: 'withheld' });
});

test('under a stricter rule the form says that a model counts as local, until someone says where it runs', async ({ page }) => {
	await fake(page, { rule: { ...perModel, allowed: 'local', chosen: true } });
	await settings(page);
	await runner(page, 'Your own machine or network').check({ force: true });
	await address(page).fill('http://localhost:1/v1');
	await address(page).press('Tab');
	const counts = dialog(page).getByText('This model counts as local');
	await expect(counts).toBeVisible();
	await more(page).click();
	await dialog(page).getByRole('combobox', { name: 'Where it runs' }).click();
	await page.getByRole('option', { name: 'External' }).click();
	await expect(counts).toHaveCount(0);
	await expect(box(page)).toBeChecked();
	await expect(box(page)).toBeDisabled();
});

test('a key that one service took does not follow to another address', async ({ page }) => {
	const sent = await fake(page);
	await settings(page);
	await runner(page, 'Another service').check({ force: true });
	await address(page).fill('https://gateway.example.test/v1');
	await address(page).press('Tab');
	await key(page).fill('kestrel-key-77');
	await key(page).press('Tab');
	await expect.poll(() => sent.asked.at(-1)?.api_key).toBe('kestrel-key-77');
	await expect(dialog(page).getByRole('combobox', { name: 'Model' })).toHaveValue('kelp-large');
	// The same service under another path is still the one the key is for
	await address(page).fill('https://gateway.example.test/v2');
	await address(page).press('Tab');
	await expect.poll(() => sent.asked.at(-1)?.base_url).toBe('https://gateway.example.test/v2');
	expect(sent.asked.at(-1)?.api_key).toBe('kestrel-key-77');
	await address(page).fill('https://other.example.test/v1');
	await address(page).press('Tab');
	await expect(key(page)).toHaveValue('');
	await expect.poll(() => sent.asked.at(-1)?.base_url).toBe('https://other.example.test/v1');
	expect(sent.asked.filter((a) => a.base_url.includes('other.example')).some((a) => a.api_key)).toBe(false);
});
