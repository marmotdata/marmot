import { changeLocale, type Locale } from '#lib/i18n/index.ts';
import { notificationPreferences } from '#lib/stores/notificationPreferences.ts';
import { theme } from '#lib/stores/theme.ts';
import type { Action } from './api.ts';

const themes = ['light', 'dark', 'auto'] as const;

/**
 * Shows a change Marmot made the moment it runs, where the app keeps that state itself rather than reading it from the page: the person's own theme, language and notification settings. Returns whether it did, so the panel only offers a reload for changes it could not show.
 */
export function applyInPlace(action: Action): boolean {
	if (action.operation !== 'putUsersPreferences') return false;
	const body = action.body as { preferences?: Record<string, unknown> } | undefined;
	const prefs = body?.preferences;
	if (!prefs || typeof prefs !== 'object') return false;
	const next = prefs.theme;
	if (typeof next === 'string' && (themes as readonly string[]).includes(next)) {
		// The same store the avatar menu's theme switch sets, which also remembers it for the next visit
		theme.set(next as (typeof themes)[number]);
	}
	if (typeof prefs.language === 'string') changeLocale(prefs.language as Locale);
	if (prefs.notifications && typeof prefs.notifications === 'object') {
		notificationPreferences.reset();
		void notificationPreferences.initialize();
	}
	return true;
}
