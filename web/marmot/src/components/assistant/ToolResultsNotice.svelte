<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import type { HeldModel } from '#lib/assistant/api.ts';
	import { allowToolResults } from '#lib/models/api.ts';

	interface Props {
		/** Asks the question that stopped again, once the model may have what it needs. */
		onagain?: () => void;
		/** Says only why, for an answer that others have followed. */
		brief?: boolean;
		/** Stands where a source's tools are switched on, which agents use too. */
		source?: boolean;
		/** The model an agent runs on, in place of the one that answers in chat. */
		agent?: HeldModel;
		/** What the keyboard goes on from once it is allowed and this has gone. */
		returnTo?: HTMLElement;
	}

	// Says that a model is not given what tools return, where someone switches them on, makes an agent that needs them or an answer has stopped for it, and lets whoever manages models allow it there. Nothing shows while the model may have it.
	let { onagain, brief = false, source = false, agent, returnTo }: Props = $props();

	const mayAllow = $derived(auth.hasPermission('models', 'manage'));
	let asking = $state(false);
	let busy = $state(false);
	let error = $state('');
	let again = $state<HTMLElement>();

	const chat = $derived<HeldModel | undefined>(
		assistant.toolResultsHeld
			? {
					name: assistant.modelName,
					location: assistant.location,
					withheld: assistant.withheld
				}
			: undefined
	);
	const held = $derived(agent ?? chat ?? (source ? assistant.agentsHeld : undefined));
	const byAgents = $derived(!agent && !chat);

	function sentence({ name: model, location, withheld }: HeldModel): string {
		if (withheld)
			return byAgents
				? m.assistant_tools_held_agents_withheld({ model })
				: m.assistant_tools_held_withheld({ model });
		switch (location) {
			case 'external':
				return byAgents
					? m.assistant_tools_held_agents({ model })
					: m.assistant_tools_held({ model });
			case 'private':
				return byAgents
					? m.assistant_tools_held_agents_private({ model })
					: m.assistant_tools_held_private({ model });
			default:
				return byAgents
					? m.assistant_tools_held_agents_unplaced({ model })
					: m.assistant_tools_held_unplaced({ model });
		}
	}

	onMount(() => {
		if (!brief) void assistant.refresh();
	});

	async function allow() {
		busy = true;
		error = '';
		try {
			await allowToolResults(m.models_sensitive_error());
			await assistant.refresh();
			asking = false;
			await tick();
			// The dialog gives the focus back to a button that has gone
			requestAnimationFrame(() => (again ?? returnTo)?.focus());
		} catch (e) {
			error = e instanceof Error ? e.message : m.models_sensitive_error();
		} finally {
			busy = false;
		}
	}
</script>

{#if held}
	<mm-callout tone="warning" compact>
		{sentence(held)}
		{#if brief}
			<!-- What can be done about it is said with the last answer -->
		{:else if held.withheld}
			<!-- Allowing it for every model would not let this one have it -->
			{#if mayAllow}
				<mm-link href={resolve('/settings/models')}>{m.assistant_tools_change_model()}</mm-link>
			{:else}
				{m.assistant_tools_ask()}
			{/if}
		{:else if assistant.toolResultsFixed}
			{#if mayAllow}
				{m.models_default_from_config({ setting: 'models.sensitive_data.untraced' })}
			{/if}
		{:else if !mayAllow}
			{m.assistant_tools_ask()}
		{:else}
			{#if !held.location}
				<mm-link href={resolve('/settings/models')}>{m.assistant_tools_check_location()}</mm-link>
			{/if}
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
		<mm-button
			bind:this={again}
			size="sm"
			variant="secondary"
			disabled={!assistant.ready}
			onclick={onagain}
		>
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
			<li>{m.assistant_tools_allow_thread()}</li>
			<li>{m.assistant_tools_allow_text()}</li>
			<li>{m.assistant_tools_allow_other()}</li>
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
