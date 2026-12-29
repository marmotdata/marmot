import { test, expect } from '@playwright/test';
import { checkA11y } from './a11y';

// Runs alone, against a Marmot started from deploy/quickstart/compose.yaml that nobody has set up yet. MARMOT_SETUP_LINK is what its `marmot setup-link` printed, or only Marmot's address to go in as the first visitor without a link.
const link = process.env.MARMOT_SETUP_LINK ?? '';

test('a setup link takes one field to a signed-in Home', async ({ page }) => {
	// Kept from an earlier Marmot at the same address.
	await page.addInitScript(() => {
		if (!sessionStorage.getItem('seeded')) localStorage.setItem('jwt', 'a.e30.b');
		sessionStorage.setItem('seeded', 'yes');
	});
	const password = page.getByRole('textbox', { name: 'Password' });
	await page.goto('/discover');
	await expect(page.getByRole('heading', { name: 'Choose your password', level: 1 })).toBeVisible();
	await expect(page.getByText('marmot setup-link')).toHaveCount(0);
	// Each document starts with the token of the earlier Marmot again.
	await page.evaluate(() => {
		sessionStorage.clear();
	});
	await page.goto('about:blank');
	await page.goto(link);
	await page.waitForTimeout(2_000);

	await expect(page.getByRole('heading', { name: 'Choose your password', level: 1 })).toBeVisible();
	await expect(page.getByRole('textbox')).toHaveCount(1);
	await expect(password).toBeFocused();
	await checkA11y(page, '/setup');
	await password.fill('short');
	await password.press('Enter');
	await expect(page.locator('mm-text-field').getByText('Use at least 8 characters.')).toBeVisible();
	await password.fill('a password of my own');
	await password.press('Enter');
	await expect(page.getByRole('button', { name: /^Account menu for / })).toBeVisible();
	await expect(page).toHaveURL(/\/$/);

	// The link has ended, and leads to where the person already is.
	await page.goto(link);
	await expect(page).toHaveURL(/\/$/);
});
