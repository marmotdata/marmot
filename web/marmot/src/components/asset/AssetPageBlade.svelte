<script lang="ts">
	import { untrack } from 'svelte';
	import { fetchApi } from '#lib/api.ts';
	import type { Asset } from '#lib/assets/types.ts';
	import type { LineageNode, LineageResponse } from '#lib/lineage/types.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { zoneOf } from '#lib/mrn.ts';
	import { formatDateTime, formatRelativeTime } from '#lib/utils/index.ts';
	import AssetDescriptions from './AssetDescriptions.svelte';
	import AssetGlossaryTerms from './AssetGlossaryTerms.svelte';
	import { assetHref, providerKey } from './assetFormat';
	import AboutPanel from '#components/knowledge/AboutPanel.svelte';
	import AssetMark from '#components/asset/AssetMark.svelte';
	import {
		containedByType,
		edgeKind,
		flowNeighbourIds,
		isFlowEdge,
		keyNeighbourIds,
		PARTITION,
		partOfLink,
		tableOfPartition
	} from '#components/lineage/graph.ts';
	import { containedName, linkPartName } from '#lib/lineage/names.ts';

	// The asset page's blade: what decides whether the asset can be used, then what it means and where it flows; owners, tags and freshness live in the page header so they are not repeated here.
	let {
		asset,
		collapsed = false,
		inPage = false,
		oncollapse
	}: {
		asset: Asset;
		collapsed?: boolean;
		/** Stands in the page instead of beside it, so there is nothing to fold away or resize. */
		inPage?: boolean;
		oncollapse?: (collapsed: boolean) => void;
	} = $props();

	let blade = $state<HTMLElement>();
	// Turning a phone puts the panel beside the page, folded on some tabs, but never over a field somebody is typing in
	$effect.pre(() => {
		if (!inPage && blade?.contains(document.activeElement)) untrack(() => oncollapse?.(false));
	});

	interface LatestRun {
		status: string;
		start_time?: string;
		event_time: string;
	}

	const NEAREST_LIMIT = 5;

	let lineage = $state<LineageResponse | null>(null);
	let lineageError = $state(false);
	let latestRun = $state<LatestRun | null>(null);

	let isAgent = $derived((asset.type || '').toLowerCase() === 'agent');
	// Containment is structure, not flow: a repository's branches are what it holds, not where its data goes, so they are summarised under "What it contains" instead.
	let flowIds = $derived.by(() => {
		const edges = lineage?.edges ?? [];
		const keys = keyNeighbourIds(edges, asset.mrn);
		// Nothing flows along a key, which stands on its column in the Schema tab
		return flowNeighbourIds(edges, asset.mrn).difference(keys.to.union(keys.from));
	});
	let upstream = $derived(lineage?.nodes.filter((n) => n.depth < 0 && flowIds.has(n.id)) ?? []);
	let downstream = $derived(lineage?.nodes.filter((n) => n.depth > 0 && flowIds.has(n.id)) ?? []);
	// What deploys, exposes or runs it, or the other way round, opens the page, so there is lineage to look at though no data flows
	let placed = $derived(
		(lineage?.edges ?? []).some(
			(e) =>
				edgeKind(e.type) !== 'CONTAINS' &&
				!isFlowEdge(e) &&
				(e.source === asset.mrn || e.target === asset.mrn)
		)
	);
	let contained = $derived(containedByType(lineage, asset.mrn));
	let partitioned = $derived(contained.some((c) => c.type === PARTITION));
	let table = $derived(tableOfPartition(lineage, asset.mrn));
	let nearest = $derived([
		...(table ? [{ n: table, dir: '' }] : []),
		...upstream.slice(0, NEAREST_LIMIT).map((n) => ({ n, dir: m.asset_lineage_upstream() })),
		...downstream.slice(0, NEAREST_LIMIT).map((n) => ({ n, dir: m.asset_lineage_downstream() }))
	]);

	$effect(() => {
		const id = asset.id;
		lineage = null;
		lineageError = false;
		fetchApi(`/lineage/assets/${id}?depth=1`)
			.then(async (r) => {
				if (!r.ok) throw new Error(m.asset_lineage_load_error());
				lineage = await r.json();
			})
			.catch(() => (lineageError = true));
	});

	$effect(() => {
		const id = asset.id;
		latestRun = null;
		if (!asset.has_run_history) return;
		fetchApi(`/assets/run-history/${id}?limit=1&offset=0`)
			.then(async (r) => {
				if (!r.ok) return;
				const data = await r.json();
				latestRun = data.run_history?.[0] ?? null;
			})
			.catch(() => {});
	});

	function runWord(status: string): string {
		switch (status.toUpperCase()) {
			case 'COMPLETE':
				return m.asset_page_run_succeeded();
			case 'FAIL':
				return m.asset_page_run_failed();
			case 'RUNNING':
				return m.asset_page_run_running();
			default:
				return status;
		}
	}

	function nodeSecondary(n: LineageNode, dir: string): string {
		if (!dir) return m.asset_page_partition_of();
		if (n.asset?.is_stub) return `${dir} · ${m.asset_page_not_catalogued()}`;
		const type = n.asset?.type;
		const what =
			n.last_run_status === 'failed' && type
				? `${type}, ${m.asset_page_last_run_failed_hint()}`
				: type;
		const part = partOfLink(lineage, asset.mrn, n.id);
		const split = Math.max(n.partitions ?? 0, n.lowest_partitions ?? 0);
		let partitions = split ? containedName(split, PARTITION) : '';
		if (part) partitions = linkPartName(part);
		return [dir, what, partitions, n.asset ? zoneOf(n.asset) : ''].filter(Boolean).join(' · ');
	}

	function href(n: LineageNode): string | undefined {
		if (!n.asset || n.asset.is_stub) return undefined;
		return assetHref(n.asset);
	}
</script>

<mm-details-blade
	bind:this={blade}
	heading={isAgent ? m.asset_page_blade_agent_heading() : m.asset_page_blade_heading()}
	collapsible={!inPage}
	collapsed={collapsed && !inPage}
	resizable={!inPage}
	style:inline-size={inPage ? '100%' : undefined}
	style:margin-block-start={inPage ? 'var(--space-8)' : undefined}
	storage-key="marmot-asset-blade-width"
	onmm-collapse={(e: CustomEvent<{ collapsed: boolean }>) => oncollapse?.(e.detail.collapsed)}
>
	{#if latestRun || asset.last_sync_at}
		<mm-blade-section heading={m.asset_page_at_a_glance()}>
			<mm-description-list>
				{#if latestRun}
					<mm-description term={m.asset_page_last_run()}>
						{runWord(latestRun.status)} · {formatRelativeTime(
							latestRun.start_time || latestRun.event_time
						)}
					</mm-description>
				{/if}
				{#if asset.last_sync_at}
					<mm-description term={m.asset_page_last_synced()}>
						{formatRelativeTime(asset.last_sync_at)}
					</mm-description>
				{/if}
			</mm-description-list>
		</mm-blade-section>
	{/if}

	<AssetDescriptions {asset} showNotes={false} />

	<AssetGlossaryTerms {asset} />

	<AboutPanel assetId={asset.id} />

	<!-- With contents but no flows, "What it contains" says all there is, so an empty "Where it flows" would only add noise. -->
	{#if nearest.length > 0 || contained.length === 0 || placed}
		<mm-blade-section
			heading={isAgent ? m.asset_page_what_it_reads() : m.asset_page_where_it_flows()}
			flush={nearest.length > 0}
		>
			{#if nearest.length > 0 || placed}
				<mm-link slot="actions" href="?tab=lineage">{m.asset_page_open_lineage()}</mm-link>
			{/if}
			{#if nearest.length > 0}
				<mm-list dense aria-label={m.asset_page_nearest_lineage()}>
					{#each nearest as { n, dir } (n.id)}
						<mm-list-item href={href(n)} secondary={nodeSecondary(n, dir)}>
							<span slot="start" style="display: contents">
								<AssetMark asset={{ type: n.asset?.type, provider: providerKey(n.asset) }} />
							</span>
							{n.asset?.name ?? n.id}
						</mm-list-item>
					{/each}
				</mm-list>
			{:else if lineageError}
				<mm-text variant="dense" tone="secondary" block>{m.asset_lineage_load_error()}</mm-text>
			{:else if placed}
				<mm-text variant="dense" tone="secondary" block>{m.asset_page_no_flow()}</mm-text>
			{:else if lineage}
				<mm-text variant="dense" tone="secondary" block>{m.asset_page_no_lineage()}</mm-text>
			{:else}
				<mm-skeleton count={3}></mm-skeleton>
			{/if}
		</mm-blade-section>
	{/if}

	{#if contained.length > 0}
		<mm-blade-section heading={m.asset_page_contains()}>
			<!-- Partitions are listed in the Contents tab. Search has no filter for an asset's children, so other counts lead to the lineage canvas with structure drawn. -->
			<mm-link
				slot="actions"
				href={partitioned ? '?tab=contents#contents' : '?tab=lineage&structure=on'}
			>
				{partitioned ? m.asset_page_open_contents() : m.asset_page_contains_show()}
			</mm-link>
			<mm-text variant="dense" block>
				{contained.map((c) => containedName(c.count, c.type)).join(' · ')}
			</mm-text>
		</mm-blade-section>
	{/if}

	<mm-blade-section heading={m.asset_page_more_details()} collapsible>
		<mm-description-list>
			{#if asset.created_by}
				<mm-description term={m.asset_page_created_by()}>{asset.created_by}</mm-description>
			{/if}
			<mm-description term={m.asset_page_created()}>
				{asset.created_at ? formatDateTime(asset.created_at) : m.common_unknown()}
			</mm-description>
			<mm-description term={m.asset_page_updated()}>
				{asset.updated_at ? formatDateTime(asset.updated_at) : m.common_unknown()}
			</mm-description>
			{#if asset.parent_mrn}
				<mm-description term={m.asset_page_parent()} mono>{asset.parent_mrn}</mm-description>
			{/if}
		</mm-description-list>
	</mm-blade-section>
</mm-details-blade>
