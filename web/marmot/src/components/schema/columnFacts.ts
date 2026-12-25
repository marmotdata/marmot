import type { SchemaColumn } from '@marmotdata/elements/classes/schema-table.js';
import type { Asset, ColumnFact, KnownJoin, TableFacts, TestedKey } from '#lib/assets/types.ts';
import type { KnowledgeAboutItem } from '#lib/knowledge/api.ts';
import { getLocale } from '#lib/paraglide/runtime.js';
import { formatList } from '#lib/utils/format.ts';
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
	turnedOff: NonNullable<TableFacts['turned_off']>;
}

/** A column that nothing is known of. */
export const NOTHING: ColumnKnown = {
	words: [],
	tested: [],
	references: [],
	joins: [],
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

/** Whether something of it belongs in the column's row; the rest is for the panel alone. */
export function inRow(k: ColumnKnown): boolean {
	return (
		!!k.words.length ||
		!!k.key ||
		!!k.tested.length ||
		!!k.references.length ||
		!!k.joins.length ||
		!!k.fact?.values
	);
}

/** Sorts what is known of a table by column. Names match whatever their case, as the lists of keys and of columns may be written differently. */
export function knownColumns(
	asset: Pick<Asset, 'column_facts' | 'joins' | 'tested_keys' | 'table_facts'>,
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
			k = { words: [], tested: [], references: [], joins: [], turnedOff: [] };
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
	const named = (list: string[]) =>
		list
			.map((c) => c.toLowerCase())
			.sort()
			.join('\n');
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
	for (const f of asset.column_facts ?? []) {
		if (!f.values?.length && !f.empty) continue;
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
