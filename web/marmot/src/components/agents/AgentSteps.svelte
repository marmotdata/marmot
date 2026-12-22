<script lang="ts">
	import '@marmotdata/elements/panel.js';
	import '@marmotdata/elements/description-list.js';
	import '@marmotdata/elements/logo.js';
	import '@marmotdata/elements/status-pill.js';
	import '@marmotdata/elements/tag.js';
	import '@marmotdata/elements/text.js';
	import { tick, type Snippet } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import type { DraftBinding, AgentDraft } from '#lib/agents/draft.ts';
	import { modelLabel, type AgentModels } from '#lib/agents/models.ts';
	import { isGenericWebhook } from '#lib/agents/events.ts';
	import { bySource } from '#lib/agents/review.ts';
	import {
		asksWords,
		deliveryWords,
		isDelivery,
		pluginOf,
		scopeWords,
		startsDetails,
		reportsLead,
		startsLead,
		type StepPart
	} from '#lib/agents/steps.ts';

	// The agent in the order it happens, down one rail: what starts it, what it looks at, what it may change and how it tells people. Each step's Change opens the same editor in place, and each pill says what the approval policy really does.
	let {
		draft,
		plugins,
		alertStarted,
		canChangeUses,
		open,
		ontoggle,
		savedAs = '',
		models,
		modelWarning = '',
		updated = [],
		editor
	}: {
		draft: AgentDraft;
		/** Each served source's plugin, for logos. */
		plugins: Record<string, string>;
		alertStarted: boolean;
		/** What it reads or changes can be changed here. */
		canChangeUses: boolean;
		/** The steps whose editors are open. */
		open: StepPart[];
		ontoggle: (part: StepPart) => void;
		/** Where a schedule saved in UTC lands, when that differs from the person's time. */
		savedAs?: string;
		/** The model connections to choose from and the default, which the last step names. */
		models: AgentModels;
		/** Why the chosen model may struggle with this agent. */
		modelWarning?: string;
		/** The steps the last Update changed. */
		updated?: StepPart[];
		/** A step's editor, shown in its panel while it is open. */
		editor: Snippet<[StepPart]>;
	} = $props();

	const STEPS: { part: StepPart; icon: string }[] = [
		{ part: 'when', icon: 'bolt' },
		{ part: 'reads', icon: 'visibility' },
		{ part: 'changes', icon: 'restart-alt' },
		{ part: 'results', icon: 'forum' },
		{ part: 'model', icon: 'psychology' }
	];

	let buttons = $state<Partial<Record<StepPart, HTMLElement>>>({});

	let reads = $derived(bySource(draft.actions.filter((b) => b.risk === 0)));
	let writes = $derived(draft.actions.filter((b) => b.risk > 0));
	let changes = $derived(writes.filter((b) => !isDelivery(b)));
	let deliveries = $derived(writes.filter(isDelivery));
	let details = $derived(startsDetails(draft));
	let startPlugin = $derived(
		draft.when === 'event' &&
			(draft.on.kind === 'alert' || draft.on.kind === 'plugin') &&
			!isGenericWebhook(draft.on)
			? draft.on.plugin
			: ''
	);
	let queries = $derived(
		draft.sources.length
			? draft.sources.map((source) => m.agents_steps_marmot_query({ source }))
			: [m.agents_steps_marmot_queries()]
	);
	// One pill when every change waits the same way; otherwise each change says it
	let changePills = $derived([...new Set(changes.map((b) => asksWords([b])))]);

	function heading(part: StepPart): string {
		switch (part) {
			case 'when':
				return m.agents_steps_starts();
			case 'reads':
				return m.agents_steps_looks();
			case 'changes':
				return m.agents_steps_may();
			case 'model':
				return m.agents_steps_model();
			default:
				return m.agents_steps_tells();
		}
	}

	function changeable(part: StepPart): boolean {
		return part === 'when' || part === 'results' || part === 'model' || canChangeUses;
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
				tone={part === 'changes' && changes.length ? 'attention' : 'default'}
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
				<div class="body">
					{#if part === 'when'}
						<p class="lead">
							{#if startPlugin}
								<mm-provider-logo provider={startPlugin} size="20" decorative></mm-provider-logo>
							{/if}
							{startsLead(draft)}
						</p>
						{#if savedAs}
							<mm-text variant="dense" tone="secondary" block>{savedAs}</mm-text>
						{/if}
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
						<div class="source">
							<p class="lead">
								<mm-logo variant="monogram" size={20} label=""></mm-logo>{m.agents_steps_marmot()}
							</p>
							<div class="chips">
								<mm-tag>{m.agents_steps_marmot_catalogue()}</mm-tag>
								<mm-tag>{m.agents_steps_marmot_knowledge()}</mm-tag>
								<mm-tag>{m.agents_steps_marmot_pipelines()}</mm-tag>
								{#each queries as query (query)}
									<mm-tag>{query}</mm-tag>
								{/each}
							</div>
						</div>
					{:else if part === 'changes'}
						{#each changes as binding (`${binding.source}/${binding.action}`)}
							{@const plugin = pluginOf(binding, plugins)}
							{@const scope = scopeWords(binding, alertStarted)}
							<div class="change">
								<p class="lead">
									{#if plugin}
										<mm-provider-logo provider={plugin} size="20" decorative></mm-provider-logo>
									{/if}
									{title(binding)}
								</p>
								{#if scope}
									<mm-text variant="dense" tone="secondary" block>{scope}</mm-text>
								{/if}
								{#if changePills.length > 1}
									{@render pill(asksWords([binding]), 'warning')}
								{/if}
							</div>
						{:else}
							<mm-text variant="dense" tone="secondary" block>
								{m.agents_steps_nothing()}
							</mm-text>
						{/each}
					{:else if part === 'model'}
						<p class="lead">{modelLabel(models, draft.modelConnectionId)}</p>
						{#if modelWarning}
							<mm-text variant="dense" tone="secondary" block>{modelWarning}</mm-text>
						{/if}
					{:else}
						<p class="lead">{reportsLead(draft)}</p>
						{#each deliveries as binding (`${binding.source}/${binding.action}`)}
							{@const plugin = pluginOf(binding, plugins)}
							<div class="delivery">
								<p class="lead">
									{#if plugin}
										<mm-provider-logo provider={plugin} size="20" decorative></mm-provider-logo>
									{/if}
									{deliveryWords(binding, plugins)}
								</p>
								<div class="post" aria-hidden="true">
									<i></i>
									<div>
										<b>{draft.name || m.agents_untitled()}</b>
										<span class="ph long"></span>
										<span class="ph"></span>
									</div>
								</div>
							</div>
						{/each}
						<mm-text variant="dense" tone="secondary" block>
							{deliveries.length ? m.agents_steps_agent_page_also() : m.agents_steps_agent_page()}
						</mm-text>
					{/if}
				</div>
				{#if isOpen}
					<div class="editor" role="group" aria-label={heading(part)} use:closesOnEscape={part}>
						{@render editor(part)}
					</div>
				{/if}
				{#if part === 'changes' && changePills.length === 1}
					<div slot="footer">{@render pill(changePills[0], 'warning')}</div>
				{:else if part === 'results' && deliveries.length}
					<div slot="footer">{@render pill(asksWords(deliveries), 'success')}</div>
				{/if}
			</mm-panel>
		</li>
	{/each}
</ol>

{#snippet pill(asks: string, free: 'warning' | 'success')}
	{#if asks}
		<mm-status-pill status="warning" icon="lock">{asks}</mm-status-pill>
	{:else if free === 'success'}
		<mm-status-pill status="success" icon="check">
			{m.agents_steps_posts_freely()}
		</mm-status-pill>
	{:else}
		<mm-status-pill status="neutral">{m.agents_approvals_none()}</mm-status-pill>
	{/if}
{/snippet}

<style>
	.steps {
		display: grid;
		margin: 0;
		padding: 0;
		list-style: none;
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
	.dot.results {
		color: var(--mm-success);
	}
	.dot.model {
		color: var(--mm-text-2);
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
	.change,
	.delivery {
		display: grid;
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
	.chips {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	/* A sketch of the post: the app's colour bar, the title line and two lines of text */
	.post {
		display: grid;
		grid-template-columns: 4px minmax(0, 1fr);
		max-inline-size: 460px;
		overflow: hidden;
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-sm);
		background: var(--mm-surface);
	}
	.post i {
		background: var(--mm-rule);
	}
	.post div {
		display: grid;
		gap: var(--space-1);
		padding: var(--space-2) var(--space-3);
	}
	.post b {
		font: var(--text-label);
		overflow-wrap: anywhere;
	}
	.post .ph {
		inline-size: 70%;
		block-size: 8px;
		border-radius: var(--radius-sm);
		background: var(--mm-rule);
	}
	.post .ph.long {
		inline-size: 92%;
	}
	.editor {
		display: grid;
		gap: var(--space-4);
		margin-block-start: var(--space-4);
		padding-block-start: var(--space-4);
		border-block-start: 1px solid var(--mm-rule);
	}
</style>
