<script lang="ts">
	import '@marmotdata/elements/code-sample.js';
	import { html } from 'lit';
	import type { DataTableColumn } from '@marmotdata/elements/classes/data-table.js';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { getLocale } from '#lib/paraglide/runtime.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import type { QueryCard } from '#lib/assistant/api.ts';
	import {
		cardCellFormat,
		columnFormat,
		figureLabel,
		formatCell,
		readsAsFigure
	} from '#lib/assistant/querycard.ts';
	import { parseTime, unitless } from '#lib/assistant/chart.ts';
	import QueryChart from './QueryChart.svelte';
	import { dateLocale } from '#lib/utils/dateLocale.ts';

	// A query Marmot ran, shown as one quiet card under the reply: a single value as one figure with its label, anything else as the first rows in a grid that scrolls sideways, then the SQL folded away, Copy SQL and a way to carry on in Query.
	let { card }: { card: QueryCard } = $props();

	const openHref = $derived(
		`${resolve('/query')}?${new URLSearchParams({ source: card.source, q: card.statement })}`
	);

	// One row of one column is the answer itself, such as a count
	const single = $derived(
		card.row_count === 1 && card.columns.length === 1 && card.rows.length === 1
	);

	// Numbers read in the person's locale, as the model asked or as the column's name suggests; the value as the source gave it stays in the tooltip
	const raw = $derived((card.rows[0]?.[0] ?? '').trim());
	const figure = $derived(
		formatCell(raw, getLocale(), {
			column: card.columns[0],
			format: card.format ?? columnFormat([raw]),
			unit: card.unit,
			dateLocale: dateLocale()
		})
	);

	// Each column as the card shows it: the model's format for the value column the chart draws, money to the cent, noise judged beside its neighbours and a column of days as dates
	const formats = $derived(
		card.columns.map((_, c) =>
			cardCellFormat(
				card,
				c,
				card.rows.map((row) => row[c])
			)
		)
	);
	type Row = { id: number; cells: string[] };
	const tableRows = $derived<Row[]>(card.rows.map((cells, id) => ({ id, cells })));

	// A column of numbers lines up on its last digit
	const numeric = (c: number) => {
		const values = card.rows.map((row) => (row[c] ?? '').trim()).filter(Boolean);
		return values.length > 0 && values.every((v) => Number.isFinite(Number(v)));
	};
	const tableColumns = $derived(
		card.columns.map((header, c): DataTableColumn<Row> => ({
			key: `c${c}`,
			header,
			align: numeric(c) ? 'end' : undefined,
			// Narrower than the table's own 120px, so three columns fit the panel before it scrolls; a date such as 10 Mar 2026 needs a little more
			minWidth: formats[c].format === 'date' ? 116 : 96,
			value: (row) => row.cells[c] ?? '',
			render: (row) => {
				const value = row.cells[c] ?? '';
				const text = formatCell(value, getLocale(), { ...formats[c], dateLocale: dateLocale() });
				// The table clips what a column renders, so a long value ends in an ellipsis here and reads whole in its tooltip
				return html`<span
					style="min-inline-size:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap"
					title=${value}
					>${text}</span
				>`;
			}
		}))
	);

	// With a chart, the table is one button away
	let showTable = $state(false);
	const tableId = $props.id();
	const tableShown = $derived(!card.chart || showTable);

	// A period not over yet, such as today, is left off a line, and the caption says so
	const partial = $derived.by(() => {
		const p = card.chart?.partial;
		if (!p) return '';
		const dateOnly = /^\d{4}-\d{2}-\d{2}$/.test(p);
		return m.assistant_chart_partial({
			period: parseTime(p).toLocaleString(dateLocale(), {
				day: 'numeric',
				month: 'short',
				hour: dateOnly ? undefined : '2-digit',
				minute: dateOnly ? undefined : '2-digit',
				timeZone: 'UTC'
			})
		});
	});

	const countLine = $derived.by(() => {
		if (card.row_count === 1) return '';
		const total = m.assistant_query_rows({
			count: card.row_count,
			formatted: formatNumber(card.row_count)
		});
		if (tableShown && card.rows.length > 0 && card.rows.length < card.row_count)
			return m.assistant_query_showing({ total, shown: formatNumber(card.rows.length) });
		return total;
	});
</script>

{#if card.superseded}
	<!-- A query the answer does not rest on, such as one run again with a filter, folds to one line, and its chart is not drawn: the answer's own card is the one that reads -->
	<section class="card earlier" aria-label={m.assistant_query_label()}>
		<mm-disclosure
			summary={m.assistant_query_earlier({
				rows: m.assistant_query_rows({
					count: card.row_count,
					formatted: formatNumber(card.row_count)
				})
			})}
			flush
		>
			<mm-code-sample language="sql" wrap code={card.statement}></mm-code-sample>
			<div class="actions">
				<mm-button size="sm" variant="secondary" href={openHref}>
					{m.assistant_query_open()}
				</mm-button>
			</div>
		</mm-disclosure>
	</section>
{:else}
	<section class="card" aria-label={m.assistant_query_label()}>
		{#if single}
			<div class="single">
				<p
					class="figure"
					class:text={!readsAsFigure(figure)}
					title={figure === raw ? undefined : raw}
				>
					{figure}
				</p>
				<mm-text variant="caption" tone="secondary" block>
					{figureLabel(unitless(card.columns[0])) ||
						figureLabel(card.columns[0]) ||
						m.assistant_query_result()}
				</mm-text>
			</div>
		{:else}
			{#if card.chart}
				<QueryChart chart={card.chart} {card} />
			{/if}
			{#if card.columns.length > 0 && card.rows.length > 0 && tableShown}
				<mm-data-table
					id={tableId}
					label={m.assistant_query_label()}
					columns={tableColumns}
					rows={tableRows}
					row-key="id"
					density="compact"
					height="auto"
				></mm-data-table>
			{/if}
			{#if countLine || card.truncated || partial}
				<mm-text variant="caption" tone="secondary" block>
					{[countLine, partial, card.truncated ? m.assistant_query_truncated() : '']
						.filter(Boolean)
						.join('. ')}
				</mm-text>
			{/if}
		{/if}
		{#if card.basis}
			<mm-text variant="caption" tone="secondary" block>{card.basis}</mm-text>
		{/if}
		<!-- The disclosure spans the card so the SQL opens full width; the actions sit on its summary line -->
		<div class="foot">
			<mm-disclosure summary={m.assistant_query_sql()} flush>
				<mm-code-sample language="sql" wrap code={card.statement}></mm-code-sample>
			</mm-disclosure>
			<div class="actions">
				{#if card.chart && !single}
					<mm-button
						size="sm"
						variant="secondary"
						expanded={showTable ? 'true' : 'false'}
						controls={tableId}
						onclick={() => (showTable = !showTable)}
					>
						{showTable ? m.assistant_chart_hide_table() : m.assistant_chart_show_table()}
					</mm-button>
				{/if}
				<!-- A chart or a single figure keeps the row to Show table, SQL and Open in Query, as the design has it; the SQL has its own copy button -->
				{#if !card.chart && !single}
					<mm-copy-button
						size="sm"
						icon-only="false"
						value={card.statement}
						label={m.assistant_query_copy()}
					></mm-copy-button>
				{/if}
				<mm-button size="sm" variant="secondary" href={openHref}>
					{m.assistant_query_open()}
				</mm-button>
			</div>
		</div>
	</section>
{/if}

<style>
	.card {
		display: grid;
		gap: var(--space-2);
		padding: var(--space-3) var(--space-4);
		background: var(--mm-surface);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-md);
		min-inline-size: 0;
	}
	.earlier {
		padding-block: var(--space-1);
	}
	.earlier .actions {
		justify-content: end;
		padding-block-start: var(--space-1);
	}
	.single {
		display: grid;
		gap: var(--space-1);
	}
	/* A single figure is the answer, so it reads as a KPI */
	.figure {
		margin: 0;
		font-family: var(--font-display);
		/* design-check-allow raw-length: the approved design sets a single figure at 36px, between the KPI and title tokens */
		font-size: 36px;
		font-weight: 600;
		line-height: 1.1;
		letter-spacing: -0.01em;
		font-variant-numeric: tabular-nums;
		color: var(--mm-text);
		overflow-wrap: anywhere;
	}
	/* A sentence or a long name is read, not glanced at */
	.figure.text {
		font: var(--text-body);
		letter-spacing: normal;
	}
	.foot {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		border-block-start: 1px solid var(--mm-rule);
		padding-block-start: var(--space-1);
	}
	.foot mm-disclosure {
		grid-row: 1;
		grid-column: 1 / -1;
	}
	/* Only the words toggle the SQL, not the width under the actions */
	.foot mm-disclosure::part(button) {
		inline-size: fit-content;
	}
	.actions {
		grid-row: 1;
		grid-column: 2;
		align-self: start;
		display: flex;
		align-items: center;
		gap: var(--space-2);
		min-block-size: var(--mm-control);
	}
</style>
