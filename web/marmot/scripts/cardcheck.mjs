/**
 * Checks every card Ask Marmot showed in saved eval transcripts: that it holds what its component needs, by its schema in
 * src/lib/assistant/schemas, and that it reads well. Exits with 1 and names the case and the card for each fault.
 *
 *   node scripts/cardcheck.mjs <a launch's directory, its transcripts directory or transcript files>...
 *
 * A transcript is what internal/core/assistant/evals writes. Values are formatted as the panel formats them, so what is
 * read here is what a person reads. scripts/test-cards.mjs shows every rule firing and staying quiet.
 */

import { readFileSync, readdirSync, statSync } from 'fs';
import { basename, dirname, join } from 'path';
import { fileURLToPath } from 'url';
import Ajv from 'ajv';
import addFormats from 'ajv-formats';
import {
	barLayout,
	heatmapLayout,
	lineLayout,
	multiplesLayout,
	num,
	parseTime,
	stackedLayout
} from '../src/lib/assistant/chart.ts';
import { cardCellFormat, columnScale, formatCell } from '../src/lib/assistant/querycard.ts';
import { isLocalHref } from '../src/lib/assistant/render.ts';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const schemas = join(root, 'src', 'lib', 'assistant', 'schemas');
const messages = JSON.parse(readFileSync(join(root, 'messages', 'en.json'), 'utf8'));

const ajv = new Ajv({ allErrors: true });
addFormats(ajv);

/** The card types, by the name of their schema. */
export const CARD_TYPES = readdirSync(schemas)
	.map((file) => basename(file, '.json'))
	.sort();
const validators = Object.fromEntries(
	CARD_TYPES.map((type) => [
		type,
		ajv.compile(JSON.parse(readFileSync(join(schemas, `${type}.json`), 'utf8')))
	])
);

/** What each rule holds. */
export const RULES = {
	schema: 'the card holds what its component needs',
	missing: 'what the message shows is there',
	'raw-id': 'no id, UUID or MRN is shown as text',
	'raw-name': 'no internal name or path is shown in place of words',
	template: 'no template mark or markup is shown as text',
	'no-value': 'no undefined, null or NaN is shown as text',
	json: 'no JSON is shown as text',
	empty: 'no title, line or table is empty',
	shape: 'columns and rows agree',
	long: 'long text is cut',
	link: 'a link leads to a page of Marmot',
	chart: 'the chart fits its data'
};

// The most characters of each kind of text, a little over where the server cuts them: Limits in internal/core/assistant/display.go, items.go, querycard.go and chart.go
const TITLE = 160;
const LINE = 400;
const NAME = 121;
const LABEL = 61;
const CELL = 201;
const CATEGORY = 81;

const UUID = /\b[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}\b/i;
const MRN = /\bmrn:\/\//i;
const HEX = /\b(?=[a-f]*\d)(?=\d*[a-f])[0-9a-f]{24,}\b/;
const TEMPLATE =
	/\{\{|\}\}|\$\{|<%|%>|<\||\|>|%![a-z]?\(|(?:^|\s)%[sdvq](?=$|[\s.,:;])|<\/?(?:chart|function|invoke|parameter|tool\w*|assistant|user|system)\b[^>]*>/i;
const NO_VALUE = /\bundefined\b|\bnull\b|\bNaN\b|\[object \w+\]|\bInvalid Date\b|<nil>/;
const ONLY_NO_VALUE = /^(?:undefined|null|NaN|<nil>|\[object \w+\]|Invalid Date|[-+]?Infinity)$/i;
const SNAKE = /^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$/;
/** A column whose heading already says that its values are ids */
const ID_COLUMN =
	/(?:^|[\s_.-])(?:id|ids|uuid|guid|mrn|key|hash|sha|ref|reference|token)$|[a-z0-9](?:Id|ID|Key|Hash|Ref)$/i;

function isJson(text) {
	const t = text.trim();
	if (!/^[[{]/.test(t)) return /\{\s*"[^"]*"\s*:/.test(t);
	try {
		return typeof JSON.parse(t) === 'object';
	} catch {
		return /^\{\s*"/.test(t);
	}
}

/** Gathers the faults of one card. */
class Card {
	faults = [];

	fault(rule, at, message) {
		this.faults.push({ rule, at, message });
	}

	/** One text a person reads. cell is a value from their own data, which may hold a word such as null in a sentence; ids is set where the heading already says it is one. */
	text(at, value, limit, { cell = false, ids = false, optional = false } = {}) {
		if (value === undefined && optional) return;
		const text = String(value);
		if (!text.trim()) {
			if (!cell) this.fault('empty', at, 'there is nothing to read');
			return;
		}
		if (!ids && (UUID.test(text) || MRN.test(text) || HEX.test(text)))
			this.fault('raw-id', at, quote(text));
		if ((cell ? ONLY_NO_VALUE : NO_VALUE).test(text.trim()))
			this.fault('no-value', at, quote(text));
		if (isJson(text)) this.fault('json', at, quote(text));
		else if (TEMPLATE.test(text)) this.fault('template', at, quote(text));
		const length = [...text].length;
		if (length > limit)
			this.fault('long', at, `${length} characters, over ${limit}: ${quote(text)}`);
	}

	/** A link, which a row may do without. */
	link(at, href) {
		const parts = href.split(/[/?&=#]/);
		if (!isLocalHref(href, 'http://marmot.local'))
			this.fault('link', at, `${quote(href)} is not a page of this site`);
		else if (parts.some((p) => ONLY_NO_VALUE.test(p)) || TEMPLATE.test(safeDecode(href)))
			this.fault('link', at, `${quote(href)} was not filled in`);
	}
}

const quote = (text) => JSON.stringify(text.length > 90 ? `${text.slice(0, 90)}…` : text);

function safeDecode(href) {
	try {
		return decodeURIComponent(href);
	} catch {
		return href;
	}
}

const LOCALE = 'en-GB';

function query(c, q) {
	const single = q.row_count === 1 && q.columns.length === 1 && q.rows.length === 1;
	c.text('basis', q.basis, LINE, { optional: true });
	if (q.row_count > 0 && q.columns.length === 0)
		c.fault('empty', 'columns', `there are ${q.row_count} rows and no columns`);
	if (q.row_count > 0 && q.rows.length === 0)
		c.fault('empty', 'rows', `none of the ${q.row_count} rows is there`);
	if (q.rows.length > q.row_count)
		c.fault('shape', 'rows', `${q.rows.length} rows of a result of ${q.row_count}`);
	q.columns.forEach((name, i) => c.text(`columns[${i}]`, name, LABEL));
	if (q.rows.length && q.rows.every((row) => row.every((cell) => !cell.trim())))
		c.fault('empty', 'rows', 'every value is empty');
	q.rows.forEach((row, r) => {
		if (row.length !== q.columns.length)
			c.fault('shape', `rows[${r}]`, `${row.length} values under ${q.columns.length} columns`);
	});
	q.columns.forEach((name, i) => {
		const format = cardCellFormat(
			q,
			i,
			q.rows.map((row) => row[i])
		);
		// A single value takes the model's format whatever its column
		if (single && q.format) Object.assign(format, { format: q.format });
		q.rows.forEach((row, r) => {
			if (row[i] === undefined) return;
			c.text(`rows[${r}][${i}]`, formatCell(row[i], LOCALE, format), CELL, {
				cell: true,
				ids: ID_COLUMN.test(name)
			});
		});
	});
	if (q.chart) chart(c, q, q.chart);
}

const TIMED = ['line', 'multiples'];
const SPLIT = ['multiples', 'heatmap'];

function chart(c, q, ch) {
	const wrong = (message) => c.fault('chart', 'chart', `${ch.kind}: ${message}`);
	const { kind, rows } = ch;
	const named = { x: ch.x, y: ch.y, ...(ch.series ? { series: ch.series } : {}) };
	for (const [axis, name] of Object.entries(named))
		if (!q.columns.includes(name)) wrong(`${axis} is ${quote(name)}, which is no column`);
	if (new Set(Object.values(named)).size < Object.keys(named).length)
		wrong('two axes are the same column');
	if (ID_COLUMN.test(ch.y)) wrong(`${quote(ch.y)} names things, so its size says nothing`);
	if (SPLIT.includes(kind) !== !!ch.series) wrong(ch.series ? 'has a series' : 'has no series');
	const width = SPLIT.includes(kind) ? 3 : 2;
	if (rows.some((row) => row.length !== width)) {
		wrong(`a point has ${width} values`);
		return;
	}
	if (rows.length > q.row_count) wrong(`${rows.length} points from ${q.row_count} rows`);
	const values = rows.map((row) => num(row.at(-1)));
	if (values.some(Number.isNaN)) {
		wrong(`${quote(rows[values.findIndex(Number.isNaN)].at(-1))} is not a number`);
		return;
	}
	if (values.every((v) => v === 0)) wrong('every value is 0');
	if (new Set(rows.map((row) => JSON.stringify(row.slice(0, -1)))).size < rows.length)
		wrong('two points have the same place');
	if (ch.other && !['bar', 'multiples'].includes(kind)) wrong('has nothing to fold');
	if (ch.other && Number.isNaN(num(ch.other.value))) wrong('what is folded has no number');

	if (TIMED.includes(kind)) {
		const times = rows.map((row) => parseTime(row[0]).getTime());
		if (times.some(Number.isNaN)) {
			wrong(`${quote(rows[times.findIndex(Number.isNaN)][0])} is not a date`);
			return;
		}
		if (ch.partial && Number.isNaN(parseTime(ch.partial).getTime()))
			wrong('the period left off is not a date');
		if (new Set(times).size < 4) wrong(`${new Set(times).size} points in time are too few`);
		if (
			times.some(
				(t, i) => i && (kind === 'line' || rows[i][1] === rows[i - 1][1]) && t < times[i - 1]
			)
		)
			wrong('the dates are out of order');
	} else if (ch.partial) wrong('has no period to leave off');
	if (kind === 'bar' || kind === 'stacked') {
		if (values.some((v) => v < 0)) wrong('a bar cannot show less than 0');
		if (values.some((v, i) => i && v > values[i - 1])) wrong('the largest is not first');
	}
	if (kind === 'bar' && rows.length > 12) wrong(`${rows.length} bars are too many`);
	if (kind === 'stacked' && rows.length > 5) wrong(`${rows.length} parts are too many`);
	const series = new Set(rows.map((row) => row[1])).size;
	if (kind === 'multiples' && (series < 2 || series > 8)) wrong(`${series} series`);
	if (kind === 'multiples' && rows.some((row) => !row[1].trim()) !== !!ch.other)
		wrong(ch.other ? 'what is folded has no line' : 'a series has no name');
	if (kind === 'heatmap' && Math.max(series, new Set(rows.map((row) => row[0])).size) > 31)
		wrong('an axis has too many values to read');

	const format = {
		column: ch.y,
		format: q.format,
		unit: q.unit,
		scale: columnScale(rows.map((r) => r.at(-1)))
	};
	const fmt = (raw) => formatCell(raw, LOCALE, format);
	rows.forEach((row, r) => {
		row.slice(TIMED.includes(kind) ? 1 : 0, -1).forEach((name, i) => {
			if (name.trim() || !ch.other)
				c.text(`chart.rows[${r}][${i}]`, name, CATEGORY, { ids: ID_COLUMN.test(ch.x) });
		});
		c.text(`chart.rows[${r}] value`, fmt(row.at(-1)), CELL, { cell: true });
	});
	// The narrowest and the usual width the panel gives a chart
	for (const w of [280, 400]) {
		const layout = {
			line: () => lineLayout(ch, w, fmt),
			bar: () => barLayout(ch, w, fmt, 'others'),
			stacked: () => stackedLayout(ch, w, (name) => name),
			multiples: () => multiplesLayout(ch, w, fmt, 'others'),
			heatmap: () => heatmapLayout(ch, w)
		}[kind]();
		if (!finite(layout)) wrong(`cannot be drawn ${w} pixels wide`);
	}
}

/** Whether every position in a layout is a number, and no path was drawn to one that is not. */
function finite(value) {
	if (typeof value === 'number') return Number.isFinite(value);
	if (typeof value === 'string') return !/\bNaN\b/.test(value);
	if (value instanceof Date) return !Number.isNaN(value.getTime());
	return !value || typeof value !== 'object' || Object.values(value).every(finite);
}

function change(c, a) {
	const d = a.display;
	c.text(d ? 'display.title' : 'summary', d?.title ?? a.summary, TITLE);
	if (!d) return;
	c.text('display.done_title', d.done_title, TITLE, { optional: true });
	c.text('display.verb', d.verb, 30);
	d.changes?.forEach((line, i) => {
		const at = `display.changes[${i}]`;
		c.text(`${at}.field`, line.field, LABEL, { optional: true });
		if (line.field && SNAKE.test(line.field)) c.fault('raw-name', `${at}.field`, quote(line.field));
		c.text(`${at}.before`, line.before, NAME, { optional: true });
		c.text(`${at}.after`, line.after, NAME);
	});
}

function agentDraft(c, { agent, draft, does_not_save }) {
	if (agent) {
		c.text('agent.name', agent.name, NAME);
		c.link('agent.url', agent.url);
		return;
	}
	if (!draft) return;
	c.text('draft.name', draft.name, NAME);
	c.text('draft.summary', draft.summary, LINE);
	c.text('draft.prompt', draft.prompt, Infinity);
	c.text('does_not_save', does_not_save, LINE, { optional: true });
	c.text('draft.model_warning', draft.model_warning, LINE, { optional: true });
	for (const list of ['assumptions', 'dropped'])
		draft[list]?.forEach((line, i) => c.text(`draft.${list}[${i}]`, line, LINE));
	for (const list of ['reads', 'writes'])
		draft[list]?.forEach(({ binding }, i) => {
			const at = `draft.${list}[${i}].binding`;
			c.text(`${at}.title`, binding.title || binding.action, NAME);
			if (SNAKE.test(binding.title || binding.action))
				c.fault('raw-name', `${at}.title`, quote(binding.title || binding.action));
			c.text(`${at}.source`, binding.source, NAME);
			Object.entries(binding.params ?? {}).forEach(([name, p]) =>
				p.values?.forEach((v) => c.text(`${at}.params.${name}`, v, NAME))
			);
		});
	draft.needs_switching_on?.forEach((n, i) =>
		c.text(`draft.needs_switching_on[${i}]`, n.title || n.name, NAME)
	);
	c.text('draft.reports_to.name', draft.reports_to?.name, NAME, { optional: true });
	c.text('draft.runs_on.name', draft.runs_on?.name, NAME, { optional: true });
}

function toolChange(c, d) {
	// A long summary is folded, and the title is then the tool's
	c.text('summary', d.summary || d.tool_title || d.action, Infinity);
	if (!d.summary && SNAKE.test(d.tool_title || d.action))
		c.fault('raw-name', 'tool_title', quote(d.tool_title || d.action));
	c.text('source', d.source, NAME);
	c.text('target', d.target, Infinity);
	c.text('error', d.error, Infinity, { optional: true });
	c.text('run_as.name', d.run_as.name, NAME);
	const shown = d.result ?? d.plan;
	if (shown?.summary) c.text('plan.summary', shown.summary, Infinity);
	for (const side of ['before', 'after'])
		if (shown?.[side] && typeof shown[side] === 'object' && !Array.isArray(shown[side]))
			for (const [field, value] of Object.entries(shown[side]))
				c.text(
					`plan.${side}.${field}`,
					typeof value === 'string' ? value : JSON.stringify(value),
					Infinity,
					{ cell: true, ids: ID_COLUMN.test(field) }
				);
	[...(d.plan?.warnings ?? []), ...(d.result?.warnings ?? [])].forEach((w, i) =>
		c.text(`warnings[${i}]`, w, Infinity)
	);
	for (const [what, option] of Object.entries(d.can))
		c.text(`can.${what}.reason`, option.reason, LINE, { optional: true });
}

const READ = {
	query,
	items(c, { items }) {
		items.forEach((item, i) => {
			c.text(`items[${i}].name`, item.name, NAME);
			// The server falls back to the kind for a thing without a name
			if (
				item.name === item.kind ||
				(SNAKE.test(item.kind) && item.name === item.kind.replace(/_/g, ' '))
			)
				c.fault('raw-name', `items[${i}].name`, `${quote(item.name)} is what kind of thing it is`);
			c.text(`items[${i}].detail`, item.detail, NAME, { optional: true });
			c.text(`items[${i}].type`, item.type, NAME, { optional: true });
			if (item.href) c.link(`items[${i}].href`, item.href);
		});
	},
	navigate(c, { path, label }) {
		c.text('label', label, LABEL);
		if (label.startsWith('/')) c.fault('raw-name', 'label', `${quote(label)} is a path`);
		c.link('path', path);
	},
	step(c, { label, reason }) {
		// A tool of the catalog has words of its own in the panel, and any other step comes with its words
		if (!messages[`assistant_tool_${label}`]) {
			c.text('label', label, NAME);
			if (SNAKE.test(label)) c.fault('raw-name', 'label', `${quote(label)} is a tool's name`);
		}
		c.text('reason', reason, LINE, { optional: true });
	},
	notice: (c, { text }) => c.text('text', text, LINE),
	error: (c, { text }) => c.text('text', text, LINE, { optional: true }),
	change,
	'agent-draft': agentDraft,
	'tool-change': toolChange
};

/** The faults of one card: against its schema first, and how it reads only once it holds what it needs. */
export function checkCard(type, card) {
	const c = new Card();
	const valid = validators[type];
	if (!valid(card))
		for (const e of valid.errors)
			c.fault(
				'schema',
				e.instancePath || type,
				`${e.message}${e.params?.additionalProperty ? `: ${e.params.additionalProperty}` : ''}${e.params?.allowedValues ? `: ${e.params.allowedValues.join(', ')}` : ''}`
			);
	else READ[type](c, card);
	return c.faults;
}

/** An action as its cards: the change itself, or what it holds where another component draws it (isAgentDraft and isToolChange in held.ts). */
function actionCards(action) {
	const type =
		action.operation === 'draft_agent'
			? 'agent-draft'
			: action.stays && action.ref
				? 'tool-change'
				: 'change';
	const cards = [{ type: 'change', card: action, draws: type === 'change' }];
	if (type === 'change') return { type, cards };
	// What is no longer kept has no details, and its card says so
	if (action.details || action.status === 'pending')
		cards.push({ type, card: action.details ?? null, draws: true });
	return { type, cards };
}

const NOT_CARDS = ['user', 'assistant'];

/** Every card of a transcript with its faults. */
export function checkTranscript(transcript) {
	const found = [];
	const actions = new Map();
	const seen = new Set();
	const turns = transcript.turns ?? [];
	// A change is sent again each time it moves on, so the last one is how its card ended
	for (const turn of turns)
		for (const e of turn.events ?? []) if (e.name === 'action') actions.set(e.data.id, e.data);
	turns.forEach((turn, t) => {
		const sent = (turn.events ?? []).filter((e) => e.name === 'message').map((e) => e.data);
		for (const msg of [...(turn.stored ?? []), ...sent]) {
			if (seen.has(msg.id) || NOT_CARDS.includes(msg.role)) continue;
			seen.add(msg.id);
			const at = { turn: t + 1, message: msg.id };
			if (msg.role === 'action') {
				const action = actions.get(msg.body?.action_id);
				if (!action) {
					const message = `the change ${msg.body?.action_id} was never sent`;
					found.push({
						...at,
						type: 'change',
						faults: [{ rule: 'missing', at: 'action_id', message }]
					});
					continue;
				}
				const { type, cards } = actionCards(action);
				// The words of an action that another component draws are not shown, so only its fields are held
				const faults = cards.flatMap(({ type: part, card, draws }) =>
					checkCard(part, card).filter((f) => draws || f.rule === 'schema')
				);
				found.push({ ...at, type, faults });
			} else if (validators[msg.role])
				found.push({ ...at, type: msg.role, faults: checkCard(msg.role, msg.body) });
			else {
				const message = `the panel draws nothing for a message of ${quote(msg.role)}`;
				found.push({ ...at, type: msg.role, faults: [{ rule: 'missing', at: 'role', message }] });
			}
		}
	});
	return found;
}

function files(path) {
	if (!statSync(path).isDirectory()) return [path];
	const inside = join(path, 'transcripts');
	const dir = statSync(inside, { throwIfNoEntry: false })?.isDirectory() ? inside : path;
	return readdirSync(dir)
		.filter((f) => f.endsWith('.json'))
		.sort()
		.map((f) => join(dir, f));
}

function main(paths) {
	if (!paths.length) {
		console.error(
			'Say which transcripts to check: node scripts/cardcheck.mjs <directory or file>...'
		);
		return 2;
	}
	const counts = Object.fromEntries(CARD_TYPES.map((type) => [type, 0]));
	let read = 0;
	let faulty = 0;
	for (const file of paths.flatMap(files)) {
		const transcript = JSON.parse(readFileSync(file, 'utf8'));
		if (!transcript.case || !Array.isArray(transcript.turns)) {
			console.error(`${file} is not a transcript of an eval run`);
			return 2;
		}
		read++;
		for (const card of checkTranscript(transcript)) {
			counts[card.type] = (counts[card.type] ?? 0) + 1;
			if (card.faults.length) faulty++;
			for (const f of card.faults)
				console.error(
					`${transcript.case}, run ${transcript.run}, turn ${card.turn}: ${card.type} card ${card.message}, ${f.at}: ${f.rule}, ${f.message}`
				);
		}
	}
	if (!read) {
		console.error('There are no transcripts there');
		return 2;
	}
	const cards = Object.entries(counts);
	console.log(
		`${cards.reduce((sum, [, n]) => sum + n, 0)} cards in ${read} transcripts, ${faulty} with faults: ${cards.map(([type, n]) => `${type} ${n}`).join(', ')}`
	);
	return faulty ? 1 : 0;
}

if (process.argv[1] === fileURLToPath(import.meta.url))
	process.exitCode = main(process.argv.slice(2));
