import { m } from '#lib/paraglide/messages.js';
import { formatList, formatNumber } from '#lib/utils/format.ts';
import type { MissingAssets } from './pipeline.ts';

/** How a sentence names several assets of a type, such as views, data sources or DAGs. The server's asset.TypeInPlural does the same. */
export function typeInPlural(type: string): string {
	const s = type
		.trim()
		.split(/\s+/)
		// A word with a capital further on is an abbreviation or a name.
		.map((w) => (/\p{Lu}/u.test(w.slice(1)) ? w : w.toLowerCase()))
		.join(' ');
	if (s === 'person') return 'people';
	if (/[^aeiou]y$/.test(s)) return `${s.slice(0, -1)}ies`;
	return /(s|x|ch|sh)$/.test(s) ? `${s}es` : `${s}s`;
}

/** What a run did not find, and that Marmot kept it. */
export function notFound(missing: MissingAssets): string {
	const none = missing.none_of ?? [];
	const inside = (missing.inside ?? []).map((c) => c.name);
	const more = (missing.inside_count ?? 0) - inside.length;
	if (more > 0) inside.push(m.runs_missing_more_places({ count: formatNumber(more) }));
	const types = formatList(none.map((t) => typeInPlural(t.type)));
	const places = formatList(inside);

	let found = m.runs_missing_found_nothing();
	if (types && places) found = m.runs_missing_found_neither({ types, places });
	else if (types) found = m.runs_missing_found_no({ types });
	else if (places) found = m.runs_missing_found_nothing_in({ places });

	const of = none.reduce((n, t) => n + t.count, 0);
	let kept = m.runs_missing_kept({ count: formatNumber(missing.count) });
	if (missing.count === 0) kept = m.runs_missing_kept_links();
	else if (types && !places && missing.count > of)
		kept = m.runs_missing_kept_more({
			count: formatNumber(of),
			more: formatNumber(missing.count - of)
		});
	return `${found} ${kept}`;
}

/** What became of it once a person had it removed. */
export function whatWasRemoved(missing: MissingAssets): string {
	const by = missing.removed_by ?? '';
	const count = missing.removed ?? 0;
	const still = missing.still_described ?? 0;
	const said = [];
	if (count > 0) said.push(m.runs_missing_removed({ by, count }));
	else if (still === 0) said.push(m.runs_missing_removed_links({ by }));
	if (still > 0) said.push(m.runs_missing_still({ count: still }));
	return said.join(' ');
}
