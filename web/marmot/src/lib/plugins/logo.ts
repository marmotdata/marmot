import {
	PROVIDER_ICON_FALLBACK,
	getIcon,
	hasProviderMark,
	registerProviders
} from '@marmotdata/icons';
import { writable } from 'svelte/store';
import { fetchApi } from '#lib/api.ts';

// The one place that decides which mark stands for a plugin or a provider. The design system draws a mark for every source it knows; anything else, such as a plugin published under its author's name ("kelp-data/snowflake"), would render as an empty box, so it is given the icon its metadata names or else a neutral generic mark.

// The design system has no Docker mark; this is docker-icon of Iconify's logos set, which is CC0
registerProviders({
	docker: {
		name: 'Docker',
		light: {
			width: 256,
			height: 185,
			body: '<path fill="#2396ed" d="M250.716 70.497c-5.765-4-18.976-5.5-29.304-3.5c-1.2-10-6.725-18.749-16.333-26.499l-5.524-4l-3.844 5.75c-4.803 7.5-7.205 18-6.485 28c.24 3.499 1.441 9.749 5.044 15.249c-3.362 2-10.328 4.5-19.455 4.5H1.155l-.48 2c-1.682 9.999-1.682 41.248 18.014 65.247c14.892 18.249 36.99 27.499 66.053 27.499c62.93 0 109.528-30.25 131.386-84.997c8.647.25 27.142 0 36.51-18.75c.24-.5.72-1.5 2.401-5.249l.961-2zM139.986 0h-26.42v24.999h26.42zm0 29.999h-26.42v24.999h26.42zm-31.225 0h-26.42v24.999h26.42zm-31.225 0H51.115v24.999h26.421zM46.311 59.998H19.89v24.999h26.42zm31.225 0H51.115v24.999h26.421zm31.225 0h-26.42v24.999h26.42zm31.226 0h-26.422v24.999h26.422zm31.225 0H144.79v24.999h26.422z"/>'
		},
		tone: 'artwork'
	}
});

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

/** The provider key that draws a plugin: the icon its metadata names when the design system has that mark, otherwise the plugin's own id, with the generic mark when that has none either. */
export function pluginLogo(id: string | null | undefined, icon?: string | null): string {
	if (icon && hasProviderMark(icon)) return icon;
	return providerLogo(id);
}

/** The dialect to give mm-sql-editor for a plugin's source. The editor reads a core plugin's id as its dialect and treats every name it does not know as PostgreSQL, so a plugin published under its author's name, whose id says nothing reliable about its SQL, gets standard SQL instead. */
export function sqlDialect(pluginId: string | null | undefined): string {
	if (!pluginId) return 'postgresql';
	return pluginId.includes('/') ? 'standard' : pluginId;
}
