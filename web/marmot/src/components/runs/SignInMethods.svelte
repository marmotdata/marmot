<script lang="ts">
	import type { Snippet } from 'svelte';
	import '@marmotdata/elements/radio-group.js';
	import '@marmotdata/elements/instructions.js';
	import '@marmotdata/elements/copy-value.js';
	import '@marmotdata/elements/code-sample.js';
	import { m } from '#lib/paraglide/messages.js';
	import {
		AS_SAVED,
		KUBERNETES,
		MARMOT,
		OTHER,
		fillTrust,
		previewIdentity,
		type PipelineIdentity,
		type SignInMethod
	} from '#lib/integrations/signIn.ts';
	import type { SignInChoice } from './signInChoice.svelte.ts';
	import type { ConfigObject } from './pipeline';

	// How a source signs in, for a plugin with several ways: the ways to choose from, then the settings of the one chosen and, for Marmot's identity, what the source has to be told to trust it

	interface Props {
		choice: SignInChoice;
		pluginId: string;
		/** The plugin's name, as the source is called here. */
		provider: string;
		pipelineName: string;
		pipelineId?: string;
		config: ConfigObject;
		/** Whether the steps to have the source trust Marmot are unfolded. */
		stepsOpen: boolean;
		/** The settings of the way chosen. */
		children: Snippet;
	}

	let {
		choice,
		pluginId,
		provider,
		pipelineName,
		pipelineId,
		config,
		stepsOpen = $bindable(),
		children
	}: Props = $props();

	const DOCS = 'https://marmotdata.io/docs/workload-identity';

	function named(method: SignInMethod): { label: string; description: string } {
		if (method.id === AS_SAVED)
			return {
				label: m.signin_saved(),
				description: choice.unset ? m.signin_saved_none_hint() : m.signin_saved_hint()
			};
		if (method.id === OTHER) return { label: m.signin_other(), description: m.signin_other_hint() };
		const own = {
			[MARMOT]: { label: m.signin_marmot(), description: m.signin_marmot_hint({ provider }) },
			[KUBERNETES]: { label: m.signin_cluster(), description: m.signin_cluster_hint() }
		}[method.identity ?? ''];
		return {
			label: method.label || own?.label || method.id,
			description: method.description || (!method.label && own?.description) || ''
		};
	}

	let marmot = $derived(choice.current?.identity === MARMOT ? choice.current : undefined);
	let identity = $state.raw<PipelineIdentity | null>(null);
	$effect(() => {
		if (!marmot || choice.unable) return;
		const settings = $state.snapshot(config);
		const args = [pluginId, settings, pipelineName.trim(), pipelineId] as const;
		let stale = false;
		const wait = setTimeout(async () => {
			const answer = await previewIdentity(...args);
			if (!stale) identity = answer;
		}, 300);
		return () => {
			stale = true;
			clearTimeout(wait);
		};
	});

	// Unfolds with a way of its own chosen, and stays so for whoever looks around
	let othersOpen = $state(false);
	$effect.pre(() => {
		if (choice.holds) othersOpen = true;
	});

	let trusts = $derived(
		[
			{ label: m.signin_issuer(), value: identity?.issuer },
			{ label: m.signin_keys(), value: identity?.jwks_uri },
			{ label: m.signin_subject(), value: identity?.subject },
			{ label: m.signin_audience(), value: identity?.audience }
		].filter((item) => item.value)
	);
</script>

{#snippet ways()}
	<mm-radio-group
		variant="tiles"
		label={m.signin_heading()}
		hide-label
		value={choice.current?.id ?? ''}
		onmm-change={(e: CustomEvent<{ value: string }>) => choice.pick(e.detail.value)}
	>
		{#each choice.offered as method (method.id)}
			{@const { label, description } = named(method)}
			<mm-radio value={method.id} {description}>{label}</mm-radio>
		{/each}
	</mm-radio-group>
{/snippet}

{#snippet settings()}
	{@render children()}

	{#if choice.unable && marmot}
		<mm-callout tone="warning" heading={m.signin_unable()}>
			<mm-link slot="actions" href={DOCS} external>{m.signin_unable_link()}</mm-link>
		</mm-callout>
	{:else if marmot}
		<mm-disclosure
			summary={m.signin_trust({ provider })}
			heading-level={4}
			data-field-path="sign_in_steps"
			open={stepsOpen}
			onmm-toggle={(e: CustomEvent<{ open: boolean }>) => (stepsOpen = e.detail.open)}
		>
			<div class="mm-stack" style="--mm-gap: var(--space-5)">
				{#if identity && !identity.subject}
					<mm-callout tone="info" compact heading={m.signin_subject_later()}></mm-callout>
				{/if}
				<mm-instructions>
					{#each marmot.federation?.trust ?? [] as step (step.title)}
						<mm-instruction heading={fillTrust(step.title, identity, config)}>
							<div class="mm-stack" style="--mm-gap: var(--space-3)">
								{#if step.text}
									<mm-text block>{fillTrust(step.text, identity, config)}</mm-text>
								{/if}
								{#if step.code}
									<mm-code-sample
										wrap
										language={step.language || 'text'}
										filename={step.filename ?? ''}
										code={fillTrust(step.code, identity, config, step.language)}
									></mm-code-sample>
								{/if}
							</div>
						</mm-instruction>
					{/each}
				</mm-instructions>
				{#each trusts as item (item.label)}
					<mm-copy-value label={item.label} value={item.value}></mm-copy-value>
				{/each}
			</div>
		</mm-disclosure>
	{/if}
{/snippet}

{#if choice.folds}
	<div class="mm-stack" style="--mm-gap: var(--space-4)" data-field-path="sign_in">
		<mm-disclosure
			summary={m.signin_others()}
			heading-level={3}
			open={othersOpen}
			onmm-toggle={(e: CustomEvent<{ open: boolean }>) => (othersOpen = e.detail.open)}
		>
			{@render ways()}
		</mm-disclosure>
		{#if choice.holds}
			{@render settings()}
		{/if}
	</div>
{:else}
	<mm-fieldset data-field-path="sign_in">
		<mm-heading slot="label" level={3} variant="heading-sm">{m.signin_heading()}</mm-heading>
		{@render ways()}
		{@render settings()}
	</mm-fieldset>
{/if}
