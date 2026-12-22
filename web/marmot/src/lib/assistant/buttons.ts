// Buttons Marmot offers to a page: an icon that says where they go, and the plugin whose logo they carry when the page is about one.

import { addedPageIcons } from './registry.ts';

/** The plugin a page is about, from a new pipeline's ?plugin=, or the one the server named. */
export function buttonProvider(path: string, provider?: string): string {
	if (provider) return provider.toLowerCase();
	try {
		const url = new URL(path, 'http://marmot.local');
		if (url.pathname === '/pipelines/new')
			return (url.searchParams.get('plugin') ?? '').toLowerCase();
	} catch {
		// Not a URL: no plugin
	}
	return '';
}

// The first segments of a path, longest first, and the icon a button to them shows
const PAGE_ICONS: [string, string][] = [
	['/settings/members', 'person-add'],
	['/settings/teams', 'groups'],
	['/account/api-keys', 'key'],
	['/pipelines/new', 'extension'],
	['/discover/', 'table'],
	['/discover', 'travel-explore'],
	['/search', 'travel-explore'],
	['/pipelines', 'extension'],
	['/runs', 'extension'],
	['/agents', 'smart-toy'],
	['/actions', 'approval'],
	['/glossary', 'menu-book'],
	['/products', 'package-2'],
	['/knowledge', 'description'],
	['/query', 'terminal'],
	['/teams', 'groups'],
	['/account', 'account-circle'],
	['/settings', 'settings']
];

/** The design-system icon for a button to this page: arrow-forward when nothing fits better. */
export function pageIcon(path: string): string {
	const bare = path.split(/[?#]/)[0];
	for (const [prefix, icon] of [...addedPageIcons(), ...PAGE_ICONS]) {
		if (
			prefix.endsWith('/')
				? bare.startsWith(prefix)
				: bare === prefix || bare.startsWith(prefix + '/')
		)
			return icon;
	}
	return 'arrow-forward';
}

// Words only, so "Connect Kafka." and "**Connect Kafka**" read as the label "Connect Kafka"
function words(text: string): string {
	return text
		.replace(/\[([^\]]*)\]\([^)]*\)/g, '$1')
		.toLocaleLowerCase()
		.replace(/[^\p{L}\p{N}]+/gu, ' ')
		.trim();
}

/** A reply without its last line when that line only repeats a button offered with it. */
export function withoutTrailingLabel(text: string, labels: string[]): string {
	const wanted = new Set(labels.map(words).filter(Boolean));
	if (wanted.size === 0) return text;
	const trimmed = text.trimEnd();
	const cut = trimmed.lastIndexOf('\n');
	const last = trimmed.slice(cut + 1);
	if (!wanted.has(words(last))) return text;
	return cut < 0 ? '' : trimmed.slice(0, cut).trimEnd();
}
