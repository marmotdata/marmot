<script lang="ts">
	import type { MmDialog } from '@marmotdata/elements/dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { getModelUsage, type ModelUsage, type UsageTotal } from '#lib/models/api.ts';
	import { costWords, lastMonths, monthBeside, monthName, tokenWords } from '#lib/models/usage.ts';

	// What models were used for in a month and what it cost, opened from the cost of any of them.

	const newest = () => lastMonths(1)[0];

	let dialog = $state<MmDialog>();
	let month = $state(newest());
	let usage = $state<ModelUsage | null>(null);
	let error = $state('');

	export function open() {
		void load(newest());
		dialog?.show();
	}

	async function load(which: string) {
		month = which;
		error = '';
		usage = null;
		try {
			const read = await getModelUsage(which, m.models_usage_error());
			if (which === month) usage = read;
		} catch (err) {
			if (which === month) error = err instanceof Error ? err.message : m.models_usage_error();
		}
	}

	const calls = (t: UsageTotal) =>
		m.models_usage_calls({ count: t.calls, formatted: formatNumber(t.calls) });
	const words = (t: UsageTotal) => [costWords(t), tokenWords(t)].filter(Boolean).join(' · ');

	const useNames: Record<string, () => string> = {
		chat: m.models_usage_use_chat,
		agent: m.models_usage_use_agent,
		draft: m.models_usage_use_draft,
		test: m.models_usage_use_test
	};

	let groups = $derived(
		usage
			? [
					{
						heading: m.models_usage_models(),
						// Tests of models that were never saved are under the kinds of work
						rows: usage.connections
							.filter((c) => c.connection_id)
							.map((c) => ({
								name: c.connected ? c.name : m.models_usage_removed({ name: c.name }),
								total: c
							}))
					},
					{
						heading: m.models_usage_kinds(),
						rows: usage.uses.map((u) => ({ name: useNames[u.use]?.() ?? u.use, total: u }))
					},
					{
						heading: m.models_usage_agents(),
						rows: [
							...usage.agents.map((a) => ({ name: a.name, total: a as UsageTotal })),
							...(usage.other_agents
								? [{ name: m.models_usage_other_agents(), total: usage.other_agents }]
								: [])
						]
					}
				]
					.map((g) => ({ ...g, rows: g.rows.filter((r) => r.total.calls > 0) }))
					.filter((g) => g.rows.length)
			: []
	);
</script>

<mm-dialog bind:this={dialog} heading={m.models_usage_heading()} size="md">
	<div class="mm-stack" style="--mm-gap: var(--space-5)">
		<div class="month">
			<mm-button
				variant="ghost"
				size="sm"
				icon="chevron-left"
				label={m.models_usage_month_before()}
				onclick={() => load(monthBeside(month, -1))}
			></mm-button>
			<strong aria-live="polite">{monthName(month)}</strong>
			<mm-button
				variant="ghost"
				size="sm"
				icon="chevron-right"
				label={m.models_usage_month_after()}
				disabled={month >= newest()}
				onclick={() => load(monthBeside(month, 1))}
			></mm-button>
		</div>
		{#if error}
			<mm-callout tone="danger" compact>
				{error}
				<mm-button slot="actions" size="sm" icon="refresh" onclick={() => load(month)}>
					{m.common_retry()}
				</mm-button>
			</mm-callout>
		{:else if !usage}
			<mm-skeleton></mm-skeleton>
		{:else if !usage.total.calls}
			<p class="mm-muted">{m.models_usage_none()}</p>
		{:else}
			<div>
				{#if costWords(usage.total)}
					<mm-heading level={3} variant="heading">{costWords(usage.total, true)}</mm-heading>
					<div class="mm-caption">{tokenWords(usage.total)} · {calls(usage.total)}</div>
				{:else}
					<mm-heading level={3} variant="heading">{tokenWords(usage.total)}</mm-heading>
					<div class="mm-caption">{calls(usage.total)}</div>
				{/if}
			</div>
			{#each groups as g (g.heading)}
				<div class="mm-stack" style="--mm-gap: var(--space-2)">
					<mm-heading level={4} variant="heading-sm">{g.heading}</mm-heading>
					<mm-description-list>
						{#each g.rows as r, i (i)}
							<mm-description term={r.name}>{words(r.total)}</mm-description>
						{/each}
					</mm-description-list>
				</div>
			{/each}
		{/if}
	</div>
	<mm-button slot="footer" data-close="cancel">{m.common_close()}</mm-button>
</mm-dialog>

<style>
	.month {
		display: flex;
		align-items: center;
		gap: var(--space-2);
	}
</style>
