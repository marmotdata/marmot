<script lang="ts">
	import QueryChart from '#components/assistant/QueryChart.svelte';
	import type { QueryCard } from '#lib/assistant/api.ts';
	import { cardTable } from '#lib/assistant/cardTable.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import type { PagePart } from '#lib/pages/api.ts';
	import { resultNotes, wasText } from '#lib/pages/figures.ts';

	// A result on a page: its chart with the table one button away, or the table, and under it how much it holds and what it covers.
	let { part, source }: { part: PagePart & { result: QueryCard }; source: string } = $props();
	const card = $derived(part.result);

	// Past this many rows a table scrolls in itself, so what comes after it stays near
	const LONG = 12;

	let open = $state(false);
	const tableId = $props.id();
	const table = $derived(cardTable(card, part.units));
	const shown = $derived(!card.chart || open);
	const count = $derived.by(() => {
		const rows = m.assistant_query_rows({
			count: card.row_count,
			formatted: formatNumber(card.row_count)
		});
		return card.truncated ? m.pages_rows_cut({ rows }) : shown && card.rows.length > 1 ? rows : '';
	});
	const notes = $derived(resultNotes(part, source, count));
</script>

<section class="result" aria-label={m.assistant_query_label()}>
	{#if card.chart}
		<QueryChart chart={card.chart} {card} before={(shown, now) => wasText(part.was, shown, now)} />
	{/if}
	{#if shown}
		{#if card.rows.length}
			<mm-data-table
				id={tableId}
				label={m.assistant_query_label()}
				columns={table.columns}
				rows={table.rows}
				row-key="id"
				density="compact"
				height={card.rows.length > LONG ? 'scroll' : 'auto'}
			></mm-data-table>
		{:else}
			<mm-text tone="secondary" block>{m.pages_no_rows()}</mm-text>
		{/if}
	{/if}
	<div class="under">
		<mm-text variant="caption" tone="secondary" block>{notes}</mm-text>
		{#if card.chart}
			<mm-button
				size="sm"
				variant="ghost"
				expanded={open ? 'true' : 'false'}
				controls={tableId}
				onclick={() => (open = !open)}
			>
				{open ? m.assistant_chart_hide_table() : m.assistant_chart_show_table()}
			</mm-button>
		{/if}
	</div>
</section>

<style>
	.result {
		display: grid;
		gap: var(--space-3);
		min-inline-size: 0;
		--mm-data-table-max-height: 480px;
	}
	.under {
		display: flex;
		align-items: start;
		justify-content: space-between;
		gap: var(--space-3);
	}
	.under mm-button {
		flex: none;
		margin-block-start: calc(var(--space-1) * -1);
		margin-inline-end: calc(var(--space-3) * -1);
	}
</style>
