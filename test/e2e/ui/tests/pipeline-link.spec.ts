import { test, expect, type Page } from '@playwright/test';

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

async function fake(page: Page) {
	const sent: string[] = [];
	const created: Record<string, unknown>[] = [];
	await page.route('**/api/v1/plugins', async (route) => {
		const res = await route.fetch();
		const data = (await res.json()) as { plugins?: unknown[] };
		const plugin = { id: PLUGIN, name: 'Kelp', description: 'Catalogs a Kelp server.', config_spec: configSpec };
		await route.fulfill({ response: res, json: { ...data, plugins: [...(data.plugins ?? []), plugin, { ...plugin, id: 'wrack', name: 'Wrack' }] } });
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

	await expect(page.getByText('A link filled in this page: Host, User and Schedule. Check it before you enter a secret.')).toBeVisible();
	await expect(page.getByRole('textbox', { name: 'Host' })).toHaveValue('kelp.example.test');
	await expect(page.getByText('Goes to kelp.example.test')).toBeVisible();
	const password = page.locator('[data-field-path="password"] input');
	await expect(password).toHaveValue('');
	await expect(password).toBeFocused();
	await expect(page.getByRole('textbox', { name: 'Token file' })).toHaveValue('');
	expect(page.url()).not.toContain('planted');
	expect(sent).toEqual([]);

	await page.keyboard.type('kelp-e2e-secret');
	await page.getByRole('button', { name: 'Check and continue' }).click();
	await page.getByRole('button', { name: 'Create pipeline' }).click();
	await expect.poll(() => sent).toEqual(['/validate', '/schedules', '/schedules/kelp-1/trigger']);
	expect(created[0]).toMatchObject({
		name: 'kelp-link',
		plugin_id: PLUGIN,
		cron_expression: '0 2 * * *',
		config: { host: 'kelp.example.test', user: 'reader', password: 'kelp-e2e-secret', verify: 'full' }
	});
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
