<script lang="ts">
	import {
		neighbours,
		type AssetLink,
		type AssetLinks,
		type LinkPlace,
		type LinkedAsset,
		type Neighbour
	} from '#lib/assets/links.ts';
	import { getAssetLinks, sayPlace } from '#lib/assets/linksApi.ts';
	import type { Asset } from '#lib/assets/types.ts';
	import type { LineageEdge } from '#lib/lineage/types.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { toasts } from '#lib/stores/toast.ts';
	import { formatRelativeTime } from '#lib/utils/index.ts';
	import AssetMark from './AssetMark.svelte';
	import { assetHref } from './assetFormat.ts';

	// The few lines that open an asset's page: what it is to its neighbours, in other systems first. An asset with nothing but data flowing through it has none.
	let {
		asset,
		edges,
		assets
	}: {
		asset: Asset;
		/** The lineage one step around the asset. */
		edges: Pick<LineageEdge, 'source' | 'target' | 'type'>[];
		assets: Asset[];
	} = $props();

	const PER_LINE = 3;

	let links = $state<AssetLinks | null>(null);
	let saving = $state('');

	$effect(() => {
		const id = asset.id;
		links = null;
		getAssetLinks(id)
			.then((l) => {
				if (asset.id === id) links = l;
			})
			.catch(() => {});
	});

	const WORDS: Record<string, () => string> = {
		'>served_by': m.asset_link_served_by,
		'<served_by': m.asset_link_serves,
		'>watches': m.asset_link_watches,
		'<watches': m.asset_link_watched_by,
		'>deployed_from': m.asset_link_deployed_from,
		'<deployed_from': m.asset_link_deploys,
		'>runs': m.asset_link_runs,
		'<runs': m.asset_link_run_by,
		'>built_from': m.asset_link_built_from,
		'<built_from': m.asset_link_builds,
		'>reached_at': m.asset_link_reached_at,
		'<reached_at': m.asset_link_reaches,
		'>same_as': m.asset_link_same_as,
		'<same_as': m.asset_link_same_as,
		'>stored_on': m.asset_link_stored_on,
		'<stored_on': m.asset_link_stores,
		'>links_to': m.asset_link_links_to,
		'<links_to': m.asset_link_linked_from,
		'>EXPOSES': m.asset_link_exposes,
		'<EXPOSES': m.asset_link_exposed_by,
		'>DEPLOYS': m.asset_link_deploys,
		'<DEPLOYS': m.asset_link_deployed_by,
		'>RUNS': m.asset_link_runs,
		'<RUNS': m.asset_link_run_by,
		'<CONTAINS': m.asset_link_inside
	};
	const EVIDENCE: Record<string, () => string> = {
		address: m.asset_link_by_address,
		setting: m.asset_link_by_setting,
		query: m.asset_link_by_query,
		inventory: m.asset_link_by_inventory,
		record: m.asset_link_by_record,
		label: m.asset_link_by_label,
		contents: m.asset_link_by_contents
	};

	let lines = $derived.by(() => {
		const out: { word: string; all: Neighbour[] }[] = [];
		for (const n of neighbours(asset.mrn, links?.links ?? [], edges, assets as LinkedAsset[])) {
			const word = WORDS[n.how]?.();
			if (!word) continue;
			const line = out.find((l) => l.word === word);
			if (line) line.all.push(n);
			else out.push({ word, all: [n] });
		}
		return out;
	});
	let doubts = $derived(links?.doubts ?? []);
	let places = $derived(links?.places ?? []);
	let said = $derived(links?.said);

	// When both ends were read lately, as they are while their pipelines run, the day says nothing.
	const LATELY = 2 * 86_400_000;

	function why(l: AssetLink): string {
		const by = EVIDENCE[l.evidence]?.() ?? '';
		const read = m.asset_link_read({ when: formatRelativeTime(l.seen_at) });
		return [
			l.identifier ? `${by} ${l.identifier}` : by,
			Date.now() - Date.parse(l.seen_at) > LATELY ? read : ''
		]
			.filter(Boolean)
			.join(' · ');
	}

	function notLinked(d: NonNullable<AssetLinks['doubts']>[number]): string {
		const identifier = d.identifier;
		if (d.unnamed?.length) return m.asset_link_unnamed({ identifier, names: d.unnamed.join(', ') });
		return d.shared_mrn
			? m.asset_link_shared_mrn({ identifier })
			: m.asset_link_several_answer({ identifier });
	}

	function placeName(p: LinkPlace): string {
		const names = p.pipelines.join(', ');
		return p.sent ? m.asset_link_place_sent({ names }) : m.asset_link_place({ names });
	}

	function whoSaid(p: LinkPlace): string {
		const when = p.said_at ? formatRelativeTime(p.said_at) : '';
		return p.said_by
			? m.asset_link_place_said_by({ name: p.said_by, when })
			: m.asset_link_place_said({ when });
	}

	async function place(scope: string) {
		const id = asset.id;
		saving = scope || 'none';
		try {
			const now = await sayPlace(id, scope);
			if (asset.id === id) links = now;
		} catch {
			toasts.error(m.asset_link_place_error());
		} finally {
			saving = '';
		}
	}
</script>

{#snippet end(a: LinkedAsset)}
	<span class="end">
		<AssetMark asset={a} size={16} />
		<mm-link href={assetHref(a)} quiet>{a.name}</mm-link>
		<mm-text variant="caption" tone="secondary">{a.type}</mm-text>
	</span>
{/snippet}

{#if lines.length > 0 || doubts.length > 0 || places.length > 0 || said}
	<mm-description-list>
		{#each lines as { word, all } (word)}
			<mm-description term={word}>
				<div class="ends">
					{#each all.slice(0, PER_LINE) as n (n.asset.id)}
						<div>
							{@render end(n.asset)}
							{#if n.link}
								<mm-text variant="caption" tone="secondary" block>{why(n.link)}</mm-text>
							{/if}
						</div>
					{/each}
					{#if all.length > PER_LINE}
						<details>
							<summary>
								<mm-text variant="dense" tone="secondary">
									{m.asset_link_more({ count: all.length - PER_LINE })}
								</mm-text>
							</summary>
							<div class="ends">
								{#each all.slice(PER_LINE) as n (n.asset.id)}
									{@render end(n.asset)}
								{/each}
							</div>
						</details>
					{/if}
				</div>
			</mm-description>
		{/each}
		{#each doubts as d (d.identifier)}
			<mm-description term={m.asset_link_not_linked()}>
				<div class="ends">
					<mm-text variant="dense">
						{notLinked(d)}
					</mm-text>
					{#each d.answers as answer (answer.asset.id)}
						<div>
							{@render end(answer.asset)}
							<mm-text variant="caption" tone="secondary" block>
								{m.asset_link_from_pipelines({ names: answer.pipelines.join(', ') })}
							</mm-text>
						</div>
					{/each}
				</div>
			</mm-description>
		{/each}
		{#if said}
			<mm-description term={m.asset_link_source_runs_in()}>
				<span class="end">
					{placeName(said)}
					<mm-button
						size="sm"
						variant="ghost"
						loading={saving === 'none'}
						onclick={() => place('')}
					>
						{m.asset_link_place_take_back()}
					</mm-button>
				</span>
				<mm-text variant="caption" tone="secondary" block>{whoSaid(said)}</mm-text>
			</mm-description>
		{:else if places.length > 0}
			<mm-description term={m.asset_link_source_runs_in()}>
				<div class="ends">
					<mm-text variant="dense">{m.asset_link_not_placed()}</mm-text>
					<div class="mm-cluster" style="--mm-gap: var(--space-2)">
						{#each places as p (p.scope)}
							<mm-button
								size="sm"
								variant="secondary"
								loading={saving === p.scope}
								disabled={saving !== ''}
								onclick={() => place(p.scope)}
							>
								{placeName(p)}
							</mm-button>
						{/each}
					</div>
				</div>
			</mm-description>
		{/if}
	</mm-description-list>
{/if}

<style>
	.ends {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
	}
	.end {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	summary {
		cursor: pointer;
	}
</style>
