import type { ResultFigure, ResultTable, RunResult } from './api.ts';

// An agent result is text written by a model that read data nobody vetted, so it is never handed to
// a markdown or HTML renderer. This module turns it into a small tree of plain values (paragraphs,
// line breaks, simple lists, bold, figures and tables) and the components print each one as text.
// Nothing here can produce a link, an image or markup: anything it does not recognise stays the
// literal characters the model wrote.

export type Inline =
	| { kind: 'text'; text: string; strong: boolean; code?: boolean }
	| { kind: 'figure'; figure: ResultFigure; strong: boolean };

export type Block =
	| { kind: 'paragraph'; lines: Inline[][] }
	| { kind: 'list'; ordered: boolean; start: number; items: Inline[][] }
	| { kind: 'table'; table: ResultTable };

export interface RenderedResult {
	blocks: Block[];
	/** True when the template could not be used and the blocks come from the summary instead. */
	fromSummary: boolean;
}

class TemplateError extends Error {}

// The same shape the server accepts when it checks a submitted result
const PLACEHOLDER = /\{\{\s*(table:)?\s*([A-Za-z0-9_]+)\s*\}\}/g;
// A bold marker, or a backslash escape: the server escapes the values it substitutes into the summary
const MARK = /\\([!-/:-@[-`{-~])|\*\*/g;
const LIST_ITEM = /^\s*(?:([-*+])|(\d{1,9})[.)])\s+(.*)$/;
const HEADING = /^\s*#{1,6}\s+(.*?)\s*#*\s*$/;

interface Lookup {
	figures: Map<string, ResultFigure>;
	tables: Map<string, ResultTable>;
}

type Piece = { text: string } | { figure: ResultFigure } | { table: ResultTable };

// Splits one line at its placeholders. With no lookup the line is the summary, which has no
// placeholders, and braces are ordinary characters.
function pieces(line: string, lookup: Lookup | null): Piece[] {
	if (!lookup) return [{ text: line }];
	const out: Piece[] = [];
	let last = 0;
	const literal = (text: string) => {
		if (text.includes('{{') || text.includes('}}')) {
			throw new TemplateError('unreadable placeholder');
		}
		if (text) out.push({ text });
	};
	for (const match of line.matchAll(PLACEHOLDER)) {
		literal(line.slice(last, match.index));
		last = match.index + match[0].length;
		if (match[1]) {
			const table = lookup.tables.get(match[2]);
			if (!table) throw new TemplateError(`unknown table ${match[2]}`);
			out.push({ table });
		} else {
			const figure = lookup.figures.get(match[2]);
			if (!figure) throw new TemplateError(`unknown figure ${match[2]}`);
			out.push({ figure });
		}
	}
	literal(line.slice(last));
	return out;
}

// Inline code is text between a pair of backticks, printed in a <code> as it was written.
const CODE = /`([^`\n]+)`/g;

// Bold is text between a pair of "**" and inline code text between backticks. An unpaired marker
// stays as written, and a backslash before punctuation gives that character with no meaning attached.
function inline(run: Piece[], strongAll = false): Inline[] {
	type Token = { text: string } | { code: string } | { figure: ResultFigure } | { marker: true };
	const tokens: Token[] = [];
	const marks = (text: string) => {
		let last = 0;
		for (const match of text.matchAll(MARK)) {
			if (match.index > last) tokens.push({ text: text.slice(last, match.index) });
			tokens.push(match[1] ? { text: match[1] } : { marker: true });
			last = match.index + match[0].length;
		}
		if (last < text.length) tokens.push({ text: text.slice(last) });
	};
	for (const piece of run) {
		if ('figure' in piece) {
			tokens.push({ figure: piece.figure });
			continue;
		}
		if (!('text' in piece)) continue;
		let last = 0;
		for (const match of piece.text.matchAll(CODE)) {
			marks(piece.text.slice(last, match.index));
			tokens.push({ code: match[1] });
			last = match.index + match[0].length;
		}
		marks(piece.text.slice(last));
	}

	let pairs = Math.floor(tokens.filter((t) => 'marker' in t).length / 2) * 2;
	let strong = false;
	const out: Inline[] = [];
	const push = (text: string) => {
		const previous = out[out.length - 1];
		const bold = strong || strongAll;
		if (previous?.kind === 'text' && previous.strong === bold && !previous.code)
			previous.text += text;
		else out.push({ kind: 'text', text, strong: bold });
	};
	for (const token of tokens) {
		if ('figure' in token) {
			out.push({ kind: 'figure', figure: token.figure, strong: strong || strongAll });
		} else if ('code' in token) {
			out.push({ kind: 'text', text: token.code, strong: strong || strongAll, code: true });
		} else if ('text' in token) {
			push(token.text);
		} else if (pairs > 0) {
			pairs -= 1;
			strong = !strong;
		} else {
			push('**');
		}
	}
	return out;
}

/**
 * Line breaks a model wrote as the two characters "\n" instead of a break. Only text with no real
 * break is changed, so a literal backslash-n in text that is otherwise laid out stays as written.
 */
export function unescapeBreaks(text: string): string {
	return text.includes('\n') ? text : text.replace(/\\n/g, '\n');
}

function parse(text: string, lookup: Lookup | null): Block[] {
	text = unescapeBreaks(text);
	const blocks: Block[] = [];
	let paragraph: Inline[][] = [];
	let list: { ordered: boolean; start: number; items: Inline[][] } | null = null;

	const flushParagraph = () => {
		if (paragraph.length > 0) blocks.push({ kind: 'paragraph', lines: paragraph });
		paragraph = [];
	};
	const flushList = () => {
		if (list && list.items.length > 0) blocks.push({ kind: 'list', ...list });
		list = null;
	};
	const flush = () => {
		flushParagraph();
		flushList();
	};

	// A table is a block of its own: the text around its placeholder goes to `add`, and the table lands between.
	const withTables = (content: string, add: (run: Piece[]) => void, before: () => void) => {
		let run: Piece[] = [];
		const emit = () => {
			const hasContent = run.some((p) => !('text' in p) || p.text.trim() !== '');
			if (hasContent) add(run);
			run = [];
		};
		for (const piece of pieces(content, lookup)) {
			if ('table' in piece) {
				emit();
				before();
				blocks.push({ kind: 'table', table: piece.table });
			} else {
				run.push(piece);
			}
		}
		emit();
	};

	for (const raw of text.replace(/\r\n?/g, '\n').split('\n')) {
		if (raw.trim() === '') {
			flush();
			continue;
		}
		const heading = HEADING.exec(raw);
		if (heading) {
			flush();
			withTables(
				heading[1],
				(run) => blocks.push({ kind: 'paragraph', lines: [inline(run, true)] }),
				flush
			);
			continue;
		}
		const item = LIST_ITEM.exec(raw);
		if (item) {
			flushParagraph();
			const ordered = item[2] !== undefined;
			const start = ordered ? Number(item[2]) : 1;
			withTables(
				item[3],
				(run) => {
					if (!list || list.ordered !== ordered) {
						flushList();
						list = { ordered, start, items: [] };
					}
					list.items.push(inline(run));
				},
				flushList
			);
			continue;
		}
		flushList();
		withTables(raw.trim(), (run) => paragraph.push(inline(run)), flushParagraph);
	}
	flush();
	return blocks;
}

/**
 * The blocks to show for a result. The template is preferred, because its figures and tables keep
 * their link to the query that produced them. When it is missing or names a figure or table the
 * result does not carry, the summary is shown instead, as plain text.
 */
export function renderResult(result: RunResult): RenderedResult {
	const template = result.template ?? '';
	if (template.trim() !== '') {
		const lookup: Lookup = {
			figures: new Map((result.figures ?? []).map((f) => [f.id, f])),
			tables: new Map((result.tables ?? []).map((t) => [t.id, t]))
		};
		try {
			return { blocks: parse(template, lookup), fromSummary: false };
		} catch (err) {
			if (!(err instanceof TemplateError)) throw err;
		}
	}
	return { blocks: parse(result.summary ?? '', null), fromSummary: true };
}

/** A whole ISO time as a person reads it, in UTC as the server writes it in the text: midnight is its date alone, which is how a date column arrives. */
export function timeText(value: string): string | undefined {
	if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/.test(value))
		return undefined;
	const at = new Date(value);
	if (Number.isNaN(at.getTime())) return undefined;
	const [date, time] = at.toISOString().slice(0, 19).split('T');
	if (time === '00:00:00') return date;
	return `${date} ${time.endsWith(':00') ? time.slice(0, 5) : time} UTC`;
}

/** A cell or figure value as text. Nothing a query returned is ever treated as markup. */
export function cellText(value: unknown): string {
	if (value === null || value === undefined) return '';
	if (typeof value === 'string') return timeText(value) ?? value;
	if (typeof value === 'number' || typeof value === 'boolean' || typeof value === 'bigint') {
		return String(value);
	}
	try {
		return JSON.stringify(value) ?? '';
	} catch {
		return String(value);
	}
}
