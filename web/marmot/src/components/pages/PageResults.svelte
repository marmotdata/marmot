<script lang="ts">
	import '@marmotdata/elements/kpi-tile.js';
	import type { Block } from '#lib/pages/figures.ts';
	import { resultNotes } from '#lib/pages/figures.ts';
	import { m } from '#lib/paraglide/messages.js';
	import PageResult from './PageResult.svelte';

	// What a page shows of its results: single values as tiles in one row, anything else as a chart or a table. named says to name each one's source, for a page that reads several.
	let { block, named }: { block: Exclude<Block, { kind: 'words' }>; named: boolean } = $props();
</script>

{#if block.kind === 'figures'}
	<mm-kpi-row label={m.assistant_query_label()}>
		{#each block.tiles as tile, i (i)}
			<mm-kpi-tile
				label={tile.label}
				value={tile.value}
				context={resultNotes(tile.card, named ? tile.card.source : '')}
			></mm-kpi-tile>
		{/each}
	</mm-kpi-row>
{:else}
	<PageResult card={block.card} source={named ? block.card.source : ''} />
{/if}
