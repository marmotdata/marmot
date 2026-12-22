<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// What stands in for the box when Marmot can't be asked: no model is connected yet, none is chosen, the person may not use it, or it did not answer. Someone who can manage models gets the way there, and anyone else is told who can.
	const canConnect = $derived(holdsAtRoot($myAccess, 'models:manage'));
</script>

{#if assistant.availability === 'no_model'}
	<mm-empty-state
		compact
		heading={m.assistant_no_model_heading()}
		description={canConnect ? m.assistant_no_model_body() : m.assistant_no_model_ask_admin()}
	>
		{#if canConnect}
			<mm-button slot="action" variant="secondary" href={resolve('/settings/models')}>
				{m.assistant_no_model_action()}
			</mm-button>
		{/if}
	</mm-empty-state>
{:else if assistant.availability === 'no_default'}
	<mm-empty-state
		compact
		heading={m.assistant_no_default_heading()}
		description={canConnect ? m.assistant_no_default_body() : m.assistant_no_default_ask_admin()}
	>
		{#if canConnect}
			<mm-button slot="action" variant="secondary" href={resolve('/settings/models')}>
				{m.assistant_no_default_action()}
			</mm-button>
		{/if}
	</mm-empty-state>
{:else if assistant.availability === 'no_access'}
	<NoAccess compact thing={m.assistant_open()} />
{:else if assistant.availability === 'failed'}
	<mm-empty-state
		compact
		heading={m.assistant_unreachable_heading()}
		description={m.assistant_unreachable_body()}
	>
		<mm-button slot="action" variant="secondary" icon="refresh" onclick={() => assistant.refresh()}>
			{m.common_retry()}
		</mm-button>
	</mm-empty-state>
{/if}
