import { test, expect } from '@playwright/test';
import { api, call, uniq } from './fixtures';

test('an invitation opens in a browser that still holds an old session', async ({ browser }) => {
	const ctx = await api();
	const word = uniq('uiinvite');
	const invited = await call(ctx, 'POST', '/api/v1/users/invites', { email: `${word}@example.com`, name: word, role_names: ['user'] }, 201);
	const context = await browser.newContext({ storageState: { cookies: [], origins: [] } });
	try {
		await context.addInitScript(() => {
			if (!sessionStorage.getItem('seeded')) localStorage.setItem('jwt', 'a.e30.b');
			sessionStorage.setItem('seeded', 'yes');
		});
		const page = await context.newPage();
		await page.goto(`/invite/${invited.token}`);
		// The answers to the old token have come back once it is gone.
		await expect.poll(() => page.evaluate(() => localStorage.getItem('jwt'))).toBeNull();
		await page.waitForTimeout(1_000);
		await expect(page).toHaveURL(/\/invite\//);
		await expect(page.getByRole('textbox', { name: 'New password', exact: true })).toBeVisible();
	} finally {
		await context.close();
		await ctx.fetch(`/api/v1/users/invites/${invited.user.id}`, { method: 'DELETE' });
	}
});
