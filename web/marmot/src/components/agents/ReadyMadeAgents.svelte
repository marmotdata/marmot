<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import type { Blueprint } from '#lib/agents/blueprints.ts';
	import { topStarters } from '#lib/agents/starters.ts';
	import ReadyMadeRows from './ReadyMadeRows.svelte';

	// The ready-made agents under the composer: the few that show best what an agent can do, each as a sentence that starts with its trigger. Choosing one opens the agent with every step filled; nothing runs until it is saved. Only agents this instance can run are offered.
	let {
		offers,
		onpick
	}: {
		offers: Blueprint[];
		onpick?: (blueprint: Blueprint) => void;
	} = $props();

	let top = $derived(topStarters(offers));
</script>

{#if offers.length}
	<section class="start" aria-labelledby="ready-made-heading">
		<h2 id="ready-made-heading" class="heading">{m.agents_ready_made_heading()}</h2>
		<ReadyMadeRows items={top} label={m.agents_ready_made_heading()} {onpick} />
	</section>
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
</style>
