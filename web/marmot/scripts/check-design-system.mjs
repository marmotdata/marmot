/**
 * Design-system checks for the app source, shared by the ESLint rules in
 * eslint-rules/design-system.js (so `pnpm run lint` runs them) and by this file run on its own:
 *
 *   node scripts/check-design-system.mjs
 *
 * - icon-names (error): every literal `<mm-icon name="…">` and `icon="…"` / `confirm-icon="…"` on
 *   an mm-* element names an icon in @marmotdata/icons. Bound values (`name={x}`) are skipped.
 * - raw-colour (error): no hex, rgb(), hsl() (or other colour function) or named colour in .svelte
 *   <style> blocks, style attributes and directives, .css files, or style strings in .ts and
 *   <script> code. Colours come from tokens, `var(--mm-*)`. `transparent`, `currentColor` and
 *   `inherit` are allowed.
 * - one-primary (warning): a component with more than one `variant="primary"` mm-button that can
 *   show at the same time. Buttons in different branches of one {#if} or {#await}, or inside a
 *   dialog, drawer, popover or blade (a view of its own), don't count against each other.
 * - button-caption (warning): a caption or dense `mm-text` right beside an `mm-button`. A button's
 *   label says what it does; a caption next to it usually explains the mechanics instead. Keep one
 *   only when the person needs it to choose or to fix something, and mark it
 *   `design-check-allow button-caption` with the reason.
 *
 * - raw-length (error): no raw px, rem or em length in a spacing, font or radius property (margin,
 *   padding, gap, font-size, font, line-height, letter-spacing, border-radius) in the same places as
 *   raw-colour. Spacing comes from `var(--space-*)`, type from `font: var(--text-*)` and radii from
 *   `var(--radius-*)`. Zero, `var()` fallbacks and widths or heights are not checked.
 * - inline-colour (error): no colour property (color, background, border colour, fill, stroke and
 *   the rest) set in a `style` attribute or `style:` directive, even from a token. Colour belongs in
 *   a component variant or a class.
 *
 * To allow a raw colour that genuinely has to be one (a third-party brand colour, say), put the
 * marker `design-check-allow raw-colour` with the reason in a comment on the same line or the line
 * before, for example `/* design-check-allow raw-colour: GitHub's published brand colour *\/`. The
 * markers for the other checks are `design-check-allow raw-length` and
 * `design-check-allow inline-colour`.
 */

import { readFileSync, readdirSync } from 'fs';
import { dirname, join, relative } from 'path';
import { fileURLToPath } from 'url';

export const ALLOW_RAW_COLOUR = 'design-check-allow raw-colour';
export const ALLOW_BUTTON_CAPTION = 'design-check-allow button-caption';
export const ALLOW_RAW_LENGTH = 'design-check-allow raw-length';
export const ALLOW_INLINE_COLOUR = 'design-check-allow inline-colour';

// A caption or dense mm-text directly after a button (optionally after closing its wrapper or an
// {#if}), or directly before one (optionally inside a wrapper element)
const CAPTION_TEXT = String.raw`<mm-text\b[^>]*\svariant=["'](?:caption|dense)["'][^>]*>`;
const BUTTON_CAPTION = new RegExp(
	String.raw`</mm-button\s*>\s*(?:</div\s*>\s*|\{/if\}\s*)?(${CAPTION_TEXT})` +
		String.raw`|${CAPTION_TEXT}(?:(?!</mm-text)[\s\S])*?</mm-text\s*>\s*(?:<div\b[^>]*>\s*)?<mm-button\b`,
	'g'
);

/** The icon names the design system registers, from @marmotdata/icons' bundled set. */
export async function loadIconNames() {
	const { uiIcons } = await import('@marmotdata/icons/ui.js');
	return new Set(Object.keys(uiIcons));
}

// CSS named colours. transparent, currentColor and inherit are keywords, not colours to theme.
const NAMED_COLOURS =
	'aliceblue antiquewhite aqua aquamarine azure beige bisque black blanchedalmond blue blueviolet brown burlywood cadetblue chartreuse chocolate coral cornflowerblue cornsilk crimson cyan darkblue darkcyan darkgoldenrod darkgray darkgreen darkgrey darkkhaki darkmagenta darkolivegreen darkorange darkorchid darkred darksalmon darkseagreen darkslateblue darkslategray darkslategrey darkturquoise darkviolet deeppink deepskyblue dimgray dimgrey dodgerblue firebrick floralwhite forestgreen fuchsia gainsboro ghostwhite gold goldenrod gray green greenyellow grey honeydew hotpink indianred indigo ivory khaki lavender lavenderblush lawngreen lemonchiffon lightblue lightcoral lightcyan lightgoldenrodyellow lightgray lightgreen lightgrey lightpink lightsalmon lightseagreen lightskyblue lightslategray lightslategrey lightsteelblue lightyellow lime limegreen linen magenta maroon mediumaquamarine mediumblue mediumorchid mediumpurple mediumseagreen mediumslateblue mediumspringgreen mediumturquoise mediumvioletred midnightblue mintcream mistyrose moccasin navajowhite navy oldlace olive olivedrab orange orangered orchid palegoldenrod palegreen paleturquoise palevioletred papayawhip peachpuff peru pink plum powderblue purple rebeccapurple red rosybrown royalblue saddlebrown salmon sandybrown seagreen seashell sienna silver skyblue slateblue slategray slategrey snow springgreen steelblue tan teal thistle tomato turquoise violet wheat white whitesmoke yellow yellowgreen';

const HEX = /#[0-9a-fA-F]{3,8}(?![\w-])/;
const COLOUR_FN = /(?<![\w-])(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\s*\(/i;
const NAMED = new RegExp(`(?<![\\w-])(?:${NAMED_COLOURS.split(' ').join('|')})(?![\\w-])`, 'i');

// Properties whose values can carry a colour, in CSS (kebab-case) or JS (camelCase) form. Custom
// properties count: a raw colour defined as a variable is still a raw colour.
const COLOUR_PROPERTY =
	/^(?:--[\w-]+|[\w-]*colou?r|background[\w-]*|border[\w-]*|outline[\w-]*|fill|stroke|[\w-]*shadow|column-?rule[\w-]*|text-?decoration[\w-]*|caret[\w-]*|accent[\w-]*|fill-?style|stroke-?style)$/i;

/** Returns the raw colour in a CSS value, or null. Named colours only count for colour properties. */
function rawColourIn(property, value) {
	// Quoted strings inside a CSS value are font names or generated content, not colours
	const v = value.replace(/url\([^)]*\)/gi, '').replace(/(["'])(?:\\.|(?!\1).)*\1/g, '');
	const fn = v.match(HEX) ?? v.match(COLOUR_FN);
	if (fn) return fn[0].replace(/\s*\($/, '()');
	if (COLOUR_PROPERTY.test(property)) {
		const named = v.match(NAMED);
		if (named) return named[0];
	}
	return null;
}

// Spacing, type and radius properties that have tokens, in CSS (kebab-case) or JS (camelCase) form
const SPACING_PROPERTY =
	/^(?:margin|padding)(?:-?(?:top|right|bottom|left|inline|block)(?:-?(?:start|end))?)?$|^(?:gap|row-?gap|column-?gap)$/i;
const TYPE_PROPERTY = /^(?:font|font-?size|line-?height|letter-?spacing)$/i;
const RADIUS_PROPERTY = /^border(?:-?(?:top|bottom)-?(?:left|right))?-?radius$/i;
const LENGTH = /(?<![\w.#-])(\d*\.?\d+)(px|rem|em)(?![\w-])/;

/** Returns the raw non-zero length in a spacing, type or radius value with the token to use, or null. */
function rawLengthIn(property, value) {
	const token = SPACING_PROPERTY.test(property)
		? 'a spacing token, var(--space-*)'
		: TYPE_PROPERTY.test(property)
			? 'a type token, font: var(--text-*)'
			: RADIUS_PROPERTY.test(property)
				? 'a radius token, var(--radius-*)'
				: null;
	if (!token) return null;
	// A token with a fallback uses the token; quoted strings are font names
	const withoutTokens = value.replace(/var\([^()]*(?:\([^()]*\)[^()]*)*\)/gi, '');
	const m = withoutTokens.replace(/(["'])(?:\\.|(?!\1).)*\1/g, '').match(LENGTH);
	// Zero and a one-pixel hairline have no token
	if (!m || Number(m[1]) === 0 || m[0] === '1px') return null;
	return { found: m[0], token };
}

// Colour properties that must not be set inline. Custom properties are left alone: they pass values
// into a component.
const INLINE_COLOUR_PROPERTY =
	/^(?:colou?r|background(?:-colou?r|-image)?|border(?:-(?:top|right|bottom|left|inline|block))?(?:-colou?r)?|outline(?:-colou?r)?|fill|stroke|text-decoration-colou?r|caret-colou?r|accent-colou?r|box-shadow|text-shadow)$/i;

/** Replaces matches with spaces, keeping newlines, so offsets and line numbers still hold. */
function blank(text, pattern) {
	return text.replace(pattern, (s) => s.replace(/[^\n]/g, ' '));
}

function lineOf(text, offset) {
	let line = 1;
	for (let i = 0; i < offset; i++) if (text.charCodeAt(i) === 10) line++;
	return line;
}

function allowed(lines, line, marker) {
	return (lines[line - 1] ?? '').includes(marker) || (lines[line - 2] ?? '').includes(marker);
}

// CSS declarations: a property, a colon and a value ending at ; or }. Selectors end at {, so a
// pseudo-class such as :not(.red) is never read as a value.
const DECLARATION = /(?<![\w-])(--[\w-]+|[a-zA-Z-]+)\s*:\s*([^;{}]+?)\s*(?=[;}]|$)/g;

// `report` is { colour, length, inline }: one reporter per check, each called with an offset and a message
function checkDeclaration(property, value, at, report) {
	const found = rawColourIn(property, value);
	if (found) report.colour(at, `Raw colour "${found}" in ${property}: use a var(--mm-*) token.`);
	const length = rawLengthIn(property, value);
	if (length)
		report.length(at, `Raw length "${length.found}" in ${property}: use ${length.token}.`);
}

function checkInlineColour(property, at, report) {
	if (INLINE_COLOUR_PROPERTY.test(property))
		report.inline(
			at,
			`Inline ${property}: set colours through a component variant or a class, not a style attribute.`
		);
}

function checkCss(css, offset, report, inline = false) {
	const text = blank(css, /\/\*[\s\S]*?\*\//g);
	for (const m of text.matchAll(DECLARATION))
		checkDeclaration(m[1], m[2], offset + m.index, report);
	if (!inline) return;
	// Inline colours count whatever the value, including a bound {expression}
	const props = blank(text, /\{[^{}]*\}/g);
	for (const m of props.matchAll(/(?:^|;)\s*([a-zA-Z-]+)\s*:/g))
		checkInlineColour(m[1], offset + m.index, report);
}

// Strings in TS or a <script> block that set a style: object styles (`color: '#fff'`), canvas
// styles (`ctx.fillStyle = 'red'`), `.style.color = …`, and CSS text inside any string.
function checkScript(code, offset, report) {
	const text = blank(code, /\/\*[\s\S]*?\*\/|(?<![:'"`\\])\/\/[^\n]*/g);
	const keyed = /(?<![\w$-])['"]?([\w-]+)['"]?\s*[:=]\s*(['"`])((?:\\.|(?!\2)[^\\\n])*)\2/g;
	for (const m of text.matchAll(keyed)) {
		const found = COLOUR_PROPERTY.test(m[1]) ? rawColourIn(m[1], m[3]) : null;
		if (found)
			report.colour(offset + m.index, `Raw colour "${found}" in ${m[1]}: use a var(--mm-*) token.`);
		const length = rawLengthIn(m[1], m[3]);
		if (length)
			report.length(
				offset + m.index,
				`Raw length "${length.found}" in ${m[1]}: use ${length.token}.`
			);
	}
	for (const m of text.matchAll(/(['"`])((?:\\.|(?!\1)[^\\])*?)\1/g)) {
		if (!/[\w-]\s*:[^:]/.test(m[2])) continue;
		checkCss(m[2], offset + m.index + 1, report);
	}
}

// Finds the end of a tag starting at `start`, skipping quoted values and {expressions}.
function tagEnd(text, start) {
	let depth = 0;
	let quote = '';
	for (let i = start; i < text.length; i++) {
		const c = text[i];
		if (quote) {
			if (c === quote && depth === 0) quote = '';
			else if (c === '{') depth++;
			else if (c === '}') depth--;
		} else if (c === '{') depth++;
		else if (c === '}') depth--;
		else if (depth === 0 && (c === '"' || c === "'")) quote = c;
		else if (depth === 0 && c === '>') return i + 1;
	}
	return text.length;
}

/** Splits a .svelte file into markup (scripts and styles blanked), scripts and styles. */
function splitSvelte(text) {
	const scripts = [];
	const styles = [];
	for (const m of text.matchAll(/(<script\b[^>]*>)([\s\S]*?)<\/script>/g))
		scripts.push({ code: m[2], offset: m.index + m[1].length });
	for (const m of text.matchAll(/(<style\b[^>]*>)([\s\S]*?)<\/style>/g))
		styles.push({ css: m[2], offset: m.index + m[1].length });
	const markup = blank(
		text,
		/<script\b[\s\S]*?<\/script>|<style\b[\s\S]*?<\/style>|<!--[\s\S]*?-->/g
	);
	return { markup, scripts, styles };
}

/** Each mm-* start tag in the markup, with its attribute text and {expressions} blanked. */
function* mmTags(markup) {
	for (const m of markup.matchAll(/<(mm-[a-z0-9-]+)(?=[\s/>])/g)) {
		const end = tagEnd(markup, m.index + 1);
		const raw = markup.slice(m.index, end);
		// Keep the braces so a bound value reads as dynamic, blank what is inside them
		let depth = 0;
		let attrs = '';
		for (const c of raw) {
			if (c === '{') depth++;
			attrs += depth > 0 && c !== '{' && c !== '}' && c !== '\n' ? ' ' : c;
			if (c === '}') depth--;
		}
		yield { tag: m[1], offset: m.index, attrs };
	}
}

/**
 * Runs the checks on one file. `kind` is 'svelte', 'css' or 'ts'. Returns findings with a 1-based
 * line, the check's id, a severity and a message.
 */
export function checkFile(text, kind, iconNames) {
	const findings = [];
	const lines = text.split('\n');
	const reporter = (check, marker) => (offset, message) => {
		const line = lineOf(text, offset);
		if (!allowed(lines, line, marker)) findings.push({ line, check, severity: 'error', message });
	};
	const report = {
		colour: reporter('raw-colour', ALLOW_RAW_COLOUR),
		length: reporter('raw-length', ALLOW_RAW_LENGTH),
		inline: reporter('inline-colour', ALLOW_INLINE_COLOUR)
	};

	if (kind === 'css') checkCss(text, 0, report);
	if (kind === 'ts') checkScript(text, 0, report);
	if (kind !== 'svelte') return findings;

	const { markup, scripts, styles } = splitSvelte(text);
	for (const s of styles) checkCss(s.css, s.offset, report);
	for (const s of scripts) checkScript(s.code, s.offset, report);

	// Style attributes and directives on any element. A bound value ({expr}) is still an inline colour.
	for (const m of markup.matchAll(/\sstyle=(["'])([\s\S]*?)\1/g))
		checkCss(m[2], m.index + m[0].indexOf(m[1]) + 1, report, true);
	for (const m of markup.matchAll(
		/\sstyle:([\w-]+)(?:\|important)?(?:=(["'])([^"']*)\2|=\{|(?=[\s/>]))/g
	)) {
		checkDeclaration(m[1], m[3] ?? '', m.index, report);
		checkInlineColour(m[1], m.index, report);
	}

	const primaries = [];
	for (const { tag, offset, attrs } of mmTags(markup)) {
		const icons = [];
		if (tag === 'mm-icon') {
			const name = attrs.match(/\sname=(["'])([^"']*)\1/);
			if (name) icons.push(['name', name[2]]);
		}
		for (const a of attrs.matchAll(/\s((?:confirm-)?icon)=(["'])([^"']*)\2/g))
			icons.push([a[1], a[3]]);
		for (const [attr, value] of icons) {
			if (value.includes('{') || iconNames.has(value)) continue;
			findings.push({
				line: lineOf(text, offset),
				check: 'icon-names',
				severity: 'error',
				message: `Unknown icon "${value}" in ${tag} ${attr}: it is not in @marmotdata/icons. Pick a listed icon or add it to the design system.`
			});
		}
		if (tag === 'mm-button' && /\svariant=(["'])primary\1/.test(attrs)) primaries.push(offset);
	}
	findings.push(...primaryWarnings(text, markup, primaries));

	for (const m of markup.matchAll(BUTTON_CAPTION)) {
		const at = m.index + (m[1] ? m[0].indexOf(m[1]) : 0);
		const line = lineOf(text, at);
		if (allowed(lines, line, ALLOW_BUTTON_CAPTION)) continue;
		findings.push({
			line,
			check: 'button-caption',
			severity: 'warning',
			message:
				'Caption beside an mm-button: say what the button does in its label and drop text that explains the mechanics. Keep a caption only when the person needs it to choose or to fix something.'
		});
	}
	return findings;
}

// Records the {#if}/{#await} branch each primary button sits in. Two buttons in different branches
// of the same block never show together.
function primaryWarnings(text, markup, primaries) {
	if (primaries.length < 2) return [];
	const paths = [];
	const stack = [];
	let next = 0;
	const events = [...markup.matchAll(/\{([#:/])(\w+)/g)].map((m) => ({ at: m.index, kind: m[1] }));
	let e = 0;
	for (const at of primaries) {
		for (; e < events.length && events[e].at < at; e++) {
			const ev = events[e];
			if (ev.kind === '#') stack.push({ id: next++, branch: 0 });
			else if (ev.kind === ':' && stack.length) stack[stack.length - 1].branch++;
			else if (ev.kind === '/') stack.pop();
		}
		paths.push({ at, path: stack.map((s) => ({ ...s })) });
	}
	// A dialog, drawer, popover or blade is a view of its own with its own primary
	const overlays = [
		...markup.matchAll(
			/<(mm-(?:dialog|confirm-dialog|drawer|popover|details-blade))[\s>][\s\S]*?<\/\1>/g
		)
	].map((m) => [m.index, m.index + m[0].length]);
	const scope = (at) => overlays.findLast(([from, to]) => at > from && at < to)?.[0] ?? -1;
	const exclusive = (a, b) =>
		scope(a.at) !== scope(b.at) ||
		a.path.some((x) => b.path.some((y) => x.id === y.id && x.branch !== y.branch));
	for (let i = 1; i < paths.length; i++) {
		const clash = paths.slice(0, i).find((p) => !exclusive(p, paths[i]));
		if (clash)
			return [
				{
					line: lineOf(text, paths[i].at),
					check: 'one-primary',
					severity: 'warning',
					message: `More than one primary mm-button can show at once (the other is on line ${lineOf(text, clash.at)}): keep one primary per view and make the rest secondary.`
				}
			];
	}
	return [];
}

export function kindOf(file) {
	if (file.endsWith('.svelte')) return 'svelte';
	if (file.endsWith('.css')) return 'css';
	if (file.endsWith('.ts') && !file.endsWith('.d.ts')) return 'ts';
	return null;
}

// Generated or data files that are not hand-written styles
export const IGNORED = /(^|\/)(lib\/paraglide|lib\/icon-bundle\.ts|lib\/schema\/generated)(\/|$)/;

async function main() {
	const rootDir = join(dirname(fileURLToPath(import.meta.url)), '..');
	const iconNames = await loadIconNames();
	let errors = 0;
	let warnings = 0;
	const walk = (dir) => {
		for (const entry of readdirSync(dir, { withFileTypes: true })) {
			const full = join(dir, entry.name);
			const rel = relative(rootDir, full);
			if (IGNORED.test(rel)) continue;
			if (entry.isDirectory()) walk(full);
			else if (kindOf(entry.name)) {
				for (const f of checkFile(readFileSync(full, 'utf8'), kindOf(entry.name), iconNames)) {
					console.log(`${rel}:${f.line}: ${f.severity} [${f.check}] ${f.message}`);
					if (f.severity === 'error') errors++;
					else warnings++;
				}
			}
		}
	};
	walk(join(rootDir, 'src'));
	console.log(`design-system checks: ${errors} errors, ${warnings} warnings`);
	if (errors) process.exit(1);
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) await main();
