<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// What an Agents page shows in place of its content when there is nothing to show for a reason that is not an error: the instance has Agents switched off, or the viewer lacks the permission the page needs.
	let { reason }: { reason: 'not-enabled' | 'no-access' | 'no-manage' } = $props();
</script>

{#if reason === 'not-enabled'}
	<mm-empty-state
		heading={m.agents_not_enabled_heading()}
		description={m.agents_not_enabled_description()}
		seed={3}
	></mm-empty-state>
{:else if reason === 'no-manage'}
	<NoAccess thing={m.agents_no_manage_thing()} />
{:else}
	<NoAccess thing={m.agents_no_access_thing()} />
{/if}
