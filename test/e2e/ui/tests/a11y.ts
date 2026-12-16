import { appendFileSync, readFileSync } from 'node:fs';
import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Page } from '@playwright/test';

// Accessibility check run on every page a journey visits: axe-core over the whole page, open shadow roots included. Only serious and critical violations count. Violations already known on a page are listed by rule in a11y-baseline.json and do not fail; a rule not listed for the page fails. A listed rule the page did not show is reported as an a11y-baseline-not-seen annotation, which core/ui_test.go logs.
// E2E_A11Y_RECORD=<file> appends what each page shows to that file as JSON lines and fails nothing, for writing the baseline from a run; it is never set in the gate.

interface Baseline {
	pages: Record<string, Record<string, number>>;
}

const baseline: Baseline = JSON.parse(readFileSync(new URL('../a11y-baseline.json', import.meta.url), 'utf8'));
const counted = new Set(['serious', 'critical']);

export async function checkA11y(page: Page, key: string): Promise<void> {
	await test.step(`accessibility: ${key}`, async () => {
		// Panels that load their data after the page settle once the requests stop; a page that keeps a request open is checked after two seconds anyway.
		await page.waitForLoadState('networkidle', { timeout: 2_000 }).catch(() => undefined);
		// Colours checked mid-transition differ from run to run, so let a transition that the last change starts begin (two frames) and then wait, at most two seconds, for running animations to end.
		await page.evaluate(async () => {
			await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
			await Promise.race([Promise.all(document.getAnimations().map((a) => a.finished.catch(() => undefined))), new Promise((r) => setTimeout(r, 2000))]);
		});
		const result = await new AxeBuilder({ page }).analyze();
		const seen: Record<string, number> = {};
		const detail: string[] = [];
		for (const v of result.violations) {
			if (!counted.has(v.impact ?? '')) continue;
			seen[v.id] = v.nodes.length;
			detail.push(`${v.id} (${v.impact}, ${v.nodes.length} nodes): ${v.help}; first: ${v.nodes[0]?.target.join(' ')}`);
		}
		const record = process.env.E2E_A11Y_RECORD;
		if (record) {
			appendFileSync(record, JSON.stringify({ page: key, rules: seen, detail }) + '\n');
			return;
		}
		const known = baseline.pages[key] ?? {};
		const added = Object.keys(seen).filter((id) => !(id in known)).sort();
		const gone = Object.keys(known).filter((id) => !(id in seen)).sort();
		expect(added, `new serious or critical accessibility violations on "${key}":\n${detail.filter((d) => added.includes(d.split(' ')[0])).join('\n')}`).toEqual([]);
		// A baselined rule the page did not show this time is reported, not failed: some pages show a violation only in some states (a disabled button that is enabled a moment later, an empty state on an empty catalog), and the baseline is burned down by hand.
		for (const id of gone) test.info().annotations.push({ type: 'a11y-baseline-not-seen', description: `${key}: ${id}` });
	});
}
