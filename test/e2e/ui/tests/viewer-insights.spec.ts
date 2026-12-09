import { test, expect, type APIRequestContext } from '@playwright/test';
import { api, createViewer, signIn, uniq, type Viewer } from './fixtures';

// Kept apart from viewer.spec.ts so the Go side reports it as its own test (core/ui_test.go TestUIViewerInsights): the role grants metrics:view, so Insights must open, or at worst say plainly what the viewer may not see, never fall over.
test.use({ storageState: { cookies: [], origins: [] } });

let ctx: APIRequestContext;
let viewer: Viewer;
// A search that finds nothing, run both plain and filtered, so the top-queries endpoint returns it as two rows (one per query_type) under one query text
const unanswered = uniq('vinsqx');

test.beforeAll(async () => {
	ctx = await api();
	viewer = await createViewer(ctx);
	// Ten of each so the rows rank inside the eight the panel asks for on a stack other journeys have already searched
	for (let i = 0; i < 10; i++) {
		for (const path of [`/api/v1/search?q=${unanswered}`, `/api/v1/search?q=${unanswered}&types=asset`]) {
			const res = await ctx.get(path);
			expect(res.status(), `GET ${path}`).toBe(200);
		}
	}
	// Metrics are flushed to the database every few seconds
	const end = new Date(Date.now() + 3_600_000).toISOString();
	const start = new Date(Date.now() - 86_400_000).toISOString();
	await expect
		.poll(
			async () => {
				const res = await ctx.get(`/api/v1/metrics/top-queries?start=${start}&end=${end}&limit=8&zero_results=true`);
				const rows = (await res.json()) as { query: string; query_type: string }[];
				return rows.filter((r) => r.query === unanswered).map((r) => r.query_type).sort();
			},
			{ timeout: 30_000 }
		)
		.toEqual(['filtered', 'full_text']);
});

test.afterAll(async () => {
	await viewer?.cleanup();
	await ctx?.dispose();
});

test('a viewer opens Insights without the error page', async ({ page }) => {
	const errors: string[] = [];
	page.on('pageerror', (e) => errors.push(e.message));
	page.on('console', (m) => void (m.type() === 'error' && /each_key_duplicate/.test(m.text()) && errors.push(m.text())));
	await signIn(page, viewer.username, viewer.password, viewer.ownPassword);
	await page.goto('/insights');
	const failed = page.getByRole('heading', { name: 'Marmot could not finish this request' });
	const row = page.getByRole('link', { name: unanswered, exact: true });
	// Wait until the usage panels have loaded or the page has fallen over, so the checks below see the settled page
	await expect(row.or(failed).first()).toBeVisible();
	await expect(failed).toHaveCount(0);
	expect(errors).toEqual([]);
	await expect(page.getByRole('heading', { level: 1 }).first()).toHaveAccessibleName(/^(Insights|You don't have access to .+)$/);
	// The two rows for one query text are one search to the reader, so the unanswered searches panel lists it once
	await expect(row).toHaveCount(1);
});
