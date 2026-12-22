<script lang="ts">
	import { assistant } from '#lib/assistant/state.svelte.ts';

	// Opens Marmot's own panel beside the page. It already knows which page is open, so an agent or a result needs no chat of its own.
	let { label }: { label: string } = $props();
</script>

{#if assistant.offered}
	<mm-button variant="ghost" icon="forum" onclick={() => assistant.show()}>
		{label}
	</mm-button>
{/if}
