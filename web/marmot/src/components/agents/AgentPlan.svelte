<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import {
		errorsIn,
		postsReceived,
		triggerFromDraft,
		type AgentDraft,
		type DraftErrors
	} from '#lib/agents/draft.ts';
	import { reportsToName } from '#lib/agents/format.ts';
	import type { AgentModels } from '#lib/agents/models.ts';
	import type { RunnerSource } from '#lib/agents/served.ts';
	import { alertStarted, type StepPart } from '#lib/agents/steps.ts';
	import type { EventSource } from '#lib/agents/api.ts';
	import AgentPermissions from './AgentPermissions.svelte';
	import AgentSteps from './AgentSteps.svelte';
	import ModelField from './ModelField.svelte';
	import ReportsToField from './ReportsToField.svelte';
	import WhenFields from './WhenFields.svelte';

	// An agent before it is saved, as New agent and Edit agent both show it: what wakes it, what it may use, what it may change with who approves that, and whose access it uses. What has a sensible default (who hears about it, its models and what it may spend) sits under More settings.
	let {
		draft = $bindable(),
		open = $bindable([]),
		more = $bindable(false),
		updated = $bindable([]),
		errors,
		runners,
		plugins,
		models,
		defaultModel = '',
		sources,
		canChangeUses,
		canSetUpAlerts,
		access,
		toLimit = false,
		onsourceschange
	}: {
		draft: AgentDraft;
		/** The steps whose editors are open. */
		open?: StepPart[];
		/** More settings is open. */
		more?: boolean;
		/** The steps the last Update changed, marked until the next edit. */
		updated?: StepPart[];
		errors: DraftErrors;
		runners: RunnerSource[];
		/** Each served source's plugin, for logos. */
		plugins: Record<string, string>;
		models: AgentModels;
		/** The default model's name as the draft says it, for someone who may not list the models. */
		defaultModel?: string;
		sources: EventSource[] | null;
		canChangeUses: boolean;
		canSetUpAlerts: boolean;
		/** Whose access the agent uses, in a sentence. */
		access: string;
		/** Starts at the monthly limit, for someone who came to raise it. */
		toLimit?: boolean;
		onsourceschange: () => void | Promise<void>;
	} = $props();

	let several = $derived(models.connections.length > 1);
	let limitField = $state<HTMLElement>();

	onMount(async () => {
		if (!toLimit) return;
		more = true;
		await tick();
		limitField?.focus();
	});

	let fromAlert = $derived(alertStarted(draft));
	let posts = $derived(postsReceived(triggerFromDraft(draft), draft.reportsTo));

	function toggle(part: StepPart) {
		updated = [];
		if (open.includes(part)) {
			open = open.filter((p) => p !== part);
			return;
		}
		open = [...open, part];
	}
</script>

<div class="plan">
	<AgentSteps
		{draft}
		{plugins}
		alertStarted={fromAlert}
		{canChangeUses}
		{open}
		ontoggle={toggle}
		{updated}
		{access}
	>
		{#snippet editor(part: StepPart)}
			{#if part === 'when'}
				<WhenFields
					bind:draft
					{sources}
					{canSetUpAlerts}
					errors={errorsIn(errors, 'when')}
					{onsourceschange}
				/>
			{:else}
				<AgentPermissions
					bind:bindings={draft.actions}
					{runners}
					{plugins}
					alertStarted={fromAlert}
					errors={errorsIn(errors, 'may')}
					show={part}
				/>
			{/if}
		{/snippet}
	</AgentSteps>

	<mm-disclosure
		summary={m.agents_more_settings()}
		open={more}
		onmm-toggle={(e: CustomEvent<{ open: boolean }>) => (more = e.detail.open)}
	>
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			<ReportsToField bind:value={draft.reportsTo} error={errors.reportsTo} />
			<ModelField
				bind:value={draft.modelConnectionId}
				{models}
				defaultName={defaultModel}
				error={errors.model}
			/>
			{#if several || draft.fallbackModelId}
				<ModelField
					bind:value={draft.fallbackModelId}
					{models}
					label={m.agents_fallback_model_label()}
					none={m.agents_fallback_model_none()}
					without={draft.modelConnectionId || models.defaultId}
					error={errors.fallbackModel}
				/>
			{/if}
			{#if (several && draft.actions.some((b) => b.risk > 0)) || draft.planningModelId}
				<ModelField
					bind:value={draft.planningModelId}
					{models}
					label={m.agents_planning_model_label()}
					none={m.agents_planning_model_same()}
					error={errors.planningModel}
				/>
			{/if}
			<mm-text-field
				bind:this={limitField}
				label={m.agents_limit_label()}
				help={m.agents_limit_help()}
				inputmode="decimal"
				value={draft.monthlyLimit}
				error={errors.monthlyLimit ?? ''}
				style="inline-size: min(28rem, 100%)"
				onmm-input={(e: CustomEvent<{ value: string }>) => (draft.monthlyLimit = e.detail.value)}
			>
				<span slot="suffix">{m.agents_limit_unit()}</span>
			</mm-text-field>
		</div>
	</mm-disclosure>
	{#if posts && draft.reportsTo}
		<mm-text>{m.agents_posts_received({ channel: reportsToName(draft.reportsTo) })}</mm-text>
	{/if}
</div>

<style>
	.plan {
		display: grid;
		gap: var(--space-4);
	}
</style>
