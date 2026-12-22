/**
 * Holds what the panel hides of a reply while it streams (src/lib/assistant/render.ts, withoutNavigateLine) to the last
 * lines the server turns into a page button (internal/core/assistant/testdata/navigate_lines.json), and checks that a
 * line still being written is hidden only while it could become one. Part of `pnpm run lint`; Node runs the
 * TypeScript directly.
 *
 *   node scripts/test-streaming.mjs
 */

import { readFileSync } from 'fs';
import { dirname, join } from 'path';
import { fileURLToPath } from 'url';
import { Marked } from 'marked';
import { markdownSource, withoutNavigateLine } from '../src/lib/assistant/render.ts';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const spec = JSON.parse(
	readFileSync(
		join(root, '..', '..', 'internal/core/assistant/testdata/navigate_lines.json'),
		'utf8'
	)
);

let failed = 0;
const check = (text, hidden, why) => {
	const got = withoutNavigateLine(text) !== text;
	if (got !== hidden) {
		failed++;
		console.error(`${why}: ${JSON.stringify(text)} hidden ${got}, want ${hidden}`);
	}
};
for (const { text, navigate } of spec.cases) check(text, navigate, 'a whole reply');
// While it streams, a line that may still turn out to say where to navigate
check('Here are the steps.\n\nnavig', true, 'the start of navigate');
check('Here are the steps.\n\n**Navigate to the Plu', true, 'navigate to a page still being named');
check('Here are the steps.\n\nN', true, 'one letter that may start navigate');
check('Here are the steps.\n\nNext, open', false, 'a line that cannot be navigate');
check('Navigate to the Plugins page.\n\nThen choose', false, 'navigate followed by more');
check('Steps.\n\n**Next step:** Create a key \u2192 nav', true, 'an arrow before some of navigate');
check('Steps.\n\nClick Save -> navigate away', false, 'an arrow and navigate followed by more');
if (withoutNavigateLine('Steps.\n\nnavigate to Plugins') !== 'Steps.') {
	failed++;
	console.error('the reply before the line is kept as it was');
}

// gpt-oss puts a narrow no-break space after a list's dash or number: the list still reads as one
const lexer = new Marked({ gfm: true });
for (const [text, type] of [
	[
		'Pages:\n\n-\u202f[MCP server](https://marmotdata.io/docs/MCP/)\n-\u00a0[Skills](https://marmotdata.io/docs/MCP/skills)',
		'list'
	],
	['1.\u202fInstall the SDK.\n2.\u202fRun it.', 'list'],
	['##\u202fSteps', 'heading']
]) {
	const tokens = lexer.lexer(markdownSource(text)).filter((t) => t.type !== 'space');
	if (!tokens.some((t) => t.type === type)) {
		failed++;
		console.error(
			`${JSON.stringify(text)} does not read as a ${type}: ${tokens.map((t) => t.type)}`
		);
	}
}
if (markdownSource('a\u202fb, -\u202fc') !== 'a\u202fb, -\u202fc') {
	failed++;
	console.error('a no-break space away from a line marker is kept');
}

if (failed) {
	console.error(`${failed} streaming check(s) failed`);
	process.exit(1);
}
console.log('streaming: ok');
