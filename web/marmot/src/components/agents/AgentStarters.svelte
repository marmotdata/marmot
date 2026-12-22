<script lang="ts">
	import '@marmotdata/elements/link.js';
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { listEventSources, listServedSources } from '#lib/agents/api.ts';
	import { blueprints, type Blueprint } from '#lib/agents/blueprints.ts';
	import {
		forgetReports,
		runnerSources,
		servedNames,
		type RunnerSource
	} from '#lib/agents/served.ts';
	import { popularTables } from '#lib/agents/tables.ts';
	import type { EventSource } from '#lib/agents/api.ts';
	import ReadyMadeAgents from './ReadyMadeAgents.svelte';

	// The ready-made agents New agent offers, read from the same set with the same rows, so the two pages never suggest different things. The set holds only what this instance has (a cluster, alerts, repositories, tables, pipelines). Choosing one opens New agent with every step filled, its tools included; nothing runs until it is saved.
	let {
		canAct,
		count
	}: { canAct: boolean; /** How many to show before Browse. */ count?: number } = $props();

	let offers = $state<Blueprint[]>([]);
	let loaded = $state(false);

	/** Each served source's plugin, by source name, for the logos. */
	function pluginsOf(
		listed: { name: string; plugin: string }[] | null,
		sources: EventSource[]
	): Record<string, string> {
		const plugins: Record<string, string> = {};
		for (const s of listed ?? []) if (s.plugin) plugins[s.name] = s.plugin;
		for (const s of sources)
			if (s.kind === 'plugin' && s.plugin)
				for (const i of s.instances) plugins[i.name] ??= s.plugin;
		return plugins;
	}

	onMount(async () => {
		const [tables, sources] = await Promise.all([
			popularTables().catch(() => []),
			listEventSources().catch(() => [] as EventSource[])
		]);
		let runners: RunnerSource[] = [];
		let plugins: Record<string, string> = {};
		if (canAct) {
			forgetReports();
			const listed = await listServedSources().catch(() => null);
			plugins = pluginsOf(listed, sources);
			runners = await runnerSources(
				servedNames(listed ? listed.map((s) => s.name) : null, sources)
			).catch(() => [] as RunnerSource[]);
		}
		offers = blueprints(sources, runners, tables, plugins);
		loaded = true;
	});
</script>

{#if loaded && offers.length}
	<div class="mm-stack" style="--mm-gap: var(--space-3)">
		<ReadyMadeAgents
			{offers}
			{count}
			href={(b) => `${resolve('/agents/new')}?blueprint=${encodeURIComponent(b.id)}`}
		/>
	</div>
{/if}
