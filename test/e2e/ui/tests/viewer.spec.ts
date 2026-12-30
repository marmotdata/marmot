import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import { api, createViewer, pageText, permissionIds, permissionPattern, signIn, type Viewer } from './fixtures';
import { checkA11y } from './a11y';

// RULES.md R-UI-3: navigation and pages are shown to everyone, a page the viewer may not use says so plainly, and raw permission names never appear.
test.use({ storageState: { cookies: [], origins: [] } });

let ctx: APIRequestContext;
let viewer: Viewer;
let ids: string[];

test.beforeAll(async () => {
	ctx = await api();
	viewer = await createViewer(ctx);
	ids = await permissionIds(ctx);
	expect(ids).toContain('assets:manage');
});

test.afterAll(async () => {
	await viewer?.cleanup();
	await ctx?.dispose();
});

async function navLinks(page: Page): Promise<{ main: string[]; settings: string[] }> {
	await page.goto('/settings');
	const main = page.getByRole('navigation', { name: 'Main' });
	const settings = page.getByRole('navigation', { name: 'Settings' });
	await expect(settings.getByRole('link', { name: 'Members' })).toBeVisible();
	return { main: linkNames(await main.ariaSnapshot()), settings: linkNames(await settings.ariaSnapshot()) };
}

// linkNames reads link names from an ARIA snapshot, since the links' text sits in design-system shadow DOM that textContent does not reach.
function linkNames(snapshot: string): string[] {
	return [...snapshot.matchAll(/- link "([^"]+)"/g)].map((m) => m[1]);
}

async function noPermissionIds(page: Page, where: string): Promise<void> {
	const text = await pageText(page);
	const leaked = ids.filter((id) => new RegExp(`(^|[^a-z_:])${id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}($|[^a-z_:])`).test(text));
	expect([...new Set([...leaked, ...(text.match(permissionPattern) ?? [])])], `permission ids in the text of ${where}`).toEqual([]);
}

const restricted: [path: string, thing: string][] = [
	['/settings/members', 'members'],
	['/settings/service-accounts', 'service accounts'],
	['/settings/roles', 'roles'],
	['/settings/authentication', 'authentication'],
	['/settings/system', 'system'],
	['/query', 'queries'],
	['/query-audit', 'the query audit']
];

test('a viewer sees the same navigation as an admin, a plain no-access state on restricted pages and no permission ids', async ({ page, browser }) => {
	const admin = await browser.newContext({ storageState: '.auth/admin.json' });
	const adminNav = await navLinks(await admin.newPage());
	await admin.close();
	expect(adminNav.settings).toEqual(expect.arrayContaining(['Members', 'Teams', 'Service accounts', 'Roles', 'Authentication', 'Plugins', 'Integrations', 'System']));

	await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
	await expect(page.getByRole('button', { name: `Account menu for Viewer ${viewer.username}` })).toBeVisible();
	await checkA11y(page, 'viewer /');
	await noPermissionIds(page, '/');

	const viewerNav = await navLinks(page);
	expect(viewerNav).toEqual(adminNav);
	await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible();
	await checkA11y(page, 'viewer /settings');
	await noPermissionIds(page, '/settings');

	for (const [path, thing] of restricted) {
		await page.goto(path);
		await expect(page.getByRole('heading', { name: `You don't have access to ${thing}` }), path).toBeVisible();
		// Queries have a role of their own to ask for, so that page names it
		const next = path === '/query' ? 'An administrator can give you the analyst role, which lets you query data.' : 'Ask an admin to give you access.';
		await expect(page.getByText(next), path).toBeVisible();
		// The sidebar's links are slotted into its shadow DOM, so they are read from the accessibility tree rather than found as descendants.
		expect(linkNames(await page.getByRole('navigation', { name: 'Main' }).ariaSnapshot()), path).toEqual(adminNav.main);
		if (path.startsWith('/settings/')) {
			expect(linkNames(await page.getByRole('navigation', { name: 'Settings' }).ariaSnapshot()), path).toEqual(adminNav.settings);
		}
		await checkA11y(page, `viewer ${path}`);
		await noPermissionIds(page, path);
	}

	// A section the role does grant opens normally.
	await page.goto('/settings/teams');
	await expect(page.getByRole('heading', { level: 1, name: 'Teams' })).toBeVisible();
	await expect(page.getByRole('heading', { name: /^You don't have access/ })).toHaveCount(0);
	await checkA11y(page, 'viewer /settings/teams');
	await noPermissionIds(page, '/settings/teams');
});
