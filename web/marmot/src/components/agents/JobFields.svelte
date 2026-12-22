<script lang="ts">
	import '@marmotdata/elements/composer.js';
	import '@marmotdata/elements/filter-pill.js';
	import '@marmotdata/elements/multiselect.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { listEntries, type KnowledgeSummary } from '#lib/knowledge/api.ts';
	import type { DraftErrors, AgentDraft } from '#lib/agents/draft.ts';
	import { tableJobPrompt } from '#lib/agents/blueprints.ts';
	import { tableKey, type AgentTable } from '#lib/agents/tables.ts';

	// What the agent does, in the same box as New agent's first screen. Its steps are built from the words in it: Update drafts the agent again from changed words, and a page never saves words its steps do not show. Timing belongs to When, which the person or the draft sets, never guessed from the words here. Runbooks from knowledge that match what starts the agent are offered as chips; adding one writes a reference to it into the job, where the person can see and change it.
	const RUNBOOK_LIMIT = 5;

	let {
		draft = $bindable(),
		applied = $bindable(),
		errors,
		error = '',
		updating = false,
		onupdate,
		onedit,
		autofocus = false,
		tables = []
	}: {
		draft: AgentDraft;
		/** The words the steps were built from. */
		applied: string;
		errors: DraftErrors;
		/** Why the last Update failed. */
		error?: string;
		updating?: boolean;
		/** Drafts the agent again from the words; left out where nothing can draft. */
		onupdate?: () => void;
		/** The person changed the words. */
		onedit?: () => void;
		autofocus?: boolean;
		/** Tables a ready-made agent about tables may be pointed at, busiest first. */
		tables?: AgentTable[];
	} = $props();

	type Composer = HTMLElement & { updateComplete?: Promise<unknown> };
	type SubmitButton = HTMLElement & { variant: string; disabled: boolean };

	let composer = $state<Composer | null>(null);
	let changed = $derived(draft.prompt.trim() !== applied.trim());

	// Update is the box's own action: the page's primary while there are changed words to apply (the footer steps back then), and quiet with nothing to do until the words change
	$effect(() => {
		const el = composer;
		const ready = changed;
		if (!el) return;
		let live = true;
		customElements
			.whenDefined('mm-composer')
			.then(() => el.updateComplete)
			.then(() => {
				const button = el.shadowRoot?.querySelector<SubmitButton>('[part~="submit"]');
				if (!live || !button) return;
				button.variant = ready ? 'primary' : 'secondary';
				button.disabled = !ready;
			});
		return () => {
			live = false;
		};
	});

	/** Words written for the person, not by them, which say nothing the steps do not. */
	function rewrite(prompt: string) {
		const inStep = !changed;
		draft.prompt = prompt;
		if (inStep) applied = prompt;
	}

	// A ready-made agent about tables names them in its job. The chosen ones come first, then the rest of the person's busiest tables
	let tableOptions = $derived.by(() => {
		const chosen = draft.tables ?? [];
		const keys = new Set(chosen.map(tableKey));
		return [...chosen, ...tables.filter((t) => !keys.has(tableKey(t)))];
	});

	function chooseTables(keys: string[]) {
		const job = draft.tableJob;
		if (!job) return;
		const before = draft.tables ?? [];
		const next = keys
			.map((key) => tableOptions.find((t) => tableKey(t) === key))
			.filter((t): t is NonNullable<typeof t> => !!t)
			.map(({ source, provider, name }) => ({ source, provider, name }));
		// The job follows the tables until the person writes their own
		if (draft.prompt === tableJobPrompt(job, before) && next.length)
			rewrite(tableJobPrompt(job, next));
		draft.tables = next;
	}

	let runbooks = $state<KnowledgeSummary[]>([]);

	$effect(() => {
		if (autofocus) composer?.focus();
	});

	// The words that say what starts the agent: the problems watched for, or the alert's labels
	let words = $derived.by(() => {
		if (draft.when !== 'event') return '';
		if (draft.on.kind === 'plugin')
			return draft.on.events
				.map((e) => e.split('/').pop() ?? e)
				.join(' ')
				.replace(/_/g, ' ');
		if (draft.on.kind === 'alert')
			return draft.on.matchers
				.map((mt) => mt.value)
				.filter(Boolean)
				.join(' ');
		return '';
	});

	$effect(() => {
		const q = words.trim();
		runbooks = [];
		if (!q) return;
		const controller = new AbortController();
		listEntries(
			{ kinds: ['runbook'], q, sort: 'relevance', limit: RUNBOOK_LIMIT },
			controller.signal
		)
			.then((page) => (runbooks = page.entries))
			.catch(() => {});
		return () => controller.abort();
	});

	function reference(entry: KnowledgeSummary): string {
		return m.agents_runbook_reference({ name: entry.name });
	}

	function toggleRunbook(entry: KnowledgeSummary) {
		const line = reference(entry);
		rewrite(
			draft.prompt.includes(line)
				? draft.prompt
						.replace(line, '')
						.replace(/\n{3,}/g, '\n\n')
						.trim()
				: [draft.prompt.trim(), line].filter(Boolean).join('\n\n')
		);
	}

	function update() {
		if (changed && !updating) onupdate?.();
	}
</script>

<div class="mm-stack" style="--mm-gap: var(--space-3)">
	<mm-composer
		bind:this={composer}
		class:fixed={!onupdate}
		name="prompt"
		label={m.agents_part_what()}
		placeholder={m.agents_composer_placeholder()}
		submit-label={m.agents_prompt_update()}
		rows={4}
		value={draft.prompt}
		error={errors.prompt || error}
		loading={updating}
		onmm-input={(e: CustomEvent<MmValueDetail>) => {
			draft.prompt = e.detail.value;
			onedit?.();
		}}
		onmm-submit={update}
	></mm-composer>
	{#if draft.tableJob}
		<mm-multiselect
			label={m.agents_tables_label()}
			placeholder={m.agents_tables_placeholder()}
			help={m.agents_tables_help()}
			error={errors.tables ?? ''}
			value={(draft.tables ?? []).map(tableKey)}
			style="inline-size: min(32rem, 100%)"
			onmm-change={(e: CustomEvent<{ value: string[] }>) => chooseTables(e.detail.value)}
		>
			{#each tableOptions as table (tableKey(table))}
				<mm-option value={tableKey(table)} label={table.name} provider={table.provider}></mm-option>
			{/each}
		</mm-multiselect>
	{/if}
	{#if runbooks.length}
		<div class="mm-stack" style="--mm-gap: var(--space-2)">
			<span class="mm-label" id="agent-runbooks-label">{m.agents_runbooks_label()}</span>
			<div class="pills" role="group" aria-labelledby="agent-runbooks-label">
				{#each runbooks as entry (entry.asset_id)}
					<mm-filter-pill
						pressed={draft.prompt.includes(reference(entry))}
						onmm-change={() => toggleRunbook(entry)}
					>
						<mm-icon slot="start" name="menu-book" size={16} aria-hidden="true"
						></mm-icon>{entry.name}
					</mm-filter-pill>
				{/each}
			</div>
			<mm-text variant="caption" tone="secondary">{m.agents_runbooks_help()}</mm-text>
		</div>
	{/if}
</div>

<style>
	/* Where nothing can draft, the words are saved as they are and the box has no action */
	mm-composer.fixed::part(bar) {
		display: none;
	}
	.pills {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
</style>
