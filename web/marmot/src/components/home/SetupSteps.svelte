<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { nextStep, type SetupStep } from '#lib/home/setup.ts';
	import { skippedSteps } from '#lib/stores/setup.svelte.ts';
	import AgentClientSnippet from './AgentClientSnippet.svelte';
	import ModelStep from './ModelStep.svelte';
	import SourceStep from './SourceStep.svelte';

	// What a new Marmot needs from whoever sets it up, one step open at a time, where the question box will be. A step that is done already is never asked.
	interface Props {
		/** The steps this person may take. */
		steps: SetupStep[];
		done: Record<SetupStep, boolean>;
		/** A source that was connected and could not be read. */
		failed?: { id: string; name: string } | null;
		/** What Marmot found and nobody has connected, in one line. */
		found: string;
		onmodel: () => Promise<void>;
		/** Looks whether an AI client has connected meanwhile, which happens outside this page. */
		onlook: () => void;
		/** Every step is done or skipped. */
		onend: () => void;
	}
	let { steps, done, failed = null, found, onmodel, onlook, onend }: Props = $props();

	const LOOK_AGAIN_MS = 5000;
	const titles: Record<SetupStep, () => string> = {
		source: m.home_step_source_title,
		model: m.home_step_model_title,
		agent: m.home_step_agent_title
	};

	const skipped = (s: SetupStep) => !done[s] && skippedSteps.steps.includes(s);
	const next = () => nextStep(steps, done, skippedSteps.steps);
	let open = $state<SetupStep | null>(next());
	let list = $state<HTMLElement>();

	// The step in hand stays until it is done or skipped, whatever becomes of the others meanwhile
	$effect(() => {
		if (open && steps.includes(open) && !done[open] && !skipped(open)) return;
		void goTo(next());
	});

	async function goTo(step: SetupStep | null) {
		open = step;
		if (!step) return onend();
		await tick();
		if (arrived) list?.querySelector<HTMLElement>('h3')?.focus();
	}

	function reopen(step: SetupStep) {
		skippedSteps.unskip(step);
		void goTo(step);
	}

	$effect(() => {
		if (open !== 'agent') return;
		const every = setInterval(onlook, LOOK_AGAIN_MS);
		return () => clearInterval(every);
	});

	// Opening Home moves nobody's cursor
	let arrived = false;
	onMount(() => void tick().then(() => (arrived = true)));
</script>

<mm-panel heading={m.home_setup_heading()} padding="default">
	{#if open}
		<mm-text slot="actions" variant="dense" tone="secondary" numeric>
			{m.home_setup_place({ at: steps.indexOf(open) + 1, of: steps.length })}
		</mm-text>
	{/if}
	<ol bind:this={list}>
		{#each steps as step (step)}
			{@const title = titles[step]()}
			<li aria-current={step === open ? 'step' : undefined}>
				{#if step === open}
					<span class="mark now" aria-hidden="true">{steps.indexOf(step) + 1}</span>
					<div class="open">
						<h3 tabindex="-1">{title}</h3>
						{#if step === 'source'}
							<SourceStep {failed} found={found !== ''} />
						{:else if step === 'model'}
							<ModelStep onconnected={onmodel} />
						{:else}
							<p>{m.home_connect_agent_intro()}</p>
							<AgentClientSnippet />
						{/if}
						<div class="skip">
							<mm-button variant="ghost" size="sm" onclick={() => skippedSteps.skip(step)}>
								{m.home_setup_skip()}
							</mm-button>
						</div>
					</div>
				{:else if done[step]}
					<span class="mark">
						<mm-icon name="check" size="16" label={m.home_setup_done()}></mm-icon>
					</span>
					<span class="title">
						{title}
						{#if step === 'source' && found}
							<mm-link href={resolve('/pipelines/new')}>{found}</mm-link>
						{/if}
					</span>
				{:else}
					<span class="mark" aria-hidden="true">{steps.indexOf(step) + 1}</span>
					<mm-button class="title" variant="ghost" size="sm" onclick={() => reopen(step)}>
						{title}
					</mm-button>
					{#if skipped(step)}
						<mm-text variant="caption" tone="secondary">{m.home_setup_skipped()}</mm-text>
					{/if}
				{/if}
			</li>
		{/each}
	</ol>
</mm-panel>

<style>
	ol {
		display: grid;
		gap: var(--space-4);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: flex;
		align-items: center;
		gap: var(--space-3);
	}
	li[aria-current] {
		align-items: flex-start;
	}
	/* As the design system marks the steps of a stepper */
	.mark {
		display: grid;
		flex: none;
		place-items: center;
		inline-size: 1.5rem;
		block-size: 1.5rem;
		font: var(--text-caption);
		font-variant-numeric: tabular-nums;
		color: var(--mm-text-2);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-sm);
	}
	.now {
		font-weight: 700;
		color: var(--mm-primary);
		border: 2px solid var(--mm-primary);
	}
	.open {
		display: grid;
		flex: 1;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-3);
		min-inline-size: 0;
	}
	h3 {
		display: flex;
		align-items: center;
		min-block-size: 1.5rem;
		margin: 0;
		font: var(--text-panel-title);
		color: var(--mm-text);
		outline: none;
	}
	p {
		margin: calc(-1 * var(--space-2)) 0 0;
		font: var(--text-dense);
		color: var(--mm-text-2);
	}
	.title {
		font: var(--text-dense);
		color: var(--mm-text-2);
	}
	span.title {
		display: flex;
		flex-wrap: wrap;
		column-gap: var(--space-3);
		min-inline-size: 0;
		overflow-wrap: anywhere;
	}
	/* The text of a quiet button stands where that of a finished step does */
	mm-button.title {
		margin-inline-start: calc(-1 * var(--space-3));
	}
	.skip {
		display: flex;
		justify-content: flex-end;
	}
</style>
