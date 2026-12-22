<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import type { Blueprint } from '#lib/agents/blueprints.ts';
	import { TOP_COUNT, topStarters } from '#lib/agents/starters.ts';
	import ReadyMadeBlade from './ReadyMadeBlade.svelte';
	import ReadyMadeRows from './ReadyMadeRows.svelte';

	// The ready-made agents under the composer: the few that show best what an agent can do, each as a sentence that starts with its trigger, and a way to browse the rest. Choosing one opens the agent with every step filled; nothing runs until it is saved. Only agents this instance can run are offered.
	let {
		offers,
		count = TOP_COUNT,
		href,
		onpick
	}: {
		offers: Blueprint[];
		/** How many to show before Browse. */
		count?: number;
		href?: (blueprint: Blueprint) => string;
		onpick?: (blueprint: Blueprint) => void;
	} = $props();

	let top = $derived(topStarters(offers, count));
	let browsing = $state(false);
</script>

{#if offers.length}
	<section class="start" aria-labelledby="ready-made-heading">
		<h2 id="ready-made-heading" class="heading">{m.agents_ready_made_heading()}</h2>
		<ReadyMadeRows
			items={top}
			line="sentence"
			label={m.agents_ready_made_heading()}
			{href}
			{onpick}
		/>
		{#if offers.length > count}
			<div class="more">
				<mm-button
					variant="text"
					size="sm"
					expanded={browsing ? 'true' : 'false'}
					onclick={() => (browsing = !browsing)}
				>
					{m.agents_ready_made_browse()}
				</mm-button>
			</div>
		{/if}
	</section>
	{#if browsing}
		<ReadyMadeBlade items={offers} {href} {onpick} onClose={() => (browsing = false)} />
	{/if}
{/if}

<style>
	.start {
		display: grid;
		gap: var(--space-2);
	}
	.heading {
		margin: 0;
		color: var(--mm-text);
		font: var(--text-heading-sm);
	}
	.more {
		padding-inline-start: var(--space-3);
	}
</style>
