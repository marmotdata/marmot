<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { getLocale } from '#lib/paraglide/runtime.js';
	import type { Chart, QueryCard } from '#lib/assistant/api.ts';
	import { columnScale, formatCell } from '#lib/assistant/querycard.ts';
	import {
		BANDS,
		MULTIPLE_NAME_LINE,
		TICK,
		additive,
		barLayout,
		columnLabel,
		datesOnly,
		heatmapLayout,
		lineLayout,
		multiplesLayout,
		nearest,
		parseTime,
		pluralNoun,
		stackedLayout,
		textWidth,
		timeSpan
	} from '#lib/assistant/chart.ts';
	import { dateLocale } from '#lib/utils/dateLocale.ts';

	// A query card's chart, drawn from the rows the server chose it for: a title with the total where one adds up, then the chart in SVG with a tooltip on hover. The table stays one button away on the card.
	let {
		chart,
		card,
		before
	}: {
		chart: Chart;
		card: QueryCard;
		/** What to say beside the total of what it was, given how the chart writes a value and the total as written. */
		before?: (shown: (raw: string) => string, now: string) => string;
	} = $props();

	let width = $state(0);
	// Until the card has a width, lay out at the panel's usual one
	const w = $derived(width > 0 ? width : 400);
	const locale = $derived(getLocale());
	const dates = $derived(dateLocale());

	const values = $derived(chart.rows.map((r) => r[r.length - 1]));
	const scale = $derived(columnScale(values));
	const fmt = (raw: string) =>
		formatCell(raw, locale, { column: chart.y, format: card.format, unit: card.unit, scale });
	// An axis's ends may be shortened, as $12K is, where a value's own label never is
	const axisFmt = (raw: string) =>
		formatCell(raw, locale, {
			column: chart.y,
			format: card.format,
			unit: card.unit,
			scale,
			compact: true
		});

	const hasTime = $derived(chart.kind === 'line' || chart.kind === 'multiples');
	const allDates = $derived(hasTime && datesOnly(chart.rows.map((r) => r[0])));
	const years = $derived(
		hasTime ? new Set(chart.rows.map((r) => parseTime(r[0]).getUTCFullYear())).size : 1
	);
	function when(at: Date | string): string {
		const d = typeof at === 'string' ? parseTime(at) : at;
		return d.toLocaleString(dates, {
			day: 'numeric',
			month: 'short',
			year: years > 1 ? 'numeric' : undefined,
			hour: allDates ? undefined : '2-digit',
			minute: allDates ? undefined : '2-digit',
			timeZone: 'UTC'
		});
	}

	const yLabel = $derived(columnLabel(chart.y));
	const xLabel = $derived(columnLabel(chart.x).toLocaleLowerCase(locale));
	const span = $derived.by(() => {
		if (!hasTime) return '';
		const [from, to] = timeSpan(chart.rows);
		return m.assistant_chart_span({ from: when(from), to: when(to) });
	});
	const seriesLabel = $derived(columnLabel(chart.series ?? '').toLocaleLowerCase(locale));
	// Small multiples are split by their series and run over the span; a heatmap has two axes
	const title = $derived(
		chart.kind === 'multiples'
			? m.assistant_chart_title_span({ y: yLabel, x: seriesLabel, span })
			: chart.kind === 'heatmap'
				? m.assistant_chart_title_axes({ y: yLabel, x: xLabel, series: seriesLabel })
				: span
					? m.assistant_chart_title_span({ y: yLabel, x: xLabel, span })
					: m.assistant_chart_title({ y: yLabel, x: xLabel })
	);

	const otherLabel = $derived.by(() => {
		if (!chart.other) return '';
		// Where the query may have left out rows, these are not all the others there are
		if (chart.cut) return m.assistant_chart_others_shown({ count: chart.other.count });
		// Small multiples fold series, such as services; a ranking folds its categories
		const folded = chart.kind === 'multiples' ? (chart.series ?? '') : chart.x;
		const things = locale.startsWith('en') ? pluralNoun(columnLabel(folded)) : '';
		return things
			? m.assistant_chart_other({ count: chart.other.count, things })
			: m.assistant_chart_others({ count: chart.other.count });
	});

	const percent = (share: number) =>
		new Intl.NumberFormat(locale, { style: 'percent', maximumFractionDigits: 0 }).format(share);

	const bars = $derived(chart.kind === 'bar' ? barLayout(chart, w, fmt, otherLabel) : null);
	const plot = $derived(
		chart.kind === 'line' ? lineLayout(chart, w, fmt, undefined, axisFmt) : null
	);
	const multiples = $derived(
		chart.kind === 'multiples' ? multiplesLayout(chart, w, fmt, otherLabel) : null
	);
	const stacked = $derived(
		chart.kind === 'stacked'
			? stackedLayout(chart, w, (name, share) => `${name} ${percent(share)}`)
			: null
	);
	const heat = $derived(chart.kind === 'heatmap' ? heatmapLayout(chart, w) : null);

	// A total only where every row is there and the values add up, such as spend, not an average
	const total = $derived.by(() => {
		if (chart.cut || !additive(chart.y, card.format)) return '';
		if (bars) return fmt(String(bars.total));
		if (stacked) return fmt(String(stacked.total));
		return '';
	});

	const was = $derived(total ? (before?.(fmt, total) ?? '') : '');

	// What a screen reader hears in place of the picture
	const summary = $derived.by(() => {
		const y = yLabel;
		const x = xLabel;
		if (bars)
			return m.assistant_chart_bar_label({
				y,
				x,
				items: bars.bars.map((b) => `${b.other ? otherLabel : b.name} ${b.text}`).join(', ')
			});
		if (stacked)
			return m.assistant_chart_stacked_label({
				y,
				x,
				items: stacked.segments.map((s) => s.label).join(', ')
			});
		if (plot) {
			const hi = plot.points.find((p) => p.raw === plot.yMax.raw)!;
			const lo = plot.points.find((p) => p.raw === plot.yMin.raw)!;
			return m.assistant_chart_line_label({
				y,
				x,
				span,
				max: fmt(plot.yMax.raw),
				maxAt: when(hi.at),
				min: fmt(plot.yMin.raw),
				minAt: when(lo.at),
				last: plot.lastText
			});
		}
		if (multiples)
			return m.assistant_chart_multiples_label({
				y,
				x,
				series: seriesLabel,
				items: multiples.panels
					.map((p) => m.assistant_chart_ending({ name: p.name, value: p.lastText }))
					.join(', ')
			});
		if (heat) {
			const lo = heat.cells.reduce((a, b) => (b.value < a.value ? b : a), heat.cells[0]);
			return m.assistant_chart_heatmap_label({
				y,
				x,
				series: seriesLabel,
				min: fmt(lo.raw),
				max: fmt(heat.peak.raw),
				where: `${heat.peak.row}, ${heat.peak.column}`
			});
		}
		return title;
	});

	// The tooltip: square and ink-filled, with mono key/value pairs, shown at once
	let tip = $state<{ x: number; y: number; pairs: [string, string][] } | null>(null);
	let hoverPoint = $state<{ x: number; y: number } | null>(null);
	function hide() {
		tip = null;
		hoverPoint = null;
	}
	function svgX(event: PointerEvent): number {
		const box = (event.currentTarget as SVGElement).closest('svg')!.getBoundingClientRect();
		return event.clientX - box.left;
	}
	function onLineMove(event: PointerEvent) {
		if (!plot) return;
		const p = plot.points[nearest(plot.points, svgX(event))];
		hoverPoint = { x: p.x, y: p.y };
		tip = {
			x: p.x,
			y: p.y,
			pairs: [
				[chart.x, when(p.at)],
				[chart.y, fmt(p.raw)]
			]
		};
	}
	function show(x: number, y: number, pairs: [string, string][]) {
		tip = { x, y, pairs };
	}

	const bandFill = (b: number) =>
		b === BANDS - 1
			? 'var(--mm-contour-index)'
			: `color-mix(in srgb, var(--mm-contour) ${[14, 32, 52, 74][b]}%, var(--mm-surface))`;
	const stackFill = [
		'var(--mm-primary)',
		'var(--mm-text-3)',
		'color-mix(in srgb, var(--mm-text-3) 55%, var(--mm-surface))',
		'var(--mm-rule)',
		'color-mix(in srgb, var(--mm-rule) 50%, var(--mm-surface))'
	];
</script>

<div class="chart">
	<div class="title">
		<span class="name">{title}</span>
		{#if total}
			<span class="figures">
				<span class="total">{total}</span>
				{#if was}<span class="was">{was}</span>{/if}
			</span>
		{/if}
	</div>
	<div class="plot" bind:clientWidth={width}>
		{#if bars}
			<svg width={w} height={bars.height} role="img" aria-label={summary}>
				{#each bars.bars as bar, i (i)}
					<g
						transform="translate(0 {bar.y})"
						role="presentation"
						onpointerenter={() =>
							show(bars.x0 + bar.width, bar.y + bar.barY, [
								[chart.x, bar.other ? otherLabel : bar.name],
								[chart.y, bar.text]
							])}
						onpointerleave={hide}
					>
						<rect class="hit" x="0" y="-4" width={w} height={bar.barY + bars.barHeight + 8} />
						<text class="label" x="0" y={bar.labelY} dominant-baseline="central">{bar.label}</text>
						<rect
							class:primary={bar.primary}
							class:other={bar.other}
							class="bar"
							x={bars.x0}
							y={bar.barY}
							width={bar.width}
							height={bars.barHeight}
						/>
						<text
							class="value"
							x={bars.x0 + bar.width + 6}
							y={bar.barY + bars.barHeight / 2}
							dominant-baseline="central"
						>
							{bar.text}
						</text>
					</g>
				{/each}
			</svg>
		{:else if plot}
			{@const p = plot}
			<svg
				width={w}
				height={p.height}
				role="img"
				aria-label={summary}
				onpointermove={onLineMove}
				onpointerleave={hide}
			>
				{#each p.grid as gy (gy)}
					<line class="grid" x1={p.left} x2={p.right} y1={gy} y2={gy} />
				{/each}
				<path class="area" d={p.area} />
				<path class="line primary" d={p.line} />
				<!-- Range frame: the y axis from the lowest value to the highest, the x axis from the first time to the last -->
				<line class="axis" x1={p.left - 6} x2={p.left - 6} y1={p.yMin.y} y2={p.yMax.y} />
				{#each [p.yMin, p.yMax] as end, i (i)}
					<line class="axis" x1={p.left - 6 - TICK} x2={p.left - 6} y1={end.y} y2={end.y} />
					<text
						class="value"
						x={p.left - 6 - TICK - 3}
						y={end.y}
						text-anchor="end"
						dominant-baseline="central"
					>
						{end.text}
					</text>
				{/each}
				<line class="axis" x1={p.points[0].x} x2={p.last.x} y1={p.axisY} y2={p.axisY} />
				{#each [p.points[0], p.last] as end, i (i)}
					<line class="axis" x1={end.x} x2={end.x} y1={p.axisY} y2={p.axisY + TICK} />
					<text
						class="value"
						x={end.x}
						y={p.axisY + TICK + 11}
						text-anchor={i === 0 ? 'start' : 'end'}
					>
						{when(end.at)}
					</text>
				{/each}
				{#each p.annotations as a (a.kind)}
					<line class="leader" x1={a.x} x2={a.x} y1={a.y} y2={a.captionY} />
					<circle class="terminal" cx={a.x} cy={a.y} r="2" />
					<text
						class="caption"
						x={a.captionX}
						y={a.kind === 'peak' ? a.captionY - 3 : a.captionY + 9}
						text-anchor={a.anchor}
					>
						{fmt(a.point.raw)} · {when(a.point.at)}
					</text>
				{/each}
				<circle class="last" cx={p.last.x} cy={p.last.y} r="3" />
				<text class="value strong" x={p.last.x + 6} y={p.last.y} dominant-baseline="central">
					{p.lastText}
				</text>
				{#if hoverPoint}
					<circle class="hover" cx={hoverPoint.x} cy={hoverPoint.y} r="3" />
				{/if}
			</svg>
		{:else if multiples}
			{@const mp = multiples}
			<svg width={w} height={mp.height} role="img" aria-label={summary}>
				{#each mp.panels as panel (panel.name)}
					<g
						transform="translate({panel.left} {panel.top})"
						role="presentation"
						onpointerenter={() =>
							show(panel.left + panel.last.x, panel.top + panel.last.y, [
								[chart.series ?? '', panel.name],
								[chart.x, when(panel.last.at)],
								[chart.y, panel.lastText]
							])}
						onpointerleave={hide}
					>
						<rect class="hit" x="0" y="0" width={panel.width} height={mp.panelHeight} />
						<!-- A rule just under the line -->
						<line class="grid" x1={mp.x0} x2={mp.x1} y1={panel.floorY} y2={panel.floorY} />
						<text class="caption name" class:strong={panel.primary} x="0" y={panel.nameY}>
							{#each panel.lines as text, i (i)}
								<tspan x="0" dy={i === 0 ? 0 : MULTIPLE_NAME_LINE}>{text}</tspan>
							{/each}
						</text>
						<path class="line" class:primary={panel.primary} d={panel.line} />
						<circle
							class="last"
							class:grey={!panel.primary}
							cx={panel.last.x}
							cy={panel.last.y}
							r="3"
						/>
						<text
							class="value"
							class:strong={panel.primary}
							x={panel.last.x + 6}
							y={panel.last.y}
							dominant-baseline="central"
						>
							{panel.lastText}
						</text>
					</g>
				{/each}
				<!-- The shared dates once, under the grid, at the ends of each column's lines -->
				{#each mp.columns as left (left)}
					<g transform="translate({left} 0)">
						<line class="axis" x1={mp.x0} x2={mp.x1} y1={mp.axisY} y2={mp.axisY} />
						{#each [mp.x0, mp.x1] as x, i (i)}
							<line class="axis" x1={x} x2={x} y1={mp.axisY} y2={mp.axisY + TICK} />
						{/each}
						<text class="value" x={mp.x0} y={mp.axisY + TICK + 11}>{when(mp.first)}</text>
						{#if textWidth(when(mp.first)) + textWidth(when(mp.end)) + 16 < mp.x1 - mp.x0}
							<text class="value" x={mp.x1} y={mp.axisY + TICK + 11} text-anchor="end">
								{when(mp.end)}
							</text>
						{/if}
					</g>
				{/each}
			</svg>
		{:else if stacked}
			{@const st = stacked}
			<svg width={w} height={st.barHeight + 8 + st.labelRows * 16} role="img" aria-label={summary}>
				{#each st.segments as seg, i (i)}
					<rect
						x={seg.x}
						y="0"
						width={seg.width}
						height={st.barHeight}
						fill={stackFill[seg.tone] ?? stackFill[stackFill.length - 1]}
						role="presentation"
						onpointerenter={() =>
							show(seg.x + seg.width / 2, 0, [
								[chart.x, chart.rows[i][0]],
								[chart.y, fmt(seg.raw)]
							])}
						onpointerleave={hide}
					/>
					<line
						class="leader"
						x1={seg.leaderX}
						x2={seg.leaderX}
						y1={st.barHeight + 2}
						y2={st.barHeight + 14 + seg.labelRow * 16}
					/>
					<circle class="terminal" cx={seg.leaderX} cy={st.barHeight + 2} r="1.5" />
					<text
						class="value halo"
						class:strong={seg.tone === 0}
						x={seg.labelX}
						y={st.barHeight + 14 + seg.labelRow * 16}
					>
						{seg.label}
					</text>
				{/each}
			</svg>
		{:else if heat}
			{@const hm = heat}
			{@const peakX = hm.peak.x + hm.cellWidth / 2}
			<svg width={w} height={hm.height} role="img" aria-label={summary}>
				{#each hm.rows as row (row.y)}
					<text class="value" x="0" y={row.y + hm.cellHeight / 2} dominant-baseline="central">
						{row.name}
					</text>
				{/each}
				{#each hm.cells as cell, i (i)}
					<rect
						x={cell.x + 0.5}
						y={cell.y + 0.5}
						width={Math.max(hm.cellWidth - 1, 1)}
						height={hm.cellHeight - 1}
						fill={bandFill(cell.band)}
						role="presentation"
						onpointerenter={() =>
							show(cell.x + hm.cellWidth / 2, cell.y, [
								[chart.series ?? '', cell.row],
								[chart.x, cell.column],
								[chart.y, fmt(cell.raw)]
							])}
						onpointerleave={hide}
					/>
				{/each}
				{#each hm.columns as col (col.x)}
					{#if col.shown}
						<text
							class="value"
							x={col.x}
							y={hm.top + hm.rows.length * hm.cellHeight + 12}
							text-anchor="middle"
						>
							{col.name}
						</text>
					{/if}
				{/each}
				<line
					class="leader"
					x1={peakX}
					x2={peakX}
					y1={hm.peak.y + hm.cellHeight / 2}
					y2={hm.top - 8}
				/>
				<circle class="terminal" cx={peakX} cy={hm.peak.y + hm.cellHeight / 2} r="2" />
				<text
					class="caption"
					x={peakX}
					y={hm.top - 10}
					text-anchor={peakX < w / 3 ? 'start' : peakX > (2 * w) / 3 ? 'end' : 'middle'}
				>
					{hm.peak.row}, {hm.peak.column} · {fmt(hm.peak.raw)}
				</text>
			</svg>
		{/if}
		{#if tip}
			<div
				class="tip"
				style:left="{Math.min(Math.max(tip.x, 0), w)}px"
				style:top="{tip.y}px"
				class:flip={tip.x > w / 2}
				aria-hidden="true"
			>
				{#each tip.pairs as [key, value], i (i)}
					<span class="key">{key}</span><span>{value}</span>
				{/each}
			</div>
		{/if}
	</div>
</div>

<style>
	.chart {
		display: grid;
		/* A long title is cut short rather than widening the chart past its card */
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-2);
		min-inline-size: 0;
	}
	.title {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: var(--space-3);
		font: var(--text-label);
		color: var(--mm-text);
	}
	.name {
		min-inline-size: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.total {
		font-family: var(--font-mono);
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	/* On a phone the title keeps its line and the figures take the next */
	.title:has(.was) {
		flex-wrap: wrap;
	}
	.figures {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		justify-content: end;
		column-gap: var(--space-2);
		flex: none;
	}
	.was {
		font: var(--text-caption);
		font-variant-numeric: tabular-nums;
		color: var(--mm-text-2);
		white-space: nowrap;
	}
	.plot {
		position: relative;
		min-inline-size: 0;
	}
	svg {
		display: block;
		overflow: visible;
		font-family: var(--font-mono);
		/* design-check-allow raw-length: the approved chart design sets a chart's labels in 11px mono, which no type token holds */
		font-size: 11px;
		/* Keeps a character at the width the layout counts with (MONO_CHAR); without it a plain screen rounds each one up and long labels leave the card */
		text-rendering: geometricPrecision;
		font-variant-numeric: tabular-nums;
	}
	text {
		fill: var(--mm-text-2);
	}
	.label {
		fill: var(--mm-text);
	}
	/* A label keeps clear of any line that passes behind it */
	.halo {
		paint-order: stroke;
		stroke: var(--mm-surface);
		stroke-width: 3;
		stroke-linejoin: round;
	}
	.value.strong {
		fill: var(--mm-text);
	}
	.caption {
		fill: var(--mm-text-2);
	}
	.caption.strong {
		fill: var(--mm-text);
	}
	.hit {
		fill: transparent;
	}
	/* Bars have square tops; the one that matters is the only colour */
	.bar {
		fill: var(--mm-text-3);
	}
	.bar.primary {
		fill: var(--mm-primary);
	}
	.bar.other {
		fill: var(--mm-rule);
	}
	.line {
		fill: none;
		stroke: var(--mm-text-3);
		stroke-width: 1.5;
		stroke-linejoin: round;
		stroke-linecap: round;
	}
	.line.primary {
		stroke: var(--mm-primary);
	}
	/* A flat tint, never a gradient */
	.area {
		fill: var(--mm-primary);
		fill-opacity: 0.1;
	}
	.grid {
		stroke: var(--mm-rule);
		stroke-width: 1;
		stroke-dasharray: 1 3;
	}
	.axis {
		stroke: var(--mm-text-3);
		stroke-width: 1;
	}
	.leader {
		stroke: var(--mm-text-3);
		stroke-width: 1;
	}
	.terminal {
		fill: var(--mm-text-2);
	}
	.last {
		fill: var(--mm-primary);
	}
	.last.grey {
		fill: var(--mm-text-3);
	}
	.hover {
		fill: var(--mm-surface);
		stroke: var(--mm-text);
		stroke-width: 1.5;
	}
	.tip {
		position: absolute;
		z-index: 1;
		transform: translate(8px, -100%);
		display: grid;
		grid-template-columns: auto auto;
		column-gap: var(--space-2);
		padding: var(--space-1) var(--space-2);
		background: var(--mm-text);
		color: var(--mm-paper);
		border-radius: 0;
		font-family: var(--font-mono);
		/* design-check-allow raw-length: the approved chart design sets a chart's labels in 11px mono, which no type token holds */
		font-size: 11px;
		line-height: 1.5;
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
		pointer-events: none;
	}
	.tip.flip {
		transform: translate(calc(-100% - 8px), -100%);
	}
	.key {
		opacity: 0.7;
	}
</style>
