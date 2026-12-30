<script lang="ts">
	import { onMount } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { ApiError } from '#lib/stores/toast.ts';
	import { listMyLinks } from '#lib/chat/api.ts';

	// Says that a change to how someone signs in unlinks their chat accounts, to those who have one or when that cannot be told.
	let linked = $state(false);

	onMount(async () => {
		try {
			linked = (await listMyLinks()).length > 0;
		} catch (err) {
			linked = !(err instanceof ApiError && err.status === 403);
		}
	});
</script>

{#if linked}
	<mm-callout tone="info" compact>{m.chat_unlinks_note()}</mm-callout>
{/if}
