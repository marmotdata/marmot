<script lang="ts">
	import { onMount } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { allowToolResults, getSensitiveData } from '#lib/models/api.ts';

	interface Props {
		/** Asks the question that stopped again, once the model may have what it needs. */
		onagain?: () => void;
		/** Says only why, for an answer that others have followed. */
		brief?: boolean;
	}

	// Says that the model which answers is not given what tools return, where someone switches them on or an answer has stopped for it, and lets whoever manages models allow it there. Nothing shows while the model may have it.
	let { onagain, brief = false }: Props = $props();

	const mayAllow = $derived(auth.hasPermission('models', 'manage'));
	/** Whether Marmot's configuration sets the rule, once it is known. */
	let fixed = $state<boolean>();
	let asking = $state(false);
	let busy = $state(false);
	let error = $state('');

	let why = $derived(
		assistant.location === 'external'
			? m.assistant_tools_held({ model: assistant.model })
			: assistant.location === 'private'
				? m.assistant_tools_held_private({ model: assistant.model })
				: m.assistant_tools_held_unplaced({ model: assistant.model })
	);

	onMount(async () => {
		if (brief) return;
		void assistant.refresh();
		if (!mayAllow) return;
		try {
			fixed = !!(await getSensitiveData('')).untraced_from_config;
		} catch {
			// Allowing says so if it can't be changed
			fixed = false;
		}
	});

	async function allow() {
		busy = true;
		error = '';
		try {
			await allowToolResults(m.models_sensitive_error());
			await assistant.refresh();
			asking = false;
		} catch (e) {
			error = e instanceof Error ? e.message : m.models_sensitive_error();
		} finally {
			busy = false;
		}
	}
</script>

{#if assistant.toolResultsHeld}
	<mm-callout tone="warning" compact>
		{why}
		{#if !brief && !mayAllow}
			{m.assistant_tools_ask()}
		{:else if !brief && fixed}
			{m.models_default_from_config({ setting: 'models.sensitive_data.untraced' })}
		{:else if !brief && fixed === false}
			<mm-button
				slot="actions"
				size="sm"
				variant="secondary"
				onclick={() => {
					error = '';
					asking = true;
				}}
			>
				{m.assistant_tools_allow_open()}
			</mm-button>
		{/if}
	</mm-callout>
{:else if onagain}
	<div>
		<mm-button size="sm" variant="secondary" disabled={!assistant.ready} onclick={onagain}>
			{m.assistant_tools_ask_again()}
		</mm-button>
	</div>
{/if}

<mm-confirm-dialog
	open={asking}
	heading={m.assistant_tools_allow_heading()}
	confirm-label={m.assistant_tools_allow()}
	tone="default"
	loading={busy}
	onmm-confirm={allow}
	onmm-close={(e: CustomEvent) => {
		// The panel around it closes on the same event
		e.stopPropagation();
		asking = false;
	}}
>
	<div class="mm-stack" style="--mm-gap: var(--space-3)">
		<mm-text block variant="dense">{m.assistant_tools_allow_intro()}</mm-text>
		<ul>
			<li>{m.assistant_tools_allow_results()}</li>
			<li>{m.assistant_tools_allow_queries()}</li>
			<li>{m.assistant_tools_allow_text()}</li>
		</ul>
		<mm-text block variant="dense">
			{m.assistant_tools_allow_agents()}
			{m.assistant_tools_allow_kept()}
		</mm-text>
		{#if error}<mm-callout tone="danger" compact>{error}</mm-callout>{/if}
	</div>
</mm-confirm-dialog>

<style>
	ul {
		margin: 0;
		padding-inline-start: var(--space-5);
		list-style: disc;
	}
</style>
