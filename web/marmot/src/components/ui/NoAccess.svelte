<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';

	// What a page, a Settings section or a panel shows in place of its contents when the viewer may not see them, so a feature is never hidden only because of who is looking
	let {
		thing,
		reason,
		compact = false,
		level
	}: {
		/** What the viewer cannot see, in lower case to sit mid-sentence, such as "tasks". */
		thing: string;
		/** Why, in the server's own words, in place of who to ask. */
		reason?: string;
		/** The smaller form for a panel or a tile rather than a whole page. */
		compact?: boolean;
		/** Outline level of the heading, 2 unless the page sets it otherwise. */
		level?: number;
	} = $props();

	// A page shows this under its own title, so the heading sits one level below it unless told otherwise
	let tag = $derived(`h${Math.min(Math.max(level ?? 2, 1), 6)}`);
</script>

{#if compact}
	<mm-empty-state
		heading={m.common_no_access_heading({ thing })}
		description={reason || m.common_no_access_body()}
		compact
		{level}
	></mm-empty-state>
{:else}
	<div class="no-access">
		<svelte:element this={tag} class="mm-heading-sm m-0">
			{m.common_no_access_heading({ thing })}
		</svelte:element>
		<p class="m-0 text-mm-text-2">{reason || m.common_no_access_body()}</p>
	</div>
{/if}

<style>
	.no-access {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		text-align: start;
	}
</style>
