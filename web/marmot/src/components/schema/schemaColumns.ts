import type { SchemaColumn } from '@marmotdata/elements/classes/schema-table.js';
import type { Field } from '#lib/schema/types.ts';
import type { FieldAnnotation } from '#lib/assets/types.ts';
import { processSchema, validateSchema } from '#lib/schema/utils.ts';

/** A row of the outline. path is the name its field has everywhere else, when the names of the rows above it do not make it up. */
export interface FieldColumn extends SchemaColumn {
	path?: string;
	fields?: FieldColumn[];
}

/** The path of markers on a schema as a whole. */
export const WHOLE_SCHEMA = '$';

/** What markers on a row are kept under: $ for one that stands for the whole schema. */
export function fieldPath(column: SchemaColumn, rowPath: string): string {
	return (column as FieldColumn).path ?? rowPath.replaceAll('[]', '');
}

/** The path that markers are kept under of the row the outline calls rowPath, or nothing when there is no such row. */
export function pathOfRow(columns: SchemaColumn[], rowPath: string): string {
	let found: SchemaColumn | undefined;
	let among = columns;
	for (const part of rowPath.split('.')) {
		found = among.find((c) => c.name === part);
		among = found?.fields ?? [];
	}
	return found ? fieldPath(found, rowPath) : '';
}

export interface ParsedSchema {
	columns: FieldColumn[];
	/** The document as the source wrote it, for the outline's JSON and YAML views; undefined when it is not JSON (protobuf text, for example). */
	source?: unknown;
	/** The original text when it is not JSON, shown as-is under the outline. */
	rawText?: string;
	example: unknown;
	warnings: string[];
}

// JSON Schema puts dates and IDs in `format`, so lift the ones the outline can name in everyday words into the type.
const FORMAT_TYPES: Record<string, string> = {
	'date-time': 'timestamp',
	date: 'date',
	time: 'time',
	uuid: 'uuid'
};

function toColumn(f: Field): FieldColumn {
	const symbols = Array.isArray(f.enum) ? f.enum.map((v) => String(v)) : undefined;
	const col: FieldColumn = {
		name: rowName(f.name ?? ''),
		type: (f.format && FORMAT_TYPES[f.format]) || (symbols?.length ? 'enum' : f.type || 'unknown')
	};
	if (f.description) col.description = f.description;
	if (f.primaryKey) col.primaryKey = true;
	if (f.required === true) col.nullable = false;
	else if (f.required === false) col.nullable = true;
	if (symbols?.length) col.symbols = symbols;
	if (f.default !== undefined && (f.default === null || typeof f.default !== 'object')) {
		col.default = f.default as string | number | boolean | null;
	}
	return col;
}

/** The last part of a name. One of an option may end in dots, which the outline can't find a row by. */
const rowName = (name: string): string =>
	name
		.split('.')
		.filter((part) => part.trim())
		.pop() ?? name.replaceAll('.', '');

/** A field's name without those of the row it is under. It may have dots in it. */
function ownName(name: string, above?: string): string {
	if (above && name.startsWith(above)) {
		const rest = name.slice(above.length).replace(/^\[\]\./, '.');
		if (rest.startsWith('.') && rest.length > 1) return rest.slice(1);
	}
	return name;
}

/** Turns the flat, indent-levelled field list the schema parsers produce into the nested outline `mm-schema-table` reads. */
export function fieldsToColumns(fields: Field[]): FieldColumn[] {
	interface Row {
		col: FieldColumn;
		own: string;
		path: string;
		rows: Row[];
	}
	const roots: Row[] = [];
	const stack: { level: number; name: string; row: Row }[] = [];
	for (const f of fields) {
		const level = f.indentLevel ?? 0;
		while (stack.length && stack[stack.length - 1].level >= level) stack.pop();
		const parent = stack[stack.length - 1];
		const own = ownName(f.name ?? '', parent?.name);
		const path = f.path ?? (f.name ?? '').replaceAll('[]', '');
		const row = { col: toColumn(f), own, path, rows: [] };
		(parent?.row.rows ?? roots).push(row);
		stack.push({ level, name: f.name ?? '', row });
	}
	const finish = (rows: Row[], above: string): FieldColumn[] => {
		// The outline finds a row by its name and splits that at dots, so a row has the last part of its name, or all parts with another sign between them where rows beside each other end alike
		const alike = (row: Row) => rows.some((r) => r.col.name === row.col.name && r.own !== row.own);
		const names = rows.map((r) =>
			alike(r) ? r.own.split('.').filter(Boolean).join(' › ') : r.col.name
		);
		return rows.map(({ col, path, rows }, i) => {
			col.name = names[i];
			const shown = above ? `${above}.${col.name}` : col.name;
			if (path !== fieldPath(col, shown)) col.path = path;
			if (rows.length) col.fields = finish(rows, shown);
			return col;
		});
	};
	return finish(roots, '');
}

/** Parses one stored schema (an object, a JSON string or other text) into outline columns plus what the views around it need. */
export function parseSchema(raw: unknown): ParsedSchema {
	let source: unknown = raw;
	let rawText: string | undefined;
	if (typeof raw === 'string') {
		try {
			source = JSON.parse(raw);
		} catch {
			source = undefined;
			rawText = raw;
		}
	}
	const { fields, example } = processSchema(source ?? raw);
	const warnings = (validateSchema(source ?? raw) as { message?: string }[]).map(
		(e) => e?.message || JSON.stringify(e)
	);
	return { columns: fieldsToColumns(fields), source, rawText, example, warnings };
}

/** Lays the markers people set (personal data, certified, an edited description, glossary terms) onto the outline, matching each annotation by the field's path. Terms carry their id, so the field panel can remove one, and a link to their glossary page when termHref is given. */
export function applyAnnotations(
	columns: FieldColumn[],
	annotations: FieldAnnotation[] | undefined,
	termHref?: (id: string) => string
): FieldColumn[] {
	if (!annotations?.length) return columns;
	const byPath = new Map(annotations.map((a) => [a.path, a]));
	const walk = (cols: FieldColumn[], prefix: string): FieldColumn[] =>
		cols.map((c) => {
			const path = prefix ? `${prefix}.${c.name}` : c.name;
			const a = byPath.get(fieldPath(c, path));
			const next: FieldColumn = { ...c };
			if (c.fields) next.fields = walk(c.fields, path);
			if (!a) return next;
			if (a.pii) next.pii = true;
			if (a.certified) next.certified = true;
			if (a.glossary_terms.length) {
				next.glossaryTerms = a.glossary_terms.map((t) => ({
					id: t.id,
					name: t.name,
					href: termHref?.(t.id)
				}));
			}
			if (a.description) {
				next.description = a.description;
				next.descriptionSource = 'user';
			}
			return next;
		});
	return walk(columns, '');
}
