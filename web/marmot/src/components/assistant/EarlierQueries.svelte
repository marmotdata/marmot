<script lang="ts">
	import '@marmotdata/elements/code-sample.js';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import type { QueryCard } from '#lib/assistant/api.ts';

	// The queries an answer does not rest on, such as one run again with a filter: one line under its cards, which opens to the statement of each.
	let { cards }: { cards: QueryCard[] } = $props();

	const openHref = (card: QueryCard) =>
		`${resolve('/query')}?${new URLSearchParams({ source: card.source, q: card.statement })}`;
</script>

<mm-disclosure
	summary={m.assistant_queries_earlier({
		count: cards.length,
		formatted: formatNumber(cards.length)
	})}
	flush
>
	<div class="queries">
		{#each cards as card, i (i)}
			<div class="query">
				<mm-text variant="caption" tone="secondary" block>
					{m.assistant_query_rows({
						count: card.row_count,
						formatted: formatNumber(card.row_count)
					})}
				</mm-text>
				<mm-code-sample language="sql" wrap code={card.statement}></mm-code-sample>
				<mm-button size="sm" variant="secondary" href={openHref(card)}>
					{m.assistant_query_open()}
				</mm-button>
			</div>
		{/each}
	</div>
</mm-disclosure>

<style>
	.queries {
		display: grid;
		gap: var(--space-4);
	}
	.query {
		display: grid;
		gap: var(--space-1);
		justify-items: start;
		min-inline-size: 0;
	}
	.query mm-code-sample {
		justify-self: stretch;
	}
</style>
