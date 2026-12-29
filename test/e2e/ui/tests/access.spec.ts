import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { api, call, createViewer, seed, signIn, type Viewer } from './fixtures';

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

// Playwright's tabs are always in sight, so the page is told that it went and came back, more than a minute later by its own clock.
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
	await page.clock.fastForward('01:01');
	await look(page, 'visible');
}

// Anything that reloads the page or signs in again loses the mark or changes the token.
const mark = (page: Page) =>
	page.evaluate(() => {
		(window as any).sameDocument = true;
		return localStorage.getItem('jwt');
	});
const marked = (page: Page) => page.evaluate(() => ((window as any).sameDocument ? localStorage.getItem('jwt') : 'reloaded'));

test('Query opens once an admin gives the role, and closes once it is taken away, in the same tab and sign-in', async ({ page }) => {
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

	await awayWhile(page, () => setRoles(['user']));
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
