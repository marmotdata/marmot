<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// What an Agents page shows in place of its content when there is nothing to show for a reason that is not an error: agents are switched off here, or the viewer may not do what the page is for.
	let {
		reason,
		why
	}: {
		reason: 'not-enabled' | 'no-access' | 'no-change';
		/** The server's own words for why not. */
		why?: string;
	} = $props();
</script>

{#if reason === 'not-enabled'}
	<mm-empty-state
		heading={m.agents_not_enabled_heading()}
		description={m.agents_not_enabled_description()}
		seed={3}
	></mm-empty-state>
{:else}
	<NoAccess
		thing={reason === 'no-change' ? m.agents_no_manage_thing() : m.agents_no_access_thing()}
		reason={why}
	/>
{/if}
