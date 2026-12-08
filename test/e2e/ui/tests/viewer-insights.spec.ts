import { test, expect, type APIRequestContext } from '@playwright/test';
import { api, createViewer, signIn, type Viewer } from './fixtures';

// Kept apart from viewer.spec.ts so the Go side reports it as its own test (core/ui_test.go TestUIViewerInsights): the role grants metrics:view, so Insights must open, or at worst say plainly what the viewer may not see, never fall over.
test.use({ storageState: { cookies: [], origins: [] } });

let ctx: APIRequestContext;
let viewer: Viewer;

test.beforeAll(async () => {
	ctx = await api();
	viewer = await createViewer(ctx);
});

test.afterAll(async () => {
	await viewer?.cleanup();
	await ctx?.dispose();
});

test('a viewer opens Insights without the error page', async ({ page }) => {
	const errors: string[] = [];
	page.on('pageerror', (e) => errors.push(e.message));
	await signIn(page, viewer.username, viewer.password);
	await page.goto('/insights');
	await expect(page.getByRole('heading', { level: 1 }).first()).toHaveText(/^(Insights|You don't have access to .+)$/);
	await expect(page.getByRole('heading', { name: 'Marmot could not finish this request' })).toHaveCount(0);
	expect(errors).toEqual([]);
});
