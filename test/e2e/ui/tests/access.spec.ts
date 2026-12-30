import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { api, call, createViewer, seed, signIn, uniq, type Viewer } from './fixtures';

test.use({ storageState: { cookies: [], origins: [] } });

let ctx: APIRequestContext;
let viewer: Viewer;

test.beforeEach(async () => {
	ctx = await api();
	viewer = await createViewer(ctx);
});

test.afterEach(async () => {
	await viewer?.cleanup();
	await ctx?.dispose();
});

const setRoles = (roles: string[]) => call(ctx, 'PUT', `/api/v1/users/${viewer.id}`, { role_names: roles });

// Playwright's tabs are always in sight, so the page is told that it went and came back, more than ten seconds later by its own clock.
async function look(page: Page, state: 'hidden' | 'visible'): Promise<void> {
	await page.evaluate((s) => {
		Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => s });
		Object.defineProperty(document, 'hidden', { configurable: true, get: () => s === 'hidden' });
		document.dispatchEvent(new Event('visibilitychange'));
	}, state);
}

async function awayWhile(page: Page, change: () => Promise<unknown>): Promise<void> {
	await look(page, 'hidden');
	await change();
	await page.clock.fastForward('00:11');
	await look(page, 'visible');
}

// Waits for the server's answer, so that what stays on the page has outlived it. It is the answer to what the page asks once the role is gone: one it asked for as it opened may still be on its way.
async function takeAway(page: Page, left = 'user'): Promise<void> {
	await look(page, 'hidden');
	await setRoles([left]);
	const asked = page.waitForRequest((r) => r.url().endsWith('/api/v1/users/me'));
	await page.clock.fastForward('00:11');
	await look(page, 'visible');
	const answer = await (await asked).response();
	expect(((await answer!.json()) as { roles: { name: string }[] }).roles.map((r) => r.name)).toEqual([left]);
}

async function openAnew(page: Page, name: string): Promise<void> {
	// The sidebar's links are slotted into its shadow DOM, so they are not found as descendants of its navigation.
	await page.getByRole('link', { name: 'Glossary', exact: true }).first().click();
	await expect(page).toHaveURL(/\/glossary/);
	await page.getByRole('link', { name, exact: true }).first().click();
}

// Anything that reloads the page or signs in again loses the mark or changes the token.
const mark = (page: Page) =>
	page.evaluate(() => {
		(window as any).sameDocument = true;
		return localStorage.getItem('jwt');
	});
const marked = (page: Page) => page.evaluate(() => ((window as any).sameDocument ? localStorage.getItem('jwt') : 'reloaded'));

test('Query opens once an admin gives the role, and once it is taken away it is closed when opened anew, in the same tab and sign-in', async ({ page }) => {
	const noAccess = page.getByRole('heading', { name: "You don't have access to queries" });
	const workspace = page.getByRole('heading', { name: /^(Connect a source to start querying|Turn on querying for a source)$/ }).or(page.getByRole('button', { name: 'Run', exact: true }));

	await page.clock.install();
	await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
	await page.goto('/query');
	await expect(noAccess).toBeVisible();
	const token = await mark(page);

	await awayWhile(page, () => setRoles(['admin']));
	await expect(workspace.first()).toBeVisible();
	await expect(noAccess).toHaveCount(0);

	await takeAway(page);
	await expect(workspace.first()).toBeVisible();
	await openAnew(page, 'Query');
	await expect(noAccess).toBeVisible();
	await expect(workspace).toHaveCount(0);
	expect(await marked(page)).toBe(token);
});

test('what someone is typing stays when they are given more, and an answer that fails changes nothing', async ({ page }) => {
	const catalog = await seed(ctx);
	try {
		await page.clock.install();
		await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
		await page.goto('/discover');
		const search = page.getByRole('combobox', { name: 'Search the catalog' });
		const add = page.getByRole('link', { name: 'New asset' });
		await expect(add).toHaveCount(0);
		await search.click();
		await search.pressSequentially('half a wo');
		const token = await mark(page);

		await awayWhile(page, () => setRoles(['admin']));
		await expect(add).toBeVisible();
		await expect(search).toHaveValue('half a wo');
		await expect(search).toBeFocused();

		for (const status of [500, 401]) {
			const refused = page.waitForResponse((r) => r.url().endsWith('/api/v1/users/me'));
			await page.route('**/api/v1/users/me', (route) => route.fulfill({ status, json: { error: 'no' } }));
			await awayWhile(page, async () => {});
			expect((await refused).status()).toBe(status);
			await page.unroute('**/api/v1/users/me');
			await expect(add).toBeVisible();
			expect(await marked(page)).toBe(token);
		}
	} finally {
		await catalog.cleanup();
	}
});

test('SQL being written stays when the role is taken away, and the page is closed when opened anew', async ({ page }) => {
	const source = { id: 'e2e', name: 'e2e-source', plugin_id: 'postgresql', ingest_on_query: false, table_count: 0, queries_last_week: 0 };
	await page.route('**/api/v1/query/sources?*', (route) => route.fulfill({ json: { sources: [source], total: 1 } }));
	await setRoles(['admin']);
	await page.clock.install();
	await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
	await page.goto('/query');
	// Until the editor has loaded, a stand-in with the same role takes the focus but no typing.
	const editor = page.locator('mm-sql-editor .cm-content');
	await editor.click();
	await editor.pressSequentially('select 42 as half_written');
	const token = await mark(page);

	await takeAway(page);
	await expect(editor).toContainText('select 42 as half_written');
	const refused = page.waitForResponse((r) => r.request().method() === 'POST' && r.url().includes('/api/v1/query'));
	await page.getByRole('button', { name: 'Run query' }).click();
	expect((await refused).status(), 'the server refuses, not the page').toBe(403);
	await awayWhile(page, async () => {});
	await expect(editor).toContainText('select 42 as half_written');
	expect(await marked(page)).toBe(token);

	await openAnew(page, 'Query');
	await expect(page.getByRole('heading', { name: "You don't have access to queries" })).toBeVisible();
});

test('an agent being drafted stays when the role is taken away, and the page is closed when opened anew', async ({ page }) => {
	// The user role may keep agents, so what is left here is a role that may not.
	const reader = uniq('reader');
	const role = await call(ctx, 'POST', '/api/v1/roles', { name: reader, description: 'Reads the catalog', permission_keys: ['assets:view'] });
	try {
		await setRoles(['admin']);
		await page.clock.install();
		await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
		await page.goto('/agents/new');
		const draft = page.getByRole('textbox', { name: 'What should this agent do?' });
		await draft.fill('Every Monday, say which tables');
		const token = await mark(page);

		await takeAway(page, reader);
		await awayWhile(page, async () => {});
		await expect(draft).toHaveValue('Every Monday, say which tables');
		expect(await marked(page)).toBe(token);

		await page.reload();
		await expect(page.getByRole('heading', { name: /^You don't have access/ })).toBeVisible();
		await expect(draft).toHaveCount(0);
	} finally {
		await setRoles(['user']);
		await ctx.fetch(`/api/v1/roles/${role.id}`, { method: 'DELETE' });
	}
});
