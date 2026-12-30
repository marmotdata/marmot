import type { SchemaColumn } from '@marmotdata/elements/classes/schema-table.js';
import type {
	Asset,
	ColumnFact,
	KnownJoin,
	PointedFrom,
	RepeatedRows,
	TableFacts,
	TestedKey
} from '#lib/assets/types.ts';
import type { KnowledgeAboutItem } from '#lib/knowledge/api.ts';
import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { dateLocale } from '#lib/utils/dateLocale.ts';
import { formatDate, formatList, formatNumber } from '#lib/utils/format.ts';
import { fieldPath, parseSchema, WHOLE_SCHEMA } from './schemaColumns.ts';

/** What is known of one column. Whatever is not known is left out, so a column without any of it has no entry. */
export interface ColumnKnown {
	/** Words people kept about the column. */
	words: KnowledgeAboutItem[];
	/** The columns of the table's key when this is one of them. */
	key?: string[];
	/** The test of that key, where there is one that says more than the source does. */
	keyTest?: TestedKey;
	/** The other tested keys this is a column of. */
	tested: TestedKey[];
	references: NonNullable<TableFacts['references']>;
	joins: KnownJoin[];
	/** Set when the count has something to say: values, or rows without any. */
	fact?: ColumnFact;
	/** What points to the column, alone or with others. */
	pointedFrom: PointedFrom[];
	turnedOff: NonNullable<TableFacts['turned_off']>;
}

/** A column that nothing is known of. */
export const NOTHING: ColumnKnown = {
	words: [],
	tested: [],
	references: [],
	joins: [],
	pointedFrom: [],
	turnedOff: []
};

/** Marks the columns of a table's key, which not every source marks in its list of columns. */
export function withKey(columns: SchemaColumn[], key: string[]): SchemaColumn[] {
	if (!key.length) return columns;
	const names = new Set(key.map((k) => k.toLowerCase()));
	return columns.map((c) =>
		names.has(plainPath(fieldPath(c, c.name))) ? { ...c, primaryKey: true } : c
	);
}

const named = (list: string[] = []) =>
	list
		.map((c) => c.toLowerCase())
		.sort()
		.join('\n');

/** What points to the column where nobody would look for it: a table's key is what others point to, so of that the panel alone says it. */
export const pointedBesideKey = (k: ColumnKnown): PointedFrom[] =>
	k.pointedFrom.filter((p) => named(p.columns) !== named(k.key));

/** How it is known that a table points to another, in a few words. */
export function howPointed(t: PointedFrom['tables'][number], provider: string): string {
	if (t.confirmed) {
		const said = m.schema_known_confirmed_short({
			name: t.confirmed.by,
			day: formatDate(t.confirmed.at)
		});
		return t.against ? `${said}, ${m.schema_known_unsure_since()}` : said;
	}
	if (t.counted_at) return m.schema_known_counted({ day: formatDate(t.counted_at) });
	if (!t.tested_by) return m.schema_known_declared({ provider: t.declared_in ?? provider });
	return t.tested
		? m.schema_known_tested_short({
				source: t.tested_by,
				day: formatDate(`${t.tested}T00:00`)
			})
		: m.schema_known_test_unknown_short({ source: t.tested_by });
}

/** A number, with a plus where there may be more. */
export function howMany(n: number, atLeast?: boolean): string {
	return formatNumber(n) + (atLeast ? '+' : '');
}

/** The tables that point somewhere by how that is known, so that it is said once and not for each. */
export function runsOf(
	tables: PointedFrom['tables'],
	provider: string
): { how: string; tables: PointedFrom['tables'] }[] {
	const runs = new Map<string, PointedFrom['tables']>();
	for (const t of tables) {
		const how = howPointed(t, provider);
		runs.set(how, [...(runs.get(how) ?? []), t]);
	}
	return [...runs].map(([how, of]) => ({ how, tables: of }));
}

/** Whether something of it belongs in the column's row; the rest is for the panel alone. */
export function inRow(k: ColumnKnown): boolean {
	return (
		!!k.words.length ||
		!!k.key ||
		!!k.tested.length ||
		!!k.references.length ||
		!!k.joins.length ||
		!!pointedBesideKey(k).length ||
		!!k.fact?.values ||
		!!k.fact?.last ||
		!!k.fact?.repeats?.length
	);
}

/** Sorts what is known of a table by column. Names match whatever their case, as the lists of keys and of columns may be written differently. */
export function knownColumns(
	asset: Pick<Asset, 'column_facts' | 'joins' | 'pointed_from' | 'tested_keys' | 'table_facts'>,
	words: KnowledgeAboutItem[],
	columns: string[]
): Map<string, ColumnKnown> {
	const byLower = new Map(columns.map((c) => [c.toLowerCase(), c]));
	const exact = new Set(columns);
	const known = new Map<string, ColumnKnown>();
	const at = (name: string): ColumnKnown | undefined => {
		const column = exact.has(name) ? name : byLower.get(name.toLowerCase());
		if (!column) return undefined;
		let k = known.get(column);
		if (!k) {
			k = { words: [], tested: [], references: [], joins: [], pointedFrom: [], turnedOff: [] };
			known.set(column, k);
		}
		return k;
	};
	for (const w of words) if (w.field) at(w.field)?.words.push(w);
	const facts = asset.table_facts;
	for (const c of facts?.key ?? []) {
		const k = at(c);
		if (k) k.key = facts?.key;
	}
	for (const t of asset.tested_keys ?? []) {
		const ofKey = named(t.columns) === named(facts?.key ?? []);
		for (const c of t.columns) {
			const k = at(c);
			if (k && ofKey) k.keyTest = t;
			else k?.tested.push(t);
		}
	}
	for (const r of facts?.references ?? []) for (const c of r.columns) at(c)?.references.push(r);
	for (const j of asset.joins ?? []) for (const c of j.columns) at(c)?.joins.push(j);
	for (const p of asset.pointed_from ?? [])
		for (const c of p.columns ?? []) at(c)?.pointedFrom.push(p);
	for (const f of asset.column_facts ?? []) {
		if (!f.values?.length && !f.empty && !f.last && !f.repeats?.length) continue;
		const k = at(f.column);
		if (k) k.fact = f;
	}
	for (const t of facts?.turned_off ?? []) for (const c of t.columns) at(c)?.turnedOff.push(t);
	return known;
}

/** The assets that go by the name a key has for its table, of those keys lead to. None when two do. */
export function referenced(to: string, among: Asset[]): Asset | undefined {
	const parts = to.toLowerCase().split('.');
	const found = among.filter((a) => {
		if (a.name.toLowerCase() !== parts.at(-1) && a.name.toLowerCase() !== to.toLowerCase())
			return false;
		const schema = a.metadata?.schema;
		return parts.length < 2 || typeof schema !== 'string' || schema.toLowerCase() === parts.at(-2);
	});
	return found.length === 1 ? found[0] : undefined;
}

/** Columns as people write them: "a, b and c". */
export const columnList = (columns: string[]): string => formatList(columns);

/** A value as it reads, one of no letters in quotes so that it can be seen. */
export const valueText = (value: string): string => (value.trim() ? value : `"${value}"`);

/** Which rows add up to the same as which others. */
export function sameText(r: RepeatedRows): string {
	const value = valueText(r.value.value);
	const numbers = columnList(r.same.map((s) => s.column));
	return r.with
		? m.schema_known_same_pair({ value, other: valueText(r.with.value), numbers })
		: m.schema_known_same_others({ value, numbers });
}

/** In how many periods they do, the fewest where several numbers were compared. */
export function sameIn(r: RepeatedRows): string {
	const least = r.same.reduce((a, b) => (b.periods * a.of < a.periods * b.of ? b : a));
	const said = { grain: r.grain, same: least.periods, of: least.of };
	return r.latest ? m.schema_known_same_latest(said) : m.schema_known_same_periods(said);
}

/** What a column that names a period runs from and to, or nothing for any other. A day is written as people write one. */
export function spanText(f: Pick<ColumnFact, 'first' | 'last'>): string {
	if (!f.first || !f.last) return '';
	const shown = (v: string) => (/^\d{4}-\d\d-\d\d$/.test(v) ? formatDate(`${v}T00:00`) : v);
	return f.first === f.last
		? m.schema_known_span_one({ first: shown(f.first) })
		: m.schema_known_span({ first: shown(f.first), last: shown(f.last) });
}

/** The same in as few words as a list has room for: the years, or the months or quarters of the one year it is all in. */
export function spanShort(f: Pick<ColumnFact, 'first' | 'last'>): string {
	if (!f.first || !f.last) return '';
	// 2019/2020, 2019-20: a year that ends in the next. 2011-12 may be a month too, so it stays as it is written.
	const ends = (v: string) => {
		const [, from, to] = /^(\d{4})[/-](\d{2}|\d{4})$/.exec(v) ?? [];
		return from && String(Number(from) + 1).endsWith(to) ? String(Number(from) + 1) : '';
	};
	const end = ends(f.last);
	if (end && ends(f.first)) {
		const month = (v: string) => /-(0[1-9]|1[0-2])$/.test(v);
		if (f.first === f.last || (month(f.first) && month(f.last))) return spanText(f);
		return m.schema_known_span({ first: f.first.slice(0, 4), last: end });
	}
	const year = f.first.slice(0, 4);
	if (year !== f.last.slice(0, 4))
		return m.schema_known_span({ first: year, last: f.last.slice(0, 4) });
	const part = (v: string) => {
		const [, quarter, month] = /^\d{4}-?(?:(Q[1-4])|(\d\d))/i.exec(v) ?? [];
		return month
			? new Date(Number(year), Number(month) - 1).toLocaleDateString(dateLocale(), {
					month: 'short'
				})
			: (quarter ?? '');
	};
	const [first, last] = [part(f.first), part(f.last)];
	if (!first || !last) return year;
	return `${first === last ? first : m.schema_known_span({ first, last })} ${year}`;
}

/** A share of the rows, never rounded to none or to all of them. */
export function shareOf(part: number, whole: number): string {
	if (!whole) return '';
	const share = part / whole;
	const of = (n: number) => n.toLocaleString(getLocale(), { style: 'percent' });
	if (share > 0 && share < 0.01) return `<${of(0.01)}`;
	return share < 1 && share > 0.99 ? `>${of(0.99)}` : of(share);
}

/** The path of a field as the server names it, without the signs of lists. */
export const plainPath = (path: string): string => path.replaceAll('[]', '').toLowerCase();

/** Shows the columns that Marmot treats as personal data as such, which is no mark that anybody set. */
export function withPersonal(
	columns: SchemaColumn[],
	personal: ReadonlyMap<string, string>,
	all = false
): SchemaColumn[] {
	if (!personal.size && !all) return columns;
	const walk = (cols: SchemaColumn[], prefix: string): SchemaColumn[] =>
		cols.map((c) => {
			const path = prefix ? `${prefix}.${c.name}` : c.name;
			const next = { ...c };
			if (all || personal.has(plainPath(fieldPath(c, path)))) next.pii = true;
			if (c.fields) next.fields = walk(c.fields, path);
			return next;
		});
	return walk(columns, '');
}

/** Whether the server can tell of a field by itself that it is personal data. It reads no fields from a schema that is no JSON, such as protobuf, and says nothing of a schema as a whole. */
export function isPlaced(source: unknown, path: string): boolean {
	return source !== undefined && path !== WHOLE_SCHEMA;
}

/** Whether one of an asset's schemas, as the page has them, shows a field that the server names. */
export function isShown(schemas: Record<string, unknown> | undefined, path: string): boolean {
	const shows = (columns: SchemaColumn[], above: string): boolean =>
		columns.some((c) => {
			const row = above ? `${above}.${c.name}` : c.name;
			return plainPath(fieldPath(c, row)) === plainPath(path) || shows(c.fields ?? [], row);
		});
	return Object.values(schemas ?? {}).some((held) => shows(parseSchema(held).columns, ''));
}

/** Whether an asset has a column that its page shows as personal data: one that Marmot holds, alone or with the whole table, or that somebody marked. */
export const hasPersonalColumns = (
	asset: Pick<Asset, 'field_annotations' | 'held_by' | 'personal_columns'>
): boolean =>
	!!asset.held_by ||
	!!asset.personal_columns?.length ||
	!!asset.field_annotations?.some((a) => a.pii);
