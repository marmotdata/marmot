<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { assistant } from '#lib/assistant/state.svelte.ts';

	// Why no question can be asked on Home, in one line under all that needs no model
	let { mayConnect }: { mayConnect: boolean } = $props();

	const noDefault = $derived(assistant.availability === 'no_default');
</script>

{#if noDefault || assistant.availability === 'no_model'}
	<div class="later">
		<p>{mayConnect ? m.home_ask_later() : m.home_ask_later_admin()}</p>
		{#if mayConnect}
			<mm-button size="sm" href={resolve('/settings/models')}>
				{noDefault ? m.assistant_no_default_action() : m.assistant_no_model_action()}
			</mm-button>
		{/if}
	</div>
{/if}

<style>
	.later {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: center;
		gap: var(--space-2) var(--space-3);
	}
	p {
		margin: 0;
		font: var(--text-caption);
		color: var(--mm-text-2);
		text-align: center;
	}
</style>
