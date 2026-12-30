/**
 * Checks how a query card's chart is laid out (src/lib/assistant/chart.ts): what is marked, where the labels go and
 * that everything stays inside the panel, at its usual width and at narrow ones. Part of `pnpm run lint`; Node runs
 * the TypeScript directly.
 *
 *   node scripts/test-charts.mjs
 */

import { readFileSync } from 'fs';
import {
	additive,
	axisOrder,
	band,
	BANDS,
	barLayout,
	columnLabel,
	fitText,
	heatmapLayout,
	lineLayout,
	MULTIPLE_NAME_LINE,
	multiplesLayout,
	nearest,
	pluralNoun,
	stackedLayout,
	textWidth,
	timeSpan,
	wrapName
} from '../src/lib/assistant/chart.ts';

let failed = 0;
let checks = 0;
function check(ok, message) {
	checks++;
	if (!ok) {
		console.error(message);
		failed++;
	}
}
const fmt = (raw) => Number(raw).toFixed(2);

const ranking = {
	kind: 'bar',
	x: 'service',
	y: 'usage_usd',
	rows: [
		['Amazon Elastic Compute Cloud', '929.4'],
		['Amazon Simple Storage Service', '120.5'],
		['AWS Lambda', '34.2'],
		['Amazon CloudWatch', '0.86']
	],
	other: { count: 4, value: '2.1' }
};
const daily = {
	kind: 'line',
	x: 'day',
	y: 'usage_usd',
	rows: Array.from({ length: 30 }, (_, i) => [
		new Date(Date.UTC(2026, 10, 11 + i)).toISOString().slice(0, 10),
		String(40 + ((i * 7) % 23) + (i === 12 ? 60 : 0))
	])
};

for (const width of [400, 320, 260]) {
	// A ranking: sorted as given, the largest in the primary colour, the folded bar last and lighter
	const bars = barLayout(ranking, width, fmt, '4 other services');
	check(bars.bars.length === 5, `${width}: ${bars.bars.length} bars`);
	check(
		bars.bars[0].primary && bars.bars.filter((b) => b.primary).length === 1,
		`${width}: the primary bar is not the largest alone`
	);
	check(bars.bars[4].other && !bars.bars[4].primary, `${width}: the folded bar is not last`);
	check(
		bars.bars.every((b, i) => i === 0 || b.width <= bars.bars[i - 1].width || b.other),
		`${width}: bars are not sorted`
	);
	check(
		bars.bars.every((b) => bars.x0 + b.width + 6 + textWidth(b.text) <= width + 0.5),
		`${width}: a value label runs out of the panel`
	);
	check(
		bars.bars.every((b) => textWidth(b.label) <= bars.labelWidth),
		`${width}: a category label overlaps its bar`
	);
	check(Math.abs(bars.total - 1087.06) < 1e-9, `${width}: total ${bars.total}`);
	// Names too long to sit beside their bars go above them, whole where the panel is wide enough, and never overlap a bar
	const long = barLayout(
		{
			...ranking,
			rows: [
				['Amazon Elastic Compute Cloud - Compute', '184.44'],
				['Amazon Relational Database Service', '82.81'],
				['AmazonCloudWatch', '4.7']
			],
			other: undefined
		},
		width,
		fmt
	);
	check(long.labelsAbove && long.x0 === 0, `${width}: long names stay beside their bars`);
	check(
		width < textWidth('Amazon Elastic Compute Cloud - Compute') ||
			long.bars.every((b) => b.label === b.name),
		`${width}: a name above its bar is cut`
	);
	check(
		long.bars.every(
			(b, i) =>
				b.labelY < b.barY &&
				(i === 0 || b.y >= long.bars[i - 1].y + long.bars[i - 1].barY + long.barHeight)
		),
		`${width}: a label above its bar overlaps a bar`
	);
	check(
		long.bars.every((b) => b.width + 6 + textWidth(b.text) <= width + 0.5),
		`${width}: a value runs out of the panel with labels above`
	);

	// A line: range frame from the lowest value to the highest, the peak and the low annotated, the last point labelled
	const line = lineLayout(daily, width, fmt);
	const values = daily.rows.map((r) => Number(r[1]));
	check(line.yMax.raw === String(Math.max(...values)), `${width}: y max ${line.yMax.raw}`);
	check(line.yMin.raw === String(Math.min(...values)), `${width}: y min ${line.yMin.raw}`);
	check(line.grid.length <= 3, `${width}: ${line.grid.length} gridlines`);
	check(
		line.grid.every((g) => g < line.yMin.y && g > line.yMax.y),
		`${width}: a gridline outside the range frame`
	);
	check(
		line.points.every((p) => p.x >= line.left - 0.5 && p.x <= line.right + 0.5),
		`${width}: a point outside the plot`
	);
	check(
		line.last.x + 6 + textWidth(line.lastText) <= width + 0.5,
		`${width}: the last value runs out of the panel`
	);
	check(
		line.annotations.map((a) => a.kind).join() === 'peak,low',
		`${width}: annotations ${line.annotations.map((a) => a.kind)}`
	);
	check(
		line.annotations.every((a) => a.point !== line.last),
		`${width}: the last point annotated twice`
	);
	check(!/[A-Z].*[A-Z]/.test(line.area.replace(/[ML]/g, '')), `${width}: the area is not a path`);
	check(line.axisY > line.bottom + 20 && line.axisY + 16 <= line.height, `${width}: x axis placed`);
	check(nearest(line.points, line.points[5].x + 1) === 5, `${width}: nearest point`);

	// Small multiples on one shared scale, two to a row where they fit
	const multiples = multiplesLayout(
		{
			kind: 'multiples',
			x: 'day',
			y: 'usage_usd',
			series: 'service',
			rows: ['EC2', 'S3', 'Lambda'].flatMap((s, k) =>
				Array.from({ length: 6 }, (_, i) => [`2026-12-0${i + 1}`, s, String((3 - k) * 10 + i)])
			)
		},
		width,
		fmt
	);
	check(
		multiples.panels.filter((p) => p.left > 0).length === (width >= 300 ? 1 : 0),
		`${width}: multiples laid out in the wrong number of columns`
	);
	check(multiples.panels[0].primary && !multiples.panels[1].primary, `${width}: marked series`);
	// Lines of the same shape at different levels draw the same, each on its own lowest value
	const ys = multiples.panels.map((p) => p.points.map((q) => q.y).join());
	check(new Set(ys).size === 1, `${width}: equal changes are drawn unequal`);
	check(
		multiples.panels.every((p) => p.left + p.last.x + 6 + textWidth(p.lastText) <= width + 0.5),
		`${width}: a multiple's last value runs out of the panel`
	);

	// Past eight series the server folds the smallest into one panel, last, whose rows name no series
	const folded = multiplesLayout(
		{
			kind: 'multiples',
			x: 'day',
			y: 'usage_usd',
			series: 'service',
			other: { count: 16, value: '12.5' },
			rows: ['EC2', 'S3', ''].flatMap((s, k) =>
				Array.from({ length: 6 }, (_, i) => [`2026-12-0${i + 1}`, s, String((3 - k) * 10 + i)])
			)
		},
		width,
		fmt,
		'16 other services'
	);
	check(
		folded.panels.length === 3 &&
			folded.panels[2].name === '16 other services' &&
			folded.panels[2].lines.join(' ') === '16 other services' &&
			!folded.panels[2].primary,
		`${width}: the folded panel is ${JSON.stringify(folded.panels.map((p) => p.name))}`
	);

	// Spend per service: long names, one series far above the rest, seven panels so the last row has one
	const services = [
		['Amazon Elastic Compute Cloud - Compute', 18],
		['Amazon Relational Database Service', 8],
		['Amazon Bedrock', 3],
		['EC2 - Other', 2.8],
		['Amazon Simple Storage Service', 1.1],
		['Amazon Virtual Private Cloud', 1.45],
		['AmazonCloudWatch', 0.46]
	];
	const spend = multiplesLayout(
		{
			kind: 'multiples',
			x: 'day',
			y: 'usage_usd',
			series: 'service',
			rows: services.flatMap(([name, base]) =>
				Array.from({ length: 14 }, (_, i) => [
					new Date(Date.UTC(2026, 10, 27 + i)).toISOString().slice(0, 10),
					name,
					String(base * (1 + ((i * 5) % 7) / 50))
				])
			)
		},
		width,
		(raw) => '$' + Number(raw).toFixed(2)
	);
	check(
		spend.panels.every((p) => p.top + spend.panelHeight <= spend.axisY - 8),
		`${width}: the dates under the grid are not clear of its last row`
	);
	check(
		spend.panels.every((p) => p.top + p.last.y + 6 <= spend.axisY - 8),
		`${width}: a last value runs into the dates`
	);
	check(spend.axisY + 18 <= spend.height, `${width}: the dates run out of the chart`);
	// One date row, at the ends of each column's lines
	check(
		spend.columns.length === (width >= 300 ? 2 : 1) &&
			spend.columns.every((left) => spend.panels.some((p) => p.left === left)),
		`${width}: the dates are not under each column: ${spend.columns}`
	);
	// A strict grid: every panel the same height, rows an even step apart
	const tops = [...new Set(spend.panels.map((p) => p.top))];
	check(
		tops.length === Math.ceil(spend.panels.length / (width >= 300 ? 2 : 1)),
		`${width}: panels in a row do not line up: ${tops}`
	);
	check(
		tops.every((t, i) => i === 0 || Math.abs(t - tops[i - 1] - (tops[1] - tops[0])) < 0.01),
		`${width}: rows are unevenly spaced: ${tops}`
	);
	// Each change on the one scale: the series that moves most fills its plot, a smaller one less
	const height = (p) =>
		Math.max(...p.points.map((q) => q.y)) - Math.min(...p.points.map((q) => q.y));
	check(
		Math.abs(height(spend.panels[0]) - (spend.plotBottom - spend.plotTop)) < 0.01 &&
			height(spend.panels[6]) < height(spend.panels[1]),
		`${width}: the multiples do not share a scale`
	);
	for (const p of spend.panels) {
		// The rule sits just under the line, and the line through the middle of its plot
		const lowest = Math.max(...p.points.map((q) => q.y));
		const highest = Math.min(...p.points.map((q) => q.y));
		check(
			p.floorY - lowest === 2,
			`${width}: ${p.name}'s rule is ${p.floorY - lowest}px under its line`
		);
		check(
			Math.abs((lowest + highest) / 2 - (spend.plotTop + spend.plotBottom) / 2) < 0.01,
			`${width}: ${p.name} is not in the middle of its plot`
		);
		// The name ends just over the plot, clear of the line and its last value, and stays in its panel
		const nameBottom = p.nameY + (p.lines.length - 1) * MULTIPLE_NAME_LINE + 3;
		check(
			p.nameY - 10 >= 0 &&
				nameBottom <= highest - 6 &&
				nameBottom <= p.last.y - 6 &&
				spend.plotTop - nameBottom <= 12,
			`${width}: ${p.name} is not just over its plot`
		);
		check(p.lines.length <= 2, `${width}: ${p.name} takes ${p.lines.length} lines`);
		check(
			p.lines.every((l) => textWidth(l) <= p.width + 0.5),
			`${width}: ${p.name} runs out of its panel`
		);
		check(
			p.lines.join(' ') === p.name || p.lines.at(-1).endsWith('…'),
			`${width}: ${p.name} is cut without an ellipsis: ${p.lines}`
		);
	}
	// At the panel's usual width, the longest name reads whole over two lines
	if (width >= 400)
		check(
			spend.panels[0].lines.join(' ') === services[0][0],
			`${width}: the longest name is cut: ${spend.panels[0].lines}`
		);

	// A 100% bar: shares add up, labels never overlap on a line, and stay inside the panel
	const stacked = stackedLayout(
		{
			kind: 'stacked',
			x: 'tier',
			y: 'share',
			rows: [
				['Standard storage', '0.55'],
				['Infrequent access', '0.25'],
				['Glacier', '0.12'],
				['Deep archive', '0.05'],
				['Other', '0.03']
			]
		},
		width,
		(name, share) => `${name} ${Math.round(share * 100)}%`
	);
	check(
		Math.abs(stacked.segments.reduce((s, x) => s + x.share, 0) - 1) < 1e-9,
		`${width}: shares do not add up`
	);
	const last = stacked.segments[stacked.segments.length - 1];
	check(last.x + last.width <= width + 0.5, `${width}: the bar runs out of the panel`);
	const span = (s) => [s.labelX, s.labelX + textWidth(s.label)];
	for (const a of stacked.segments) {
		for (const b of stacked.segments) {
			if (a === b) continue;
			const [from, to] = span(a);
			const [bFrom, bTo] = span(b);
			check(
				a.labelRow !== b.labelRow || bTo <= from || bFrom >= to,
				`${width}: labels ${a.label} and ${b.label} overlap`
			);
			check(
				b.labelRow <= a.labelRow || b.leaderX < from || b.leaderX > to,
				`${width}: the leader to ${b.label} crosses ${a.label}`
			);
		}
	}
	check(
		stacked.segments.every((s) => s.leaderX >= s.x && s.leaderX <= s.x + s.width),
		`${width}: a leader misses its part`
	);
	check(
		stacked.segments.every((s) => s.labelX + textWidth(s.label) <= width + 0.5),
		`${width}: a part's label runs out of the panel`
	);

	// A heatmap of hour by weekday, in reading order, with its labels thinned to fit
	const heat = heatmapLayout(
		{
			kind: 'heatmap',
			x: 'hour',
			y: 'queries',
			series: 'weekday',
			rows: ['Wed', 'Mon', 'Tue'].flatMap((d) =>
				Array.from({ length: 24 }, (_, h) => [String(23 - h), d, String(h * (d === 'Tue' ? 2 : 1))])
			)
		},
		width
	);
	check(heat.rows.map((r) => r.name).join() === 'Mon,Tue,Wed', `${width}: rows ${heat.rows}`);
	check(heat.columns[0].name === '0' && heat.columns[23].name === '23', `${width}: hours in order`);
	check(heat.peak.row === 'Tue' && heat.peak.band === BANDS - 1, `${width}: peak ${heat.peak.row}`);
	const shown = heat.columns.filter((c) => c.shown);
	check(
		shown.every((c, i) => i === 0 || c.x - shown[i - 1].x >= textWidth(c.name) + 4),
		`${width}: hour labels touch`
	);
	check(
		heat.cells.every((c) => c.x + heat.cellWidth <= width + 0.5),
		`${width}: a cell runs out of the panel`
	);
}

check(
	band(0, 0, 10) === 0 && band(10, 0, 10) === BANDS - 1 && band(5, 5, 5) === BANDS - 1,
	'bands'
);
check(axisOrder(['10', '9', '2']).join() === '2,9,10', 'whole numbers sort by size');
check(axisOrder(['sunday', 'Monday']).join() === 'Monday,sunday', 'weekdays sort from Monday');
check(axisOrder(['eu', 'us', 'ap']).join() === 'eu,us,ap', 'names keep their order');
check(pluralNoun('service') === 'services' && pluralNoun('category') === 'categories', 'plurals');
check(
	pluralNoun('products') === 'products' && pluralNoun('aws service') === '',
	'plurals as given'
);
check(columnLabel('usage_usd') === 'Usage' && columnLabel('count') === 'count', 'column labels');
check(
	fitText('Amazon Elastic Compute Cloud', 66) === 'Amazon El…',
	fitText('abcdefghijklmnop', 66)
);
check(
	wrapName('Amazon Elastic Compute Cloud - Compute', 160).join('|') ===
		'Amazon Elastic Compute|Cloud - Compute',
	'a long name breaks between words'
);
check(
	wrapName('Amazon Simple Storage Service and Glacier Deep Archive', 100).join('|') ===
		'Amazon Simple|Storage Servic…',
	'a name too long for two lines is cut on the second'
);
check(wrapName('S3', 100).join('|') === 'S3', 'a short name stays on one line');
check(
	timeSpan([
		['2026-03-03', 'a', '1'],
		['2026-03-07', 'a', '1'],
		['2026-03-01', 'b', '1'],
		['2026-03-05', 'b', '1']
	]).join() === '2026-03-01,2026-03-07',
	'the span of a chart is not that of all its series'
);
check(additive('usage_usd') && !additive('avg_latency_ms') && !additive('x', 'percent'), 'totals');

// The layout counts a label's width by its characters, which holds only where the browser does not round each one
const drawn = readFileSync(
	new URL('../src/components/assistant/QueryChart.svelte', import.meta.url),
	'utf8'
);
check(
	/\tsvg \{[^}]*text-rendering: geometricPrecision;/.test(drawn),
	'the browser may round the width of a label'
);

if (failed) process.exit(1);
console.log(`${checks} chart layout checks pass`);
