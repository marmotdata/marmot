<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';

	// What a draft leaves to read before saving: the defaults it chose and what is worth checking. New agent and Edit agent both show it by their Save button.
	let { assumptions, dropped }: { assumptions: string[]; dropped: string[] } = $props();
</script>

{#if assumptions.length}
	<div class="assumed">
		<span class="assumed-term">{m.agents_part_assumed()}</span>
		<ul class="assumptions" role="list">
			{#each assumptions as assumption (assumption)}
				<li>{assumption}</li>
			{/each}
		</ul>
	</div>
{/if}

{#if dropped.length}
	<mm-callout tone="info" compact heading={m.agents_part_dropped()}>
		<ul class="plain">
			{#each dropped as note (note)}
				<li>{note}</li>
			{/each}
		</ul>
	</mm-callout>
{/if}

<style>
	/* Defaults the draft chose, quiet and on one line where they fit */
	.assumed {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-2);
		color: var(--mm-text-2);
		font: var(--text-caption);
	}
	.assumed-term {
		font: var(--text-label);
	}
	.assumptions {
		display: contents;
		list-style: none;
	}
	.assumptions li:not(:last-child)::after {
		content: ' ·';
	}
	.plain {
		display: grid;
		gap: var(--space-1);
		margin: 0;
		padding-inline-start: 0;
		list-style: none;
	}
</style>
