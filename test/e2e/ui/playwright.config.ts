import { defineConfig, devices } from '@playwright/test';

// The Go test core/ui_test.go runs this suite with the target's MARMOT_URL, admin credentials and API key in the environment.
const baseURL = process.env.MARMOT_URL;
if (!baseURL) throw new Error('MARMOT_URL is not set; run the suite through core/ui_test.go or export the target env file');

export default defineConfig({
	testDir: './tests',
	fullyParallel: false,
	workers: 1,
	// Assertions are never retried; the runner reruns a failed Go test once to tell flaky from failing.
	retries: 0,
	timeout: 60_000,
	expect: { timeout: 10_000 },
	reporter: [['list'], ['json', { outputFile: process.env.E2E_UI_REPORT || 'test-results/report.json' }]],
	use: {
		baseURL,
		screenshot: 'off',
		video: 'off',
		trace: 'off'
	},
	// A Marmot nobody has set up yet has no admin to sign in as, so its journey runs alone.
	projects: process.env.MARMOT_SETUP_LINK ? [{ name: 'setup link', testMatch: /setup-link\.ts/, use: devices['Desktop Chrome'] }] : [
		{ name: 'login', testMatch: /login\.setup\.ts/ },
		{
			name: 'journeys',
			dependencies: ['login'],
			use: { ...devices['Desktop Chrome'], storageState: '.auth/admin.json' }
		}
	]
});
