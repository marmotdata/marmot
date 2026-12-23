/**
 * Lays out the chart a query card draws, from the rows the server chose it for (internal/core/assistant/chart.go).
 * Pure: it returns positions and values for QueryChart.svelte to draw, and words come from the caller, so it can be
 * checked without a browser (scripts/test-charts.mjs).
 *
 * The rules are the design system's: grey first with the one series that matters in the primary colour, labels
 * at the ends of lines and bars in 11px mono, range-frame axes from the data's minimum to its maximum, at most three
 * dotted gridlines, outward 4px ticks and no box.
 */

import { bisector, max, min } from 'd3-array';
import { scaleLinear, scaleUtc } from 'd3-scale';
import { area, line } from 'd3-shape';
import type { Chart } from './api.ts';
import { figureLabel } from './querycard.ts';

/** The width of one character of 11px Geist Mono, for fitting labels without measuring them */
export const MONO_CHAR = 6.6;
/** How far a tick reaches out from its axis */
export const TICK = 4;

/** The width a label of this many characters takes in 11px mono */
export function textWidth(text: string): number {
	return [...text].length * MONO_CHAR;
}

/** text cut with an ellipsis to fit width */
export function fitText(text: string, width: number): string {
	const chars = [...text];
	const fits = Math.floor(width / MONO_CHAR + 1e-6);
	if (chars.length <= fits) return text;
	if (fits <= 1) return '';
	return chars.slice(0, fits - 1).join('') + '…';
}

/** A cell as a number, or NaN when it is not one */
export function num(raw: string | undefined): number {
	const text = (raw ?? '').trim();
	return /^[-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]\d+)?$/.test(text) ? Number(text) : NaN;
}

/** An ISO date or time as the server writes one: a date alone is midnight UTC */
export function parseTime(iso: string): Date {
	return /^\d{4}-\d{2}-\d{2}$/.test(iso) ? new Date(`${iso}T00:00:00Z`) : new Date(iso);
}

/** The first and the last time of a chart's rows, which come one series after another where there is more than one */
export function timeSpan(rows: string[][]): [string, string] {
	const xs = rows.map((r) => r[0]).sort((a, b) => parseTime(a).getTime() - parseTime(b).getTime());
	return [xs[0], xs[xs.length - 1]];
}

/** Whether every time is midnight, so the axis shows days rather than times */
export function datesOnly(xs: string[]): boolean {
	return xs.every((x) => /^\d{4}-\d{2}-\d{2}$/.test(x));
}

/** A value's label, from the caller's formatter */
export type Format = (raw: string) => string;

export interface Bar {
	label: string;
	raw: string;
	value: number;
	text: string;
	/** the category in full, for the tooltip and what a screen reader hears */
	name: string;
	/** top of the bar's row */
	y: number;
	/** where its label and the bar itself sit in the row */
	labelY: number;
	barY: number;
	width: number;
	/** the one bar that matters: the largest */
	primary: boolean;
	/** the bar the smallest were folded into */
	other: boolean;
}

export interface BarLayout {
	bars: Bar[];
	labelWidth: number;
	/** labels sit above their bars, as one beside its bar would have been cut */
	labelsAbove: boolean;
	/** where the bars start */
	x0: number;
	height: number;
	barHeight: number;
	/** the sum of every value, folded ones included */
	total: number;
}

export const BAR_HEIGHT = 16;
export const BAR_GAP = 8;
/** the line a label takes above its bar */
export const BAR_LABEL_ROW = 16;

/**
 * A ranking as sorted horizontal bars: the label on the left, or above each bar when one would not fit there, the value in mono at the end of each bar, the largest
 * in the primary colour. otherLabel names the folded bar, such as "4 other services".
 */
export function barLayout(chart: Chart, width: number, fmt: Format, otherLabel = ''): BarLayout {
	const rows = chart.rows.map(([label, raw]) => ({ label, raw, value: num(raw), other: false }));
	if (chart.other) {
		rows.push({
			label: otherLabel,
			raw: chart.other.value,
			value: num(chart.other.value),
			other: true
		});
	}
	const texts = rows.map((r) => fmt(r.raw));
	const valueWidth = (max(texts, textWidth) ?? 0) + 6;
	// A label that would be cut beside its bar goes above it instead, at the panel's full width, so long names such as a cloud's services read whole
	const longest = max(rows, (r) => textWidth(r.label)) ?? 0;
	const labelsAbove = longest > Math.round(width * 0.38);
	const labelWidth = labelsAbove ? width : longest;
	const x0 = labelsAbove ? 0 : labelWidth + 8;
	const rowHeight = (labelsAbove ? BAR_LABEL_ROW : 0) + BAR_HEIGHT + BAR_GAP;
	const top = max(rows, (r) => r.value) ?? 0;
	const scale = scaleLinear()
		.domain([0, top > 0 ? top : 1])
		.range([0, Math.max(width - x0 - valueWidth, 1)]);
	const bars = rows.map((r, i) => ({
		label: fitText(r.label, labelWidth),
		name: r.label,
		raw: r.raw,
		value: r.value,
		text: texts[i],
		y: i * rowHeight,
		labelY: labelsAbove ? BAR_LABEL_ROW / 2 - 2 : BAR_HEIGHT / 2,
		barY: labelsAbove ? BAR_LABEL_ROW : 0,
		// A value too small to see still shows a sliver, so no bar reads as missing
		width: r.value > 0 ? Math.max(scale(r.value), 1) : 0,
		primary: i === 0 && !r.other,
		other: r.other
	}));
	return {
		bars,
		labelWidth,
		labelsAbove,
		x0,
		height: rows.length * rowHeight - BAR_GAP,
		barHeight: BAR_HEIGHT,
		total: rows.reduce((sum, r) => sum + (Number.isFinite(r.value) ? r.value : 0), 0)
	};
}

/** Whether a column's values add up to something meaningful, so a total is worth showing: not an average, a rate or a share. The server gives the model the same total (chartTotal in internal/core/assistant/chart.go). */
export function additive(column: string, format?: string): boolean {
	if (format === 'percent') return false;
	return !/(avg|average|mean|median|rate|ratio|pct|percent|share|p\d\d|min|max|latency|duration)/i.test(
		column
	);
}

export interface Point {
	x: number;
	y: number;
	at: Date;
	iso: string;
	raw: string;
	value: number;
}

export interface Annotation {
	/** the point it marks */
	x: number;
	y: number;
	/** where the leader line ends and the caption sits */
	captionY: number;
	captionX: number;
	anchor: 'start' | 'middle' | 'end';
	point: Point;
	kind: 'peak' | 'low';
}

export interface LineLayout {
	points: Point[];
	line: string;
	area: string;
	/** the plot's edges */
	left: number;
	right: number;
	top: number;
	bottom: number;
	/** range frame: the y axis runs from the lowest value to the highest, the x axis from the first time to the last; their text is the axis's, which may be shortened */
	yMin: { y: number; raw: string; text: string };
	yMax: { y: number; raw: string; text: string };
	/** dotted gridlines between, at most three */
	grid: number[];
	/** where the x axis runs, under the low's caption */
	axisY: number;
	annotations: Annotation[];
	last: Point;
	lastText: string;
	height: number;
}

export const LINE_HEIGHT = 176;

/** The raw value of the lowest and highest y in rows */
function extremes(values: { raw: string; value: number }[]) {
	let lo = values[0];
	let hi = values[0];
	for (const v of values) {
		if (v.value < lo.value) lo = v;
		if (v.value > hi.value) hi = v;
	}
	return { lo, hi };
}

/**
 * One series over time: a line with a flat area tint under it, range-frame axes with their endpoints labelled, the
 * peak and the low annotated with leader lines, and the last point marked with its value. axis labels the axis's ends,
 * which may be shorter than a value's own label, as $12K is.
 */
export function lineLayout(
	chart: Chart,
	width: number,
	fmt: Format,
	height = LINE_HEIGHT,
	axis: Format = fmt
): LineLayout {
	const data = chart.rows.map(([iso, raw]) => ({ iso, raw, value: num(raw), at: parseTime(iso) }));
	const { lo, hi } = extremes(data);
	const minText = axis(lo.raw);
	const maxText = axis(hi.raw);
	const lastText = fmt(data[data.length - 1].raw);
	// Room for the range frame's labels on the left and the last value on the right
	const left = Math.max(textWidth(minText), textWidth(maxText)) + TICK + 10;
	const right = width - textWidth(lastText) - 10;
	// Room for a caption over the peak and under the low, and the dates under the axis
	const top = 22;
	const bottom = height - 48;
	const x = scaleUtc()
		.domain([data[0].at, data[data.length - 1].at])
		.range([left, Math.max(right, left + 1)]);
	const y = scaleLinear()
		.domain(lo.value === hi.value ? [lo.value - 1, hi.value + 1] : [lo.value, hi.value])
		.range([bottom, top]);
	const points: Point[] = data.map((d) => ({ ...d, x: x(d.at), y: y(d.value) }));
	const path =
		line<Point>()
			.x((p) => p.x)
			.y((p) => p.y)(points) ?? '';
	const fill =
		area<Point>()
			.x((p) => p.x)
			.y0(bottom)
			.y1((p) => p.y)(points) ?? '';
	const grid = y
		.ticks(3)
		.filter((v) => v > lo.value && v < hi.value)
		.slice(0, 3)
		.map((v) => y(v));

	const last = points[points.length - 1];
	const annotations: Annotation[] = [];
	const peak = points.find((p) => p.raw === hi.raw && p.value === hi.value);
	const low = points.find((p) => p.raw === lo.raw && p.value === lo.value);
	for (const [kind, p] of [
		['peak', peak],
		['low', low]
	] as const) {
		// The last point is labelled already, and a flat line has no peak
		if (!p || p === last || hi.value === lo.value) continue;
		annotations.push({
			x: p.x,
			y: p.y,
			captionY: kind === 'peak' ? top - 10 : bottom + 14,
			captionX: p.x,
			anchor: p.x < left + 60 ? 'start' : p.x > right - 60 ? 'end' : 'middle',
			point: p,
			kind
		});
	}
	return {
		points,
		line: path,
		area: fill,
		left,
		right,
		top,
		bottom,
		yMin: { y: y(lo.value), raw: lo.raw, text: minText },
		yMax: { y: y(hi.value), raw: hi.raw, text: maxText },
		grid,
		axisY: bottom + 30,
		annotations,
		last,
		lastText,
		height
	};
}

/** The index of the point nearest px along x, for the tooltip */
export function nearest(points: { x: number }[], px: number): number {
	if (points.length === 0) return -1;
	const i = bisector<{ x: number }, number>((p) => p.x).center(points, px);
	return Math.max(0, Math.min(points.length - 1, i));
}

export interface Multiple {
	/** the series in full, for the tooltip and what a screen reader hears */
	name: string;
	/** the name as shown: one or two lines, the last cut with an ellipsis when it runs on */
	lines: string[];
	/** where the name's first line sits, from the panel's top; a name of fewer lines starts lower, so every name ends just over its plot */
	nameY: number;
	/** the rule just under the line's lowest point */
	floorY: number;
	/** the panel's top left corner; every panel is the same height */
	left: number;
	top: number;
	width: number;
	points: Point[];
	line: string;
	last: Point;
	lastText: string;
	primary: boolean;
}

export interface MultiplesLayout {
	panels: Multiple[];
	/** the height of every panel: its name's room, its plot and the half of a value's label that can reach below the plot */
	panelHeight: number;
	/** where each panel's plot starts and ends, from the panel's top */
	plotTop: number;
	plotBottom: number;
	/** the shared x range, labelled once under the grid, under each column */
	first: Date;
	end: Date;
	/** where the dates' axis runs under the grid, where its ends are within a panel, and the left edge of each column */
	axisY: number;
	x0: number;
	x1: number;
	columns: number[];
	height: number;
}

export const MULTIPLE_PLOT = 28;
/** a line of a series' name */
export const MULTIPLE_NAME_LINE = 13;
/** between a name and the plot under it */
const MULTIPLE_NAME_GAP = 4;
const MULTIPLE_GAP_X = 16;
const MULTIPLE_GAP_Y = 16;
/** how far a value's label reaches above and below the point it marks */
const VALUE_HALF = 6;
/** between the grid's last row and the dates under it */
const MULTIPLE_AXIS_GAP = 10;

/** A name in at most two lines of width, broken between words, the second cut with an ellipsis when it runs on */
export function wrapName(name: string, width: number): string[] {
	if (textWidth(name) <= width) return [name];
	const words = name.split(/\s+/);
	let first = '';
	let i = 0;
	for (; i < words.length; i++) {
		const next = first ? `${first} ${words[i]}` : words[i];
		if (textWidth(next) > width) break;
		first = next;
	}
	// A first word too long for the line is cut where it runs out
	if (!first) return [fitText(name, width)];
	return [first, fitText(words.slice(i).join(' '), width)];
}

/**
 * One small line per series in a strict grid, the series with most in total marked. Rows that name no series are the
 * smallest series folded into one panel, which the server puts last, named otherLabel, such as "16 other services". Every panel is the same height and laid out the
 * same: its name, ending just over its plot, then its line through the middle of the plot, with its last value at its end and a rule
 * just under it. Every panel draws a change on the one scale, the scale of the series that moves most, so a flat line is flat beside a
 * busy one, and none sits on a floor shared with far larger series, away from its name. The shared dates are given once, under the grid
 * and clear of it, at the ends of each column's lines.
 */
export function multiplesLayout(
	chart: Chart,
	width: number,
	fmt: Format,
	otherLabel = ''
): MultiplesLayout {
	const order: string[] = [];
	const bySeries = new Map<string, { iso: string; raw: string; value: number; at: Date }[]>();
	for (const [iso, series, raw] of chart.rows) {
		const name = series === '' && chart.other ? otherLabel : series;
		if (!bySeries.has(name)) {
			bySeries.set(name, []);
			order.push(name);
		}
		bySeries.get(name)!.push({ iso, raw, value: num(raw), at: parseTime(iso) });
	}
	const all = [...bySeries.values()].flat();
	const columns = width >= 300 ? 2 : 1;
	const panelWidth = (width - MULTIPLE_GAP_X * (columns - 1)) / columns;
	const lastWidth =
		max(order, (name) => {
			const series = bySeries.get(name)!;
			return textWidth(fmt(series[series.length - 1].raw));
		}) ?? 0;
	// The line ends short of the panel's edge, leaving room for its last value
	const x1 = Math.max(panelWidth - lastWidth - 10, 1);
	const names = order.map((name) => wrapName(name, panelWidth));
	const nameLines = max(names, (lines) => lines.length) ?? 1;
	// The plot starts clear of the name, by more than half a value's label, so a last value at the top never meets it
	const plotTop = nameLines * MULTIPLE_NAME_LINE + MULTIPLE_NAME_GAP + VALUE_HALF;
	const plotBottom = plotTop + MULTIPLE_PLOT;
	const panelHeight = plotBottom + VALUE_HALF;
	const first = min(all, (d) => d.at) ?? new Date(0);
	const end = max(all, (d) => d.at) ?? new Date(0);
	const span = max(order, (name) => extentOf(bySeries.get(name)!)) || 1;
	const x = scaleUtc().domain([first, end]).range([0, x1]);
	const panels = order.map((name, i) => {
		const series = bySeries.get(name)!;
		const mid = ((min(series, (d) => d.value) ?? 0) + (max(series, (d) => d.value) ?? 0)) / 2;
		const y = scaleLinear()
			.domain([mid - span / 2, mid + span / 2])
			.range([plotBottom, plotTop]);
		const points = series.map((d) => ({ ...d, x: x(d.at), y: y(d.value) }));
		const last = points[points.length - 1];
		return {
			name,
			lines: names[i],
			nameY: (nameLines - names[i].length + 1) * MULTIPLE_NAME_LINE - 3,
			floorY: (max(points, (p) => p.y) ?? plotBottom) + 2,
			left: (i % columns) * (panelWidth + MULTIPLE_GAP_X),
			top: Math.floor(i / columns) * (panelHeight + MULTIPLE_GAP_Y),
			width: panelWidth,
			points,
			line:
				line<Point>()
					.x((p) => p.x)
					.y((p) => p.y)(points) ?? '',
			last,
			lastText: fmt(last.raw),
			primary: i === 0
		};
	});
	const rows = Math.ceil(order.length / columns);
	const gridBottom = rows * panelHeight + (rows - 1) * MULTIPLE_GAP_Y;
	const axisY = gridBottom + MULTIPLE_AXIS_GAP;
	return {
		panels,
		panelHeight,
		plotTop,
		plotBottom,
		first,
		end,
		axisY,
		x0: 0,
		x1,
		columns: Array.from(
			{ length: Math.min(columns, order.length) },
			(_, c) => c * (panelWidth + MULTIPLE_GAP_X)
		),
		height: axisY + TICK + 14
	};
}

/** How far a series' values run, its highest less its lowest */
function extentOf(series: { value: number }[]): number {
	return (max(series, (d) => d.value) ?? 0) - (min(series, (d) => d.value) ?? 0);
}

export interface Segment {
	label: string;
	raw: string;
	value: number;
	share: number;
	x: number;
	width: number;
	/** 0 is the largest part, in the primary colour; the rest are greys */
	tone: number;
	/** where its leader drops from the bar, at the part's middle */
	leaderX: number;
	/** the line under the bar its label sits on, counted from 0, and the label's left edge */
	labelRow: number;
	labelX: number;
	/** whether the label runs left from its leader, as it does in the right half */
	end: boolean;
}

export interface StackedLayout {
	segments: Segment[];
	barHeight: number;
	labelRows: number;
	total: number;
}

export const STACK_HEIGHT = 20;
const STACK_GAP = 2;
/** Space between a leader and its label, and between labels on one line */
const LABEL_GAP = 4;

/**
 * One 100% bar of a few parts of a whole, each labelled directly by a leader from its middle. A label runs right from
 * its leader in the left half and left in the right half, and takes the first line under the bar where it overlaps no
 * label and no leader crosses it. label gives a part's caption, such as "Hot 62%".
 */
export function stackedLayout(
	chart: Chart,
	width: number,
	label: (name: string, share: number) => string
): StackedLayout {
	const parts = chart.rows.map(([name, raw]) => ({ name, raw, value: Math.max(num(raw), 0) }));
	const total = parts.reduce((s, p) => s + p.value, 0) || 1;
	const usable = width - STACK_GAP * (parts.length - 1);
	let x = 0;
	const segments: Segment[] = parts.map((p, i) => {
		const share = p.value / total;
		const w = usable * share;
		const text = label(p.name, share);
		const textW = textWidth(text);
		const leaderX = x + w / 2;
		const end = leaderX > width / 2;
		const labelX = end
			? Math.max(leaderX - LABEL_GAP - textW, 0)
			: Math.min(leaderX + LABEL_GAP, Math.max(width - textW, 0));
		const seg = {
			label: text,
			raw: p.raw,
			value: p.value,
			share,
			x,
			width: w,
			tone: i,
			leaderX,
			labelRow: 0,
			labelX,
			end
		};
		x += w + STACK_GAP;
		return seg;
	});
	const n = segments.length;
	// Each label's span on either side of its leader: its own side first
	const sides = segments.map((seg) => {
		const textW = textWidth(seg.label);
		return [seg.end, !seg.end].map((end) => {
			const labelX = end
				? Math.max(seg.leaderX - LABEL_GAP - textW, 0)
				: Math.min(seg.leaderX + LABEL_GAP, Math.max(width - textW, 0));
			return { end, labelX, from: labelX - LABEL_GAP, to: labelX + textW + LABEL_GAP };
		});
	});
	// A part has at most five labels, so every way of placing them is tried: the fewest lines, then the fewest
	// labels on their other side, then no leader through a label, or failing that the fewest
	let best = { cost: Infinity, rows: [] as number[], flips: [] as number[] };
	const rows = new Array<number>(n).fill(0);
	const flips = new Array<number>(n).fill(0);
	const score = (): number => {
		let crossings = 0;
		for (let i = 0; i < n; i++) {
			const a = sides[i][flips[i]];
			for (let j = 0; j < n; j++) {
				if (i === j) continue;
				const b = sides[j][flips[j]];
				if (rows[i] === rows[j] && a.to > b.from && a.from < b.to) return Infinity;
				// j's leader runs down past i's line through i's label
				if (rows[j] > rows[i] && segments[j].leaderX >= a.from && segments[j].leaderX <= a.to)
					crossings++;
			}
		}
		const lines = Math.max(...rows) + 1;
		return crossings * 1000 + lines * 10 + flips.reduce((s, f) => s + f, 0);
	};
	const search = (i: number) => {
		if (i === n) {
			const cost = score();
			if (cost < best.cost) best = { cost, rows: [...rows], flips: [...flips] };
			return;
		}
		for (let r = 0; r < n; r++) {
			for (let f = 0; f < 2; f++) {
				rows[i] = r;
				flips[i] = f;
				search(i + 1);
			}
		}
	};
	search(0);
	segments.forEach((seg, i) => {
		const side = sides[i][best.flips[i]];
		seg.labelRow = best.rows[i];
		seg.labelX = side.labelX;
		seg.end = side.end;
	});
	return {
		segments,
		barHeight: STACK_HEIGHT,
		labelRows: Math.max(...segments.map((seg) => seg.labelRow)) + 1,
		total
	};
}

/** The weekdays a heatmap's axis may name, in order, so Monday comes before Tuesday whatever order the rows came in */
const WEEKDAYS = [
	['mon', 'monday'],
	['tue', 'tues', 'tuesday'],
	['wed', 'wednesday'],
	['thu', 'thur', 'thurs', 'thursday'],
	['fri', 'friday'],
	['sat', 'saturday'],
	['sun', 'sunday']
];

/** An axis's values in reading order: whole numbers by size, weekdays from Monday, anything else as the rows first gave them */
export function axisOrder(values: string[]): string[] {
	const seen = [...new Set(values)];
	if (seen.every((v) => /^-?\d+$/.test(v))) return seen.sort((a, b) => Number(a) - Number(b));
	const day = (v: string) => WEEKDAYS.findIndex((names) => names.includes(v.toLowerCase()));
	if (seen.every((v) => day(v) >= 0)) return seen.sort((a, b) => day(a) - day(b));
	return seen;
}

export interface Cell {
	x: number;
	y: number;
	column: string;
	row: string;
	raw: string;
	value: number;
	/** its contour band, 0 the lightest */
	band: number;
}

export interface HeatmapLayout {
	cells: Cell[];
	columns: { name: string; x: number; shown: boolean }[];
	rows: { name: string; y: number }[];
	cellWidth: number;
	cellHeight: number;
	labelWidth: number;
	/** the cell with the highest value, annotated */
	peak: Cell;
	height: number;
	top: number;
}

/** How many contour bands a heatmap's values fall into, the heaviest drawn as the index contour */
export const BANDS = 5;

/** The band of value between lo and hi: equal steps, so a band always means the same range of values */
export function band(value: number, lo: number, hi: number): number {
	if (hi <= lo) return BANDS - 1;
	return Math.min(BANDS - 1, Math.floor(((value - lo) / (hi - lo)) * BANDS));
}

/** Two discrete axes, such as hour by weekday, as a grid of cells in contour bands; the highest cell is annotated. */
export function heatmapLayout(chart: Chart, width: number): HeatmapLayout {
	const xs = axisOrder(chart.rows.map((r) => r[0]));
	const ss = axisOrder(chart.rows.map((r) => r[1]));
	const labelWidth = Math.min(max(ss, textWidth) ?? 0, Math.round(width * 0.3)) + 8;
	const cellWidth = (width - labelWidth) / xs.length;
	const cellHeight = Math.min(Math.max(cellWidth, 12), 22);
	const values = chart.rows.map((r) => num(r[2]));
	const lo = min(values) ?? 0;
	const hi = max(values) ?? 0;
	// The annotation over the grid takes the first line
	const top = 20;
	const cells = chart.rows.map(([column, row, raw]) => {
		const value = num(raw);
		return {
			x: labelWidth + xs.indexOf(column) * cellWidth,
			y: top + ss.indexOf(row) * cellHeight,
			column,
			row,
			raw,
			value,
			band: band(value, lo, hi)
		};
	});
	// Column labels as often as they fit without touching
	const widest = (max(xs, textWidth) ?? 0) + 6;
	const every = Math.max(1, Math.ceil(widest / cellWidth));
	const peak = cells.reduce((a, b) => (b.value > a.value ? b : a), cells[0]);
	return {
		cells,
		columns: xs.map((name, i) => ({
			name,
			x: labelWidth + i * cellWidth + cellWidth / 2,
			shown: i % every === 0
		})),
		rows: ss.map((name, i) => ({ name: fitText(name, labelWidth - 8), y: top + i * cellHeight })),
		cellWidth,
		cellHeight,
		labelWidth,
		peak,
		top,
		height: top + ss.length * cellHeight + 18
	};
}

/** A column's name as a noun to count in English, such as "service" as "services"; empty when it is not one plain word */
export function pluralNoun(word: string): string {
	const w = word.trim().toLowerCase();
	if (!/^[a-z]+$/.test(w)) return '';
	// A name already plural, such as products, stays as it is
	if (w.endsWith('s')) return w;
	if (/(x|z|ch|sh)$/.test(w)) return `${w}es`;
	if (/[^aeiou]y$/.test(w)) return `${w.slice(0, -1)}ies`;
	return `${w}s`;
}

/** Units a column's name may end in, which the value's own formatting already shows */
const UNIT_SUFFIX = /[_ ](usd|gbp|eur|jpy|aud|cad|ms|secs?|seconds|kb|mb|gb|tb|bytes)$/i;

/** A column's name without a unit at its end, such as "usage_usd" as "usage" */
export function unitless(column: string): string {
	return column.replace(UNIT_SUFFIX, '');
}

/** A column's name as a chart's title says it: "usage_usd" reads "Usage", with the raw name when it reads as nothing */
export function columnLabel(column: string): string {
	const bare = unitless(column);
	return figureLabel(bare) || figureLabel(column) || column;
}
