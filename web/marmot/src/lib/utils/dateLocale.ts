import { getLocale } from '#lib/paraglide/runtime.js';

/**
 * The browser's own form of a UI language, such as en-GB for en, or the language itself when the browser lists no such form. The UI language has no region, and on its own en writes dates month first.
 */
export function regionalLocale(ui: string, preferred: readonly string[]): string {
	const language = ui.toLowerCase();
	return (
		preferred.find((tag) => {
			const t = tag.toLowerCase();
			return t === language || t.startsWith(`${language}-`);
		}) ?? ui
	);
}

/**
 * The locale dates are written in: the UI language as the person's browser has it
 */
export function dateLocale(): string {
	return regionalLocale(getLocale(), typeof navigator === 'undefined' ? [] : navigator.languages);
}
