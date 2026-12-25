<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { figureText } from '#lib/agents/figures.ts';
	import { cellText } from '#lib/agents/template.ts';
	import type { ResultFigure } from '#lib/agents/api.ts';

	// One number in a result. The server read the value out of a query's result itself, so the chip can say exactly which cell it came from and link to that query's audit entry.
	let { figure }: { figure: ResultFigure } = $props();

	let display = $derived(figureText(figure.display || cellText(figure.value), figure.column));
	let items = $derived([
		{ label: m.agents_figure_col_label(), value: figure.label || figure.id },
		{ label: m.agents_figure_col_query(), value: figure.query },
		{ label: m.agents_figure_col_row(), value: formatNumber(figure.row) },
		{ label: m.agents_figure_col_column(), value: figure.column }
	]);
	let description = $derived(
		m.agents_figure_origin({ query: figure.query, row: figure.row, column: figure.column })
	);
</script>

<mm-tooltip variant="data" {items}>
	{#if figure.query_id}<a
			class="figure"
			href="{resolve('/query-audit')}?id={encodeURIComponent(figure.query_id)}"
		>
			{display}<span class="mm-visually-hidden">({description})</span>
		</a>{:else}<span class="figure">
			{display}<span class="mm-visually-hidden">({description})</span>
		</span>{/if}
</mm-tooltip>

<style>
	.figure {
		display: inline-block;
		padding: 0 var(--space-1);
		border-radius: var(--radius-sm);
		background: var(--mm-sunken);
		box-shadow: inset 0 -1px 0 var(--mm-rule);
		color: inherit;
		font-weight: 600;
		font-variant-numeric: tabular-nums;
		text-decoration: none;
	}
	a.figure:hover {
		text-decoration: underline;
		text-decoration-style: dotted;
	}
</style>
