<script lang="ts">
	import '@marmotdata/elements/combobox.js';
	import { untrack } from 'svelte';
	import type { MmCheckedDetail } from '@marmotdata/elements/classes/checkbox.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { RISK_DESTRUCTIVE, approvalChoices, lookupAction } from '#lib/agents/tools.ts';
	import type { DraftBinding, DraftErrors } from '#lib/agents/draft.ts';
	import { bySource, readLabel, targetWords } from '#lib/agents/review.ts';
	import { sourceReport, type RunnerSource } from '#lib/agents/served.ts';
	import type { ActionSpec, SourceActions } from '#lib/agents/api.ts';
	import ApproversField from './ApproversField.svelte';
	import BindingLimits from './BindingLimits.svelte';
	import ConnectSourceNote from './ConnectSourceNote.svelte';

	// What a drafted agent may use, compactly. Each change is one row (where it lands, how many people approve it, whether it can be undone) with its limits folded beneath; reads are one row per source listing what it reads. One search adds more from every source at once.
	let {
		bindings = $bindable(),
		runners,
		plugins,
		alertStarted,
		errors,
		show
	}: {
		bindings: DraftBinding[];
		/** Served sources whose tools run somewhere, with what they report. */
		runners: RunnerSource[];
		/** Each source's plugin, for its logo. */
		plugins: Record<string, string>;
		/** A cluster problem or an alert starts the agent, so a change can be held to its target or not. */
		alertStarted: boolean;
		errors: DraftErrors;
		/** Which list to show: what it reads, or what it may change. */
		show: 'reads' | 'changes';
	} = $props();

	let extra = $state<Record<string, SourceActions | null | 'error' | 'loading'>>({});
	let picker = $state<HTMLElement & { value: string }>();

	let indexed = $derived(bindings.map((binding, index) => ({ binding, index })));
	let writes = $derived(indexed.filter(({ binding }) => binding.risk > 0));
	let reads = $derived(
		bySource(
			indexed
				.filter(({ binding }) => binding.risk === 0)
				.map((x) => ({ ...x, source: x.binding.source }))
		)
	);

	// A bound source no runner listed here (a draft can name one the person may act on without seeing ingestion) is read on its own
	$effect(() => {
		const missing = [...new Set(bindings.map((b) => b.source))].filter(
			(name) => !runners.some((r) => r.source === name)
		);
		untrack(() => {
			for (const name of missing) {
				if (name in extra) continue;
				extra[name] = 'loading';
				sourceReport(name)
					.then((r) => (extra[name] = r))
					.catch(() => (extra[name] = 'error'));
			}
		});
	});

	function reportFor(source: string): SourceActions | null {
		const known = runners.find((r) => r.source === source)?.report ?? extra[source];
		return typeof known === 'object' ? known : null;
	}

	function specFor(binding: DraftBinding): ActionSpec | undefined {
		return lookupAction(reportFor(binding.source)?.report, binding.action).spec;
	}

	/** The count shown: no approval only where it is allowed, otherwise at least the least. */
	function shownApprovals(binding: DraftBinding, least: number): number {
		return least === 0 ? binding.approvals : Math.max(binding.approvals, least);
	}

	function approversFor(binding: DraftBinding): string[] {
		return lookupAction(reportFor(binding.source)?.report, binding.action).rule?.approvers ?? [];
	}

	function pluginOf(binding: DraftBinding): string {
		return binding.plugin || plugins[binding.source] || '';
	}

	/** Whether a tool has anything to limit: lists of free strings cannot be held to a value. */
	function limitable(spec: ActionSpec | undefined): boolean {
		return !!spec?.params?.some((p) => p.type !== 'string_list');
	}

	function keyOf(source: string, action: string): string {
		return `${encodeURIComponent(source)}/${action}`;
	}

	// Every allowed tool of this list on every source, not yet bound; one that is switched off can be chosen and says so
	let choices = $derived(
		runners
			.map((r) => {
				const specs = (r.report.report?.manifest ?? []).filter(
					(spec) =>
						spec.risk > 0 === (show === 'changes') &&
						spec.allowed &&
						!bindings.some((b) => b.source === r.source && b.action === spec.name)
				);
				return { source: r.source, specs };
			})
			.filter((group) => group.specs.length)
	);

	function add(value: string) {
		for (const group of choices) {
			const spec = group.specs.find((s) => keyOf(group.source, s.name) === value);
			if (!spec) continue;
			bindings = [
				...bindings,
				{
					source: group.source,
					action: spec.name,
					approvals: spec.risk > 0 ? Math.max(1, spec.approvals) : 0,
					approvers: [],
					anyTarget: false,
					params: {},
					risk: spec.risk,
					reversibility: spec.reversibility,
					title: spec.title ?? '',
					plugin: plugins[group.source]
				}
			];
		}
		if (picker) picker.value = '';
	}

	function remove(binding: DraftBinding) {
		bindings = bindings.filter((b) => b !== binding);
	}

	function secondLine(binding: DraftBinding): string {
		const report = reportFor(binding.source);
		const parts = [binding.source];
		if (binding.reason) parts.push(binding.reason);
		const approvers = approversFor(binding);
		if (approvers.length) parts.push(m.agents_bind_approved_by({ names: approvers.join(', ') }));
		if (report && !report.connected) parts.push(m.agents_alert_runner_offline());
		return parts.join(' · ');
	}
</script>

{#snippet logo(binding: DraftBinding)}
	{#if pluginOf(binding)}
		<mm-provider-logo provider={pluginOf(binding)} size="20" decorative></mm-provider-logo>
	{:else}
		<mm-icon name="extension" size={20} aria-hidden="true"></mm-icon>
	{/if}
{/snippet}

<div class="mm-stack" style="--mm-gap: var(--space-4)">
	{#if show === 'changes' && !writes.length}
		<mm-text variant="dense" tone="secondary" block>{m.agents_tools_no_writes()}</mm-text>
	{/if}
	{#if writes.length && show === 'changes'}
		<div class="group">
			<ul class="rows">
				{#each writes as { binding, index } (`${binding.source}/${binding.action}`)}
					{@const spec = specFor(binding)}
					{@const title = binding.title || spec?.title || binding.action}
					{@const target = targetWords(binding)}
					<li class="row">
						<div class="line">
							{@render logo(binding)}
							<span class="what">
								<span class="title">{title}</span>
								{#if target}<span class="target">{target}</span>{/if}
							</span>
							<span class="tags">
								{#if binding.risk >= RISK_DESTRUCTIVE}
									<mm-status-pill status="danger" icon="warning">
										{m.agents_tag_destructive()}
									</mm-status-pill>
								{/if}
								{#if binding.reversibility === 'reversible'}
									<mm-tag>{m.agents_tag_undo()}</mm-tag>
								{:else if binding.reversibility === 'self_healing'}
									<mm-tag>{m.agents_tag_recovers()}</mm-tag>
								{/if}
							</span>
							{#if spec}
								{@const least = spec.approvals}
								<mm-select
									class="approvals"
									label={m.agents_bind_approvals_for({ action: title })}
									hide-label
									value={String(shownApprovals(binding, least))}
									onmm-change={(e: CustomEvent<MmValueDetail>) =>
										(bindings[index].approvals = Number(e.detail.value))}
								>
									{#each approvalChoices(least) as n (n)}
										<mm-option
											value={String(n)}
											label={n === 0
												? m.agents_approvals_none()
												: m.agents_approvals_count({
														count: n,
														formatted: formatNumber(n)
													})}
										></mm-option>
									{/each}
								</mm-select>
							{/if}
							<mm-button
								size="sm"
								variant="ghost"
								icon="close"
								icon-only
								label={m.agents_bind_remove_label({ action: title })}
								onclick={() => remove(binding)}
							></mm-button>
						</div>
						<p class="why">{secondLine(binding)}</p>
						{#if spec}
							<div class="approvers">
								<ApproversField
									bind:approvers={bindings[index].approvers}
									label={shownApprovals(binding, spec.approvals) === 0
										? m.agents_approvers_label_fallback()
										: m.agents_approvers_label()}
									error={errors[`actions.${index}.approvers`] ?? ''}
								/>
							</div>
						{:else if errors[`actions.${index}.approvers`]}
							<span class="mm-help mm-help--error">{errors[`actions.${index}.approvers`]}</span>
						{/if}
						{#if errors[`actions.${index}`]}
							<span class="mm-help mm-help--error">{errors[`actions.${index}`]}</span>
						{/if}
						{#if extra[binding.source] === 'error'}
							<span class="mm-help mm-help--error">{m.agents_alert_report_error()}</span>
						{:else if reportFor(binding.source) && !spec}
							<span class="mm-help mm-help--error">{m.agents_bind_missing()}</span>
						{/if}
						{#if spec && (limitable(spec) || alertStarted)}
							<BindingLimits
								bind:binding={bindings[index]}
								{spec}
								{index}
								{errors}
								summary={m.agents_perm_limits()}
							>
								{#if alertStarted}
									<mm-checkbox
										label={m.agents_bind_any_target()}
										description={m.agents_bind_any_target_help()}
										checked={binding.anyTarget}
										onmm-change={(e: CustomEvent<MmCheckedDetail>) =>
											(bindings[index].anyTarget = e.detail.checked)}
									></mm-checkbox>
								{/if}
							</BindingLimits>
						{/if}
					</li>
				{/each}
			</ul>
		</div>
	{/if}

	{#if show === 'reads'}
		<div class="group">
			{#if reads.length}
				<ul class="rows">
					{#each reads as { source, items } (source)}
						{@const withLimits = items.filter(({ binding }) => limitable(specFor(binding)))}
						<li class="row">
							<div class="line">
								{@render logo(items[0].binding)}
								<span class="title">{source}</span>
								<ul class="chips" role="list">
									{#each items as { binding } (binding.action)}
										<li>
											<mm-tag removable onmm-remove={() => remove(binding)}>
												{readLabel(binding)}
											</mm-tag>
										</li>
									{/each}
								</ul>
							</div>
							{#if extra[source] === 'error'}
								<span class="mm-help mm-help--error">{m.agents_alert_report_error()}</span>
							{:else if reportFor(source) && items.some(({ binding }) => !specFor(binding))}
								<span class="mm-help mm-help--error">{m.agents_bind_missing()}</span>
							{/if}
							{#each items.filter(({ index }) => errors[`actions.${index}`]) as { binding, index } (binding.action)}
								<span class="mm-help mm-help--error">
									{readLabel(binding)}: {errors[`actions.${index}`]}
								</span>
							{/each}
							{#if withLimits.length}
								<mm-disclosure summary={m.agents_perm_limits()}>
									<div class="mm-stack" style="--mm-gap: var(--space-5)">
										<mm-text variant="caption" tone="secondary" block>
											{m.agents_bind_narrow_help()}
										</mm-text>
										{#each withLimits as { binding, index } (binding.action)}
											{@const spec = specFor(binding)}
											{#if spec}
												<mm-fieldset label={readLabel(binding)}>
													<div class="mm-stack" style="--mm-gap: var(--space-3)">
														<BindingLimits
															bind:binding={bindings[index]}
															{spec}
															{index}
															{errors}
															bare
														/>
													</div>
												</mm-fieldset>
											{/if}
										{/each}
									</div>
								</mm-disclosure>
							{/if}
						</li>
					{/each}
				</ul>
			{:else}
				<mm-text variant="dense" tone="secondary" block>{m.agents_tools_no_reads()}</mm-text>
			{/if}
		</div>
	{/if}

	{#if choices.length}
		<mm-combobox
			bind:this={picker}
			label={show === 'reads' ? m.agents_tools_add_read() : m.agents_tools_add_write()}
			placeholder={m.agents_tools_search()}
			style="inline-size: min(28rem, 100%)"
			onmm-change={(e: CustomEvent<MmValueDetail>) => add(e.detail.value)}
		>
			{#each choices as group (group.source)}
				<mm-option-group label={group.source}>
					{#each group.specs as spec (spec.name)}
						<mm-option
							value={keyOf(group.source, spec.name)}
							label={spec.title || spec.name}
							description={spec.description ?? ''}
							meta={spec.switched_on === false
								? m.agents_switched_off()
								: spec.risk >= RISK_DESTRUCTIVE
									? m.agents_tag_destructive()
									: spec.risk > 0
										? m.agents_tag_changes()
										: ''}
						></mm-option>
					{/each}
				</mm-option-group>
			{/each}
		</mm-combobox>
	{:else if !runners.length && !bindings.length}
		<ConnectSourceNote />
	{/if}
</div>

<style>
	.group {
		display: grid;
		gap: var(--space-1);
	}
	/* Rows under hairlines, never boxed */
	.rows {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.row {
		display: grid;
		gap: var(--space-1);
		padding-block: var(--space-3);
		border-block-start: 1px solid var(--mm-rule);
	}
	.row:last-child {
		border-block-end: 1px solid var(--mm-rule);
	}
	.line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-3);
		min-block-size: 32px;
	}
	.what {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-2);
		min-width: 0;
	}
	.title {
		color: var(--mm-text);
		font: var(--text-body-strong);
	}
	.target {
		color: var(--mm-text);
	}
	.tags {
		display: inline-flex;
		flex-wrap: wrap;
		gap: var(--space-1);
		flex: 1;
	}
	.approvals {
		inline-size: 9.5rem;
	}
	.approvers {
		padding-inline-start: calc(var(--space-5) + var(--space-3));
		max-inline-size: 28rem;
	}
	.why {
		margin: 0;
		padding-inline-start: calc(var(--space-5) + var(--space-3));
		color: var(--mm-text-2);
		font: var(--text-caption);
	}
	.chips {
		display: flex;
		flex: 1;
		flex-wrap: wrap;
		gap: var(--space-1);
		margin: 0;
		padding: 0;
		list-style: none;
	}
</style>
