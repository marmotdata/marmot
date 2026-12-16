import { test as setup, expect } from '@playwright/test';
import { checkA11y } from './a11y';

const user = process.env.MARMOT_ADMIN_USER || 'admin';
const password = process.env.MARMOT_ADMIN_PASSWORD ?? '';

setup('a wrong password is refused and the right one signs in', async ({ page }) => {
	await page.goto('/login');
	await expect(page.getByRole('heading', { name: 'Sign in', level: 1 })).toBeVisible();
	await checkA11y(page, '/login');

	await page.getByRole('textbox', { name: 'Username' }).fill(user);
	await page.getByRole('textbox', { name: 'Password' }).fill(password + '-wrong');
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page.getByText('The username or password is incorrect. Check both and try again.')).toBeVisible();
	await expect(page).toHaveURL(/\/login/);
	// The button stays disabled, its label dimmed, until the failed request settles.
	await expect(page.getByRole('button', { name: 'Sign in' })).toBeEnabled();
	await checkA11y(page, '/login wrong password');

	await page.getByRole('textbox', { name: 'Password' }).fill(password);
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page.getByRole('heading', { level: 1, name: /^Welcome to Marmot/ })).toBeVisible();
	await expect(page.getByRole('button', { name: /^Account menu for / })).toBeVisible();
	await checkA11y(page, '/');
	await page.context().storageState({ path: '.auth/admin.json' });
});
