<script lang="ts">
	import { onMount } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { allowToolResults, getSensitiveData } from '#lib/models/api.ts';

	// Says that the model which answers is not sent what tools return, where someone switches them on or an answer has just stopped for it, and lets whoever manages models allow it there. Nothing shows while the model may have it.
	let { stopped = false }: { stopped?: boolean } = $props();

	const mayAllow = auth.hasPermission('models', 'manage');
	/** Whether Marmot's configuration sets the rule, once it is known. */
	let fixed = $state<boolean>();
	let busy = $state(false);
	let allowed = $state(false);
	let error = $state('');

	onMount(async () => {
		void assistant.refresh();
		if (!mayAllow) return;
		try {
			fixed = !!(await getSensitiveData('')).untraced_from_config;
		} catch {
			// Without the rule there is nothing to change here, and Settings still has it
		}
	});

	async function allow() {
		busy = true;
		error = '';
		try {
			await allowToolResults(m.models_sensitive_error());
			allowed = true;
			await assistant.refresh();
		} catch (e) {
			error = e instanceof Error ? e.message : m.models_sensitive_error();
		} finally {
			busy = false;
		}
	}
</script>

{#snippet body()}
	<div class="mm-stack" style="--mm-gap: var(--space-2)">
		{#if !stopped}
			<span>{m.assistant_tools_held({ model: assistant.model })}</span>
		{/if}
		{#if fixed === false}
			<span>{m.assistant_tools_reach()}</span>
			<div>
				<mm-button size="sm" variant="secondary" loading={busy} disabled={busy} onclick={allow}>
					{m.assistant_tools_allow()}
				</mm-button>
			</div>
		{:else if fixed}
			<span>{m.models_default_from_config({ setting: 'models.sensitive_data.untraced' })}</span>
		{:else if !mayAllow && !stopped}
			<span>{m.assistant_tools_ask()}</span>
		{/if}
		{#if error}<span role="alert">{error}</span>{/if}
	</div>
{/snippet}

<div role="status" style={stopped ? 'padding-block-start: var(--space-2)' : undefined}>
	{#if allowed}
		{stopped ? m.assistant_tools_allowed_again() : m.assistant_tools_allowed()}
	{:else if assistant.toolResultsHeld}
		{#if stopped}
			{@render body()}
		{:else}
			<mm-callout tone="warning" compact>{@render body()}</mm-callout>
		{/if}
	{/if}
</div>
