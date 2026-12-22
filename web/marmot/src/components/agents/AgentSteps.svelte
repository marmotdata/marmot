<script lang="ts">
	import '@marmotdata/elements/panel.js';
	import '@marmotdata/elements/description-list.js';
	import '@marmotdata/elements/status-pill.js';
	import '@marmotdata/elements/tag.js';
	import '@marmotdata/elements/text.js';
	import { tick, type Snippet } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import type { DraftBinding, AgentDraft } from '#lib/agents/draft.ts';
	import { isGenericWebhook } from '#lib/agents/events.ts';
	import { bySource } from '#lib/agents/review.ts';
	import {
		asksWords,
		isDelivery,
		pluginOf,
		scopeWords,
		startsDetails,
		startsLead,
		type StepPart
	} from '#lib/agents/steps.ts';

	// What matters about an agent before it is saved, down one rail: what wakes it, what it may use, and what it may change with who approves that. Each step's Change opens its editor in place, and each pill says what the approval policy really does. Whose access it uses is said under the steps and never folded away.
	let {
		draft,
		plugins,
		alertStarted,
		canChangeUses = false,
		open = [],
		ontoggle = () => {},
		readonly = false,
		updated = [],
		access,
		editor
	}: {
		draft: AgentDraft;
		/** Each served source's plugin, for logos. */
		plugins: Record<string, string>;
		alertStarted: boolean;
		/** What it reads or changes can be changed here. */
		canChangeUses?: boolean;
		/** The steps whose editors are open. */
		open?: StepPart[];
		ontoggle?: (part: StepPart) => void;
		/** Says the same without panels or a way to change it, for a card in Ask Marmot, which has one frame already. */
		readonly?: boolean;
		/** The steps the last Update changed. */
		updated?: StepPart[];
		/** Whose access the agent uses, in a sentence. */
		access: string;
		/** A step's editor, shown in its panel while it is open. */
		editor?: Snippet<[StepPart]>;
	} = $props();

	const STEPS: { part: StepPart; icon: string }[] = [
		{ part: 'when', icon: 'bolt' },
		{ part: 'reads', icon: 'visibility' },
		{ part: 'changes', icon: 'restart-alt' }
	];

	let buttons = $state<Partial<Record<StepPart, HTMLElement>>>({});

	let reads = $derived(bySource(draft.actions.filter((b) => b.risk === 0)));
	let writes = $derived(draft.actions.filter((b) => b.risk > 0));
	let details = $derived(startsDetails(draft));
	let startPlugin = $derived(
		draft.when === 'event' &&
			(draft.on.kind === 'alert' || draft.on.kind === 'plugin') &&
			!isGenericWebhook(draft.on)
			? draft.on.plugin
			: ''
	);
	function heading(part: StepPart): string {
		switch (part) {
			case 'when':
				return m.agents_steps_starts();
			case 'reads':
				return m.agents_steps_looks();
			default:
				return m.agents_steps_may();
		}
	}

	function changeable(part: StepPart): boolean {
		return part === 'when' || canChangeUses;
	}

	async function close(part: StepPart) {
		ontoggle(part);
		await tick();
		buttons[part]?.focus();
	}

	function title(binding: DraftBinding): string {
		return binding.title || binding.action;
	}

	/** Escape anywhere in a step's editor closes it, unless a field used the key itself. */
	function closesOnEscape(node: HTMLElement, part: StepPart) {
		const onKey = (e: KeyboardEvent) => {
			if (e.key !== 'Escape' || e.defaultPrevented) return;
			e.preventDefault();
			close(part);
		};
		node.addEventListener('keydown', onKey);
		return { destroy: () => node.removeEventListener('keydown', onKey) };
	}
</script>

{#if readonly}
	<ul class="told" role="list">
		{#each STEPS as { part, icon } (part)}
			<li>
				<p class="told-heading {part}">
					<mm-icon name={icon} aria-hidden="true"></mm-icon>
					<span>{heading(part)}</span>
				</p>
				{@render said(part)}
			</li>
		{/each}
	</ul>
{:else}
	<ol class="steps" role="list">
		{#each STEPS as { part, icon } (part)}
			{@const isOpen = open.includes(part)}
			<li class="step">
				<div class="rail" aria-hidden="true">
					<span class="dot {part}"><mm-icon name={icon}></mm-icon></span>
					<span class="line"></span>
				</div>
				<mm-panel
					heading={heading(part)}
					padding="default"
					tone={part === 'changes' && writes.length ? 'attention' : 'default'}
				>
					{#if updated.includes(part)}
						<mm-tag slot="actions">{m.agents_steps_updated()}</mm-tag>
					{/if}
					{#if changeable(part)}
						<mm-button
							slot="actions"
							size="sm"
							variant="ghost"
							aria-expanded={isOpen}
							bind:this={buttons[part]}
							onclick={() => (isOpen ? close(part) : ontoggle(part))}
						>
							{isOpen ? m.agents_steps_close() : m.agents_steps_change()}
						</mm-button>
					{/if}
					{@render said(part)}
					{#if isOpen}
						<div class="editor" role="group" aria-label={heading(part)} use:closesOnEscape={part}>
							{@render editor?.(part)}
						</div>
					{/if}
				</mm-panel>
			</li>
		{/each}
	</ol>
{/if}

<p class="access">
	<mm-icon name="key" aria-hidden="true"></mm-icon>
	<span>{access}</span>
</p>

{#snippet said(part: StepPart)}
	<div class="body">
		{#if part === 'when'}
			<p class="lead">
				{#if startPlugin}
					<mm-provider-logo provider={startPlugin} size="20" decorative></mm-provider-logo>
				{/if}
				{startsLead(draft)}
			</p>
			{#if draft.when === 'manual'}
				<mm-text variant="dense" tone="secondary" block>
					{m.agents_when_manual_hint()}
				</mm-text>
			{/if}
			{#if details.length}
				<mm-description-list>
					{#each details as row (row.term)}
						<mm-description term={row.term}>{row.value}</mm-description>
					{/each}
				</mm-description-list>
			{/if}
		{:else if part === 'reads'}
			{#each reads as group (group.source)}
				{@const plugin = pluginOf(group.items[0], plugins)}
				<div class="source">
					<p class="lead">
						{#if plugin}
							<mm-provider-logo provider={plugin} size="20" decorative></mm-provider-logo>
						{/if}
						{group.source}
					</p>
					<div class="chips">
						{#each group.items as binding (binding.action)}
							<mm-tag>{title(binding)}</mm-tag>
						{/each}
					</div>
				</div>
			{/each}
			<mm-text variant="dense" tone="secondary" block>
				{draft.sources.length
					? m.agents_tools_marmot_sources({ sources: draft.sources.join(', ') })
					: m.agents_tools_marmot()}
			</mm-text>
		{:else}
			{#each writes as binding (`${binding.source}/${binding.action}`)}
				{@const plugin = pluginOf(binding, plugins)}
				{@const scope = scopeWords(binding, alertStarted)}
				<div class="change">
					<p class="lead">
						{#if plugin}
							<mm-provider-logo provider={plugin} size="20" decorative></mm-provider-logo>
						{/if}
						{title(binding)}
					</p>
					<mm-text variant="dense" tone="secondary" block>
						{[binding.source, scope].filter(Boolean).join(' · ')}
					</mm-text>
					{@render approval(binding)}
				</div>
			{:else}
				<mm-text variant="dense" tone="secondary" block>
					{m.agents_steps_nothing()}
				</mm-text>
			{/each}
		{/if}
	</div>
{/snippet}

<!-- A line and not a pill, which would cut off who approves on a narrow screen -->
{#snippet approval(binding: DraftBinding)}
	{@const asks = asksWords([binding])}
	<p class="approval" class:asks={!!asks}>
		<mm-icon name={asks ? 'lock' : 'check'} aria-hidden="true"></mm-icon>
		<span>
			{asks || (isDelivery(binding) ? m.agents_steps_posts_freely() : m.agents_approvals_none())}
		</span>
	</p>
{/snippet}

<style>
	.steps {
		display: grid;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.told {
		display: grid;
		gap: var(--space-4);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.told > li {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-2);
	}
	.told-heading {
		display: flex;
		align-items: center;
		gap: var(--space-2);
		margin: 0;
		color: var(--mm-text-2);
		font: var(--text-label);
	}
	.told-heading mm-icon {
		--mm-icon-size: 18px;
		flex: none;
	}
	.told-heading.changes mm-icon {
		color: var(--mm-warning-text);
	}
	/* One rail down the left joins the steps in the order they happen */
	.step {
		display: grid;
		grid-template-columns: 32px minmax(0, 1fr);
		gap: var(--space-4);
	}
	.rail {
		display: flex;
		flex-direction: column;
		align-items: center;
		padding-block-start: var(--space-3);
	}
	.dot {
		display: grid;
		place-items: center;
		flex: none;
		inline-size: 32px;
		block-size: 32px;
		border: 1px solid currentColor;
		border-radius: var(--radius-full);
		background: var(--mm-surface);
	}
	.dot mm-icon {
		--mm-icon-size: 18px;
	}
	.dot.when {
		color: var(--mm-primary);
	}
	.dot.reads {
		color: var(--mm-info);
	}
	.dot.changes {
		color: var(--mm-warning-text);
	}
	.line {
		flex: 1;
		inline-size: 2px;
		margin-block: var(--space-1);
		background: var(--mm-rule);
	}
	.step:last-child .line {
		display: none;
	}
	.step mm-panel {
		min-inline-size: 0;
		margin-block-end: var(--space-4);
	}
	.step:last-child mm-panel {
		margin-block-end: 0;
	}
	.body,
	.source,
	.change {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-2);
	}
	.body {
		gap: var(--space-3);
	}
	.source + .source,
	.change + .change {
		padding-block-start: var(--space-3);
		border-block-start: 1px solid var(--mm-rule);
	}
	.lead {
		display: flex;
		align-items: center;
		gap: var(--space-2);
		margin: 0;
		font: var(--text-body-strong);
		overflow-wrap: anywhere;
	}
	.approval {
		display: flex;
		gap: var(--space-2);
		margin: 0;
		color: var(--mm-text-2);
		font: var(--text-dense);
	}
	.approval.asks {
		color: var(--mm-warning-text);
		font-weight: 600;
	}
	.approval mm-icon {
		--mm-icon-size: 18px;
		flex: none;
	}
	.chips {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.access {
		display: flex;
		align-items: center;
		gap: var(--space-2);
		margin: 0;
		color: var(--mm-text);
		font: var(--text-dense);
	}
	.access mm-icon {
		--mm-icon-size: 18px;
		flex: none;
		color: var(--mm-text-2);
	}
	.editor {
		display: grid;
		gap: var(--space-4);
		margin-block-start: var(--space-4);
		padding-block-start: var(--space-4);
		border-block-start: 1px solid var(--mm-rule);
	}
</style>
