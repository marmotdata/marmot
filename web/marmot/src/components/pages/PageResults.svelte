<script lang="ts">
	import '@marmotdata/elements/kpi-tile.js';
	import type { Block } from '#lib/pages/figures.ts';
	import { resultNotes } from '#lib/pages/figures.ts';
	import { m } from '#lib/paraglide/messages.js';
	import PageResult from './PageResult.svelte';

	// What a page shows of its results: single values as tiles in one row, anything else as a chart or a table. named says to name each one's source, for a page that reads several.
	let { block, named }: { block: Exclude<Block, { kind: 'words' }>; named: boolean } = $props();

	/** Wide enough that the longest value does not run into the next one. */
	const width = $derived(
		block.kind === 'figures' && block.tiles.some((t) => t.value.length > 14) ? '420px' : '280px'
	);
</script>

{#if block.kind === 'figures'}
	<mm-kpi-row label={m.assistant_query_label()} style="--mm-kpi-min: {width}">
		{#each block.tiles as tile, i (i)}
			<mm-kpi-tile
				label={tile.label}
				value={tile.value}
				context={[tile.was, resultNotes(tile.part, named ? tile.part.result.source : '')]
					.filter(Boolean)
					.join(' · ')}
			></mm-kpi-tile>
		{/each}
	</mm-kpi-row>
{:else if block.kind === 'missing'}
	<mm-text variant="dense" tone="secondary" block>{block.text}</mm-text>
{:else}
	<PageResult part={block.part} source={named ? block.part.result.source : ''} />
{/if}
