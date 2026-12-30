<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import type { DraftErrors } from '#lib/agents/draft.ts';

	// Why an agent was not saved: the server's own words, the parts it refused that no field shows, or that the fields above say it.
	let {
		heading,
		error,
		refused,
		errors
	}: { heading: string; error: string; refused: string[]; errors: DraftErrors } = $props();
</script>

{#if error || refused.length}
	<mm-callout tone="danger" compact {heading}>
		{#if refused.length > 1}
			<ul class="list">
				{#each refused as line (line)}<li>{line}</li>{/each}
			</ul>
		{:else}
			{error || refused[0]}
		{/if}
	</mm-callout>
{:else if Object.keys(errors).length}
	<mm-callout tone="danger" compact>{m.agents_error_fix_fields()}</mm-callout>
{/if}

<style>
	.list {
		margin: 0;
		padding-inline-start: var(--space-5);
	}
</style>
