<script lang="ts">
	import { onMount } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { getModelUsage, type ModelUsage, type UsageTotal } from '#lib/models/api.ts';
	import { costWords, lastMonths, monthName, tokenWords } from '#lib/models/usage.ts';

	// What models were used for in a month and what it cost: the total, and in a fold what it was made of.

	let { current }: { current: ModelUsage | null } = $props();

	const months = lastMonths(6);
	let month = $state(months[0]);
	let chosen = $state<ModelUsage | null>(null);
	let error = $state('');
	// The page keeps the current month for its list, so only another one is read here
	let usage = $derived(month === months[0] ? (current ?? chosen) : chosen);

	async function load(which: string) {
		error = '';
		chosen = null;
		try {
			const read = await getModelUsage(which, m.models_usage_error());
			if (which === month) chosen = read;
		} catch (err) {
			if (which === month) error = err instanceof Error ? err.message : m.models_usage_error();
		}
	}

	onMount(() => {
		if (!current) void load(month);
	});

	function choose(which: string) {
		month = which;
		if (which !== months[0] || !current) void load(which);
		else error = '';
	}

	const calls = (t: UsageTotal) =>
		m.models_usage_calls({ count: t.calls, formatted: formatNumber(t.calls) });
	const words = (t: UsageTotal) => [costWords(t), tokenWords(t), calls(t)].join(' · ');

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
						rows: usage.connections.map((c) => ({
							name: !c.connection_id
								? m.models_usage_unsaved()
								: c.connected
									? c.name
									: m.models_usage_removed({ name: c.name }),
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

<mm-section heading={m.models_usage_heading()} description={m.models_usage_intro()}>
	<div class="mm-stack" style="--mm-gap: var(--space-4); max-inline-size: 48rem">
		<mm-select
			label={m.models_usage_month()}
			value={month}
			onmm-change={(e: CustomEvent<{ value: string }>) => choose(e.detail.value)}
		>
			{#each months as value (value)}
				<mm-option {value} label={monthName(value)}></mm-option>
			{/each}
		</mm-select>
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
				<strong>{costWords(usage.total, true)}</strong>
				<div class="mm-caption">{tokenWords(usage.total)} · {calls(usage.total)}</div>
			</div>
			<mm-disclosure summary={m.models_usage_details()}>
				<div class="mm-stack" style="--mm-gap: var(--space-5)">
					{#each groups as g (g.heading)}
						<div class="mm-stack" style="--mm-gap: var(--space-2)">
							<mm-heading level={3} variant="heading-sm">{g.heading}</mm-heading>
							<mm-description-list>
								{#each g.rows as r, i (i)}
									<mm-description term={r.name}>{words(r.total)}</mm-description>
								{/each}
							</mm-description-list>
						</div>
					{/each}
				</div>
			</mm-disclosure>
		{/if}
	</div>
</mm-section>
