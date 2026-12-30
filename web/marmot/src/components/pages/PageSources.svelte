<script lang="ts">
	import '@marmotdata/elements/code-sample.js';
	import { resolve } from '$app/paths';
	import type { QueryCard } from '#lib/assistant/api.ts';
	import { m } from '#lib/paraglide/messages.js';

	// Where a page's figures come from, folded at its foot: each result's query, which opens in Query.
	let { cards }: { cards: QueryCard[] } = $props();
</script>

<mm-disclosure summary={m.pages_queries({ count: cards.length })} flush>
	<div class="list">
		{#each cards as card, i (i)}
			<div class="query">
				<div class="head">
					<mm-text variant="label">{card.source}</mm-text>
					<mm-button
						size="sm"
						variant="secondary"
						href={`${resolve('/query')}?${new URLSearchParams({ source: card.source, q: card.statement })}`}
					>
						{m.assistant_query_open()}
					</mm-button>
				</div>
				<mm-code-sample language="sql" wrap code={card.statement}></mm-code-sample>
			</div>
		{/each}
	</div>
</mm-disclosure>

<style>
	.list {
		display: grid;
		gap: var(--space-5);
	}
	.query {
		display: grid;
		gap: var(--space-2);
		min-inline-size: 0;
	}
	.head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-3);
	}
</style>
