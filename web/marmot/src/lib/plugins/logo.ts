import {
	PROVIDER_ICON_FALLBACK,
	getIcon,
	hasProviderMark,
	registerProviders
} from '@marmotdata/icons';
import { writable } from 'svelte/store';
import { fetchApi } from '#lib/api.ts';
import './marks.ts';

// The one place that decides which mark stands for a plugin or a provider. The design system draws a mark for every source it knows; anything else, such as a plugin published under its author's name ("kelp-data/snowflake"), would render as an empty box, so it is given the icon its metadata names or else a neutral generic mark.

/** Each plugin's icon by plugin id, from the plugin list. Empty until loadPluginIcons resolves, and for viewers who may not list plugins. */
export const pluginIcons = writable<Record<string, string>>({});

let loading: Promise<void> | undefined;

/** Fetches the plugin list once for the whole app and fills pluginIcons. A failure leaves it empty, which only means the generic mark is shown for plugins the design system has no mark for. */
export function loadPluginIcons(): Promise<void> {
	loading ??= (async () => {
		try {
			const res = await fetchApi('/plugins');
			if (!res.ok) return;
			const list: { id?: unknown; icon?: unknown }[] = (await res.json()).plugins ?? [];
			const icons: Record<string, string> = {};
			for (const p of list) {
				if (typeof p.id === 'string' && typeof p.icon === 'string' && p.icon) icons[p.id] = p.icon;
			}
			pluginIcons.set(icons);
		} catch {
			// The generic mark stands in
		}
	})();
	return loading;
}

// Registers the design system's fallback icon as the mark of a key it has none for, so every element that takes a provider (the logo, an option, a page header) draws it.
function registerGeneric(key: string): void {
	const icon = getIcon(PROVIDER_ICON_FALLBACK);
	if (!icon) return;
	registerProviders({
		[key.toLowerCase()]: { name: key, light: icon, tone: 'ink', generic: true }
	});
}

/** The provider key to give mm-provider-logo, or any element with a provider attribute, for something that may have no mark: the key itself when the design system can draw it, otherwise the same key with the generic mark registered under it. */
export function providerLogo(provider: string | null | undefined): string {
	if (!provider) return '';
	if (!hasProviderMark(provider)) registerGeneric(provider);
	return provider;
}

// Plugins whose mark the design system has under another key
const MARK_KEYS: Record<string, string> = { azuredatafactory: 'azure-data-factory' };

/** The provider key that draws a plugin: the icon its metadata names when the design system has that mark, otherwise the plugin's own id, with the generic mark when that has none either. */
export function pluginLogo(id: string | null | undefined, icon?: string | null): string {
	if (icon && hasProviderMark(icon)) return icon;
	return providerLogo(MARK_KEYS[id ?? ''] ?? id);
}

/** The dialect to give mm-sql-editor for a plugin's source. The editor reads a core plugin's id as its dialect and treats every name it does not know as PostgreSQL, so a plugin published under its author's name, whose id says nothing reliable about its SQL, gets standard SQL instead. */
export function sqlDialect(pluginId: string | null | undefined): string {
	if (!pluginId) return 'postgresql';
	return pluginId.includes('/') ? 'standard' : pluginId;
}
