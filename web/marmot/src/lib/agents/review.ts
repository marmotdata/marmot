import type { DraftBinding } from './draft.ts';

// How a drafted agent's tools read on its review: what each one reads in a word or two, and where a change lands.

/** What a read tool reads, from its title: "Read a pod's logs" is "Pod's logs". Titles that start with another verb ("Query metrics") stay as they are. */
export function readLabel(binding: Pick<DraftBinding, 'title' | 'action'>): string {
	const title = (binding.title || binding.action).trim();
	const short = title.replace(/^read\s+(?:(?:a|an|the)\s+)?/i, '');
	return short ? short.charAt(0).toUpperCase() + short.slice(1) : title;
}

/** The values a change is held to, such as its channel, written as people know them. */
export function targetWords(binding: Pick<DraftBinding, 'params'>): string {
	return Object.entries(binding.params)
		.flatMap(([name, n]) =>
			n.values.map((v) => (name === 'channel' && !v.startsWith('#') ? `#${v}` : v))
		)
		.join(', ');
}

/** Bindings grouped by source, in the order they first appear. */
export function bySource<T extends Pick<DraftBinding, 'source'>>(
	bindings: T[]
): { source: string; items: T[] }[] {
	const out = new Map<string, T[]>();
	for (const b of bindings) out.set(b.source, [...(out.get(b.source) ?? []), b]);
	return [...out].map(([source, items]) => ({ source, items }));
}
