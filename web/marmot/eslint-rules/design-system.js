/**
 * ESLint wrappers for the design-system checks in scripts/check-design-system.mjs, so `pnpm run lint`
 * runs them. The checks read the raw source text, so they work the same on .svelte, .ts and .css.
 */
import { checkFile, kindOf, loadIconNames } from '../scripts/check-design-system.mjs';

const iconNames = await loadIconNames();

// The three rules run over the same file one after another, so the last result is reused
let last = { text: null, kind: null, findings: [] };
function findings(text, kind) {
	if (last.text !== text || last.kind !== kind)
		last = { text, kind, findings: checkFile(text, kind, iconNames) };
	return last.findings;
}

function rule(check, description) {
	return {
		meta: { type: 'problem', docs: { description }, schema: [] },
		create(context) {
			const kind = kindOf(context.filename);
			if (!kind) return {};
			return {
				Program() {
					const text = context.sourceCode.text;
					for (const f of findings(text, kind)) {
						if (f.check !== check) continue;
						context.report({ loc: { line: f.line, column: 0 }, message: f.message });
					}
				}
			};
		}
	};
}

export const iconNamesRule = rule('icon-names', 'icon names must exist in @marmotdata/icons');
export const rawColourRule = rule(
	'raw-colour',
	'colours come from design tokens, never raw values'
);
export const rawLengthRule = rule(
	'raw-length',
	'spacing, type and radius come from design tokens, never raw lengths'
);
export const inlineColourRule = rule(
	'inline-colour',
	'colours are set by component variants or classes, never in a style attribute'
);
export const onePrimaryRule = rule('one-primary', 'at most one primary button shows at a time');
export const buttonCaptionRule = rule(
	'button-caption',
	'a button says what it does in its label, without a caption explaining the mechanics'
);
