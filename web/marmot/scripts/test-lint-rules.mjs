/**
 * Runs the component library and token rules (R-DS-1, R-DS-2) against their fixtures in
 * eslint-rules/fixtures with the real ESLint config: `<rule>.pass.svelte` must raise nothing from
 * the rule and `<rule>.fail.svelte` must raise it at least once. Each fixture is linted as if it sat
 * under src/routes, where the rules apply. Part of `pnpm run lint`.
 *
 *   node scripts/test-lint-rules.mjs
 */

import { readFileSync, readdirSync } from 'fs';
import { dirname, join } from 'path';
import { fileURLToPath } from 'url';
import { ESLint } from 'eslint';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const fixtures = join(root, 'eslint-rules', 'fixtures');

// Fixture name prefix to the ESLint rule it exercises
const RULES = {
	'design-raw-colour': 'marmot/design-raw-colour',
	'design-raw-length': 'marmot/design-raw-length',
	'design-inline-colour': 'marmot/design-inline-colour',
	'no-restricted-classes': 'better-tailwindcss/no-restricted-classes',
	'no-restricted-html-elements': 'svelte/no-restricted-html-elements'
};

const eslint = new ESLint({ cwd: root });
const files = readdirSync(fixtures).filter((f) => /\.(pass|fail)\.svelte$/.test(f));
let failed = 0;

for (const [prefix, ruleId] of Object.entries(RULES)) {
	for (const kind of ['pass', 'fail']) {
		const name = `${prefix}.${kind}.svelte`;
		if (!files.includes(name)) {
			console.log(`missing fixture ${name}`);
			failed++;
			continue;
		}
		const [result] = await eslint.lintText(readFileSync(join(fixtures, name), 'utf8'), {
			filePath: join(root, 'src', 'routes', '__lint_fixture__', name)
		});
		const hits = result.messages.filter((m) => m.ruleId === ruleId);
		const fatal = result.messages.filter((m) => m.fatal);
		const ok = fatal.length === 0 && (kind === 'pass' ? hits.length === 0 : hits.length > 0);
		if (!ok) {
			failed++;
			console.log(`FAIL ${name}: expected ${kind === 'pass' ? 'no' : 'at least one'} ${ruleId}`);
			for (const m of [...fatal, ...hits]) console.log(`  ${m.line}: ${m.message}`);
		}
	}
}

const total = Object.keys(RULES).length * 2;
console.log(`lint rule fixtures: ${total - failed} of ${total} passed`);
if (failed) process.exit(1);
