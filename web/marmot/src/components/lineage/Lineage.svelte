<script lang="ts">
	import { mrnShortName } from '#lib/mrn.ts';
	import '@marmotdata/elements/lineage-canvas.js';
	import type {
		MmLineageCanvas,
		MmLineageActivateDetail,
		MmLineageAddDetail,
		MmLineageEdgeActivateDetail,
		MmLineageEdgeDeleteDetail,
		MmLineageFullscreenDetail,
		MmLineageOptionsDetail,
		MmLineageSelectDetail
	} from '@marmotdata/elements/classes/lineage-canvas.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { onMount, untrack } from 'svelte';
	import { SvelteSet } from 'svelte/reactivity';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { fetchApi } from '#lib/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { formatNumber } from '#lib/utils/format.ts';
	import { BladeSlot } from '#lib/mm/index.ts';
	import type { Asset } from '#lib/assets/types.ts';
	import type { LineageResponse } from '#lib/lineage/types.ts';
	import { containedName } from '#lib/lineage/names.ts';
	import {
		buildGraph,
		edgeKind,
		flowNeighbourCount,
		isGroupId,
		linksOfLine,
		oneRelationPerPair,
		partOfLink
	} from './graph';
	import LineageNodeBlade from './LineageNodeBlade.svelte';
	import AddLineageDialog from './AddLineageDialog.svelte';

	let { currentAsset }: { currentAsset: Asset } = $props();

	const canManageAssets = $derived(auth.hasPermission('assets', 'manage'));
	const isAgentAsset = $derived(currentAsset.type?.toLowerCase() === 'agent');
	const currentId = $derived(currentAsset.mrn || currentAsset.id);

	let canvas = $state<MmLineageCanvas | null>(null);
	let lineageData = $state<LineageResponse | null>(null);
	let loading = $state(true);
	let error = $state('');
	let depth = $state(10);
	let fetchedDepth = 0;
	// Observed edges (what agents looked up or queried) start on, so the graph shows every edge it has. Once the viewer flips the toggle, their choice is remembered in this browser, except on an agent, whose lineage is mostly observed and always opens with it shown.
	const OBSERVED_KEY = 'marmot.lineage.show-observed';
	let showObserved = $state(true);
	// Containment (a repository holds its branches) moves no data, so it starts hidden when the asset has data flows to show, and shown when containment is all it has, so the canvas never opens empty. Once the viewer flips the toggle, their choice is remembered in this browser and wins.
	const STRUCTURE_KEY = 'marmot.lineage.show-structure';
	let chosenStructure = $state<boolean | null>(readToggle(STRUCTURE_KEY));
	let hasFlows = $derived(
		!lineageData || flowNeighbourCount(lineageData.edges ?? [], currentId) > 0
	);
	// A link made to show what an asset contains (the blade's Contains section) asks for structure with ?structure=on, for that visit only.
	let linkedStructure = $state(false);
	let showStructure = $derived(linkedStructure || (chosenStructure ?? !hasFlows));
	let selectedId = $state('');
	let full = $state(false);
	let addOpen = $state(false);
	let addDirection = $state<'upstream' | 'downstream'>('upstream');
	let addNodeId = $state('');
	const expandedGroups = new SvelteSet<string>();
	let refetchTimer: ReturnType<typeof setTimeout> | undefined;
	let fetchSeq = 0;

	function readToggle(key: string): boolean | null {
		try {
			const saved = typeof window === 'undefined' ? null : localStorage.getItem(key);
			return saved === null ? null : saved === '1';
		} catch {
			return null;
		}
	}

	function rememberToggle(key: string, on: boolean) {
		try {
			localStorage.setItem(key, on ? '1' : '0');
		} catch {
			// A private window or blocked storage only loses the remembered toggle
		}
	}

	async function fetchLineage() {
		const mine = ++fetchSeq;
		const asked = depth;
		loading = true;
		error = '';
		try {
			const res = await fetchApi(
				`/lineage/assets/${encodeURIComponent(currentAsset.id)}?depth=${asked}`
			);
			if (!res.ok) throw new Error(m.lineage_fetch_error());
			const data: LineageResponse = await res.json();
			if (mine !== fetchSeq) return;
			lineageData = data;
			fetchedDepth = asked;
		} catch (err) {
			if (mine !== fetchSeq) return;
			console.error('Error fetching lineage:', err);
			error = m.lineage_fetch_error();
			// With a graph already drawn the canvas keeps it, so the failed refresh is reported on its own.
			if (lineageData) toasts.error(error);
		} finally {
			if (mine === fetchSeq) loading = false;
		}
	}

	$effect(() => {
		void currentAsset.id;
		untrack(() => {
			lineageData = null;
			selectedId = '';
			fetchedDepth = 0;
			expandedGroups.clear();
			showObserved = isAgentAsset || (readToggle(OBSERVED_KEY) ?? true);
			linkedStructure = page.url.searchParams.get('structure') === 'on';
			fetchLineage();
		});
	});

	onMount(() => {
		full = page.url.searchParams.get('view') === 'full';
		return () => clearTimeout(refetchTimer);
	});

	// On the tab the canvas runs from where it starts down to the bottom of the window (with the page scrolled to the top), so the graph gets the room below it without the page scrolling.
	let body = $state<HTMLDivElement>();
	let fillHeight = $state(0);
	function measure() {
		if (!body) return;
		let scroller: HTMLElement | null = body.parentElement;
		while (scroller && !/(auto|scroll)/.test(getComputedStyle(scroller).overflowY))
			scroller = scroller.parentElement;
		const scrolled = scroller ? scroller.scrollTop : window.scrollY;
		const top = body.getBoundingClientRect().top + scrolled;
		const viewport = scroller ? scroller.getBoundingClientRect().bottom : window.innerHeight;
		// Leaves the page's bottom gutter (space-8) below the canvas.
		fillHeight = Math.round(viewport - top - 32);
	}
	$effect(() => {
		if (!body) return;
		measure();
		window.addEventListener('resize', measure);
		return () => window.removeEventListener('resize', measure);
	});

	// Selecting a job that moved columns draws its column edges and traces the first, so the columns of the tables either side open up on the canvas. Choosing anything else puts the job back.
	let tracedJob = $derived(
		selectedId &&
			(lineageData?.edges ?? []).some((e) => e.job_mrn === selectedId && e.column_lineage?.length)
			? selectedId
			: ''
	);
	let graph = $derived(
		buildGraph(lineageData, currentAsset, {
			groupNeighbours: isAgentAsset,
			groupContained: showStructure,
			expanded: expandedGroups,
			groupName: (count, type) => m.lineage_cluster_asset_count({ count, type }),
			containedGroupName: containedName,
			tracedJob
		})
	);

	// The canvas takes its graph as a property only, so it is handed over directly rather than through an attribute.
	$effect(() => {
		if (canvas) canvas.graph = graph;
	});

	function nameOf(id: string): string {
		return lineageData?.nodes.find((n) => n.id === id)?.asset?.name || mrnShortName(id) || id;
	}

	let selectedNode = $derived.by(() => {
		if (!selectedId || selectedId === currentId || isGroupId(selectedId)) return null;
		const n = lineageData?.nodes.find((x) => x.id === selectedId);
		return n && !n.asset?.is_stub ? n : null;
	});

	let selectedEdges = $derived(
		selectedNode
			? (lineageData?.edges ?? []).filter(
					(e) =>
						(e.source === selectedNode.id && e.target === currentId) ||
						(e.target === selectedNode.id && e.source === currentId)
				)
			: []
	);

	// For a job, the column mappings it made between the assets it read and wrote, which the canvas draws through the job rather than as their own edge.
	let selectedColumnEdges = $derived(
		selectedNode
			? (lineageData?.edges ?? []).filter(
					(e) =>
						e.column_lineage?.length &&
						(e.job_mrn === selectedNode.id ||
							(e.source === selectedNode.id && e.target === currentId) ||
							(e.target === selectedNode.id && e.source === currentId))
				)
			: []
	);

	let tracing = false;
	$effect(() => {
		const job = tracedJob;
		const target = canvas;
		if (!target) return;
		if (!job) {
			if (tracing) target.clearColumnTrace();
			tracing = false;
			return;
		}
		const first = (lineageData?.edges ?? []).find(
			(e) => e.job_mrn === job && e.column_lineage?.length
		);
		if (!first) return;
		// The canvas lays the new edges out on its next frames, so wait for the edge before tracing it.
		let tries = 0;
		const attempt = () => {
			if (target.traceColumns(first.source, first.target)) {
				tracing = true;
			} else if (++tries < 20) {
				requestAnimationFrame(attempt);
			}
		};
		requestAnimationFrame(attempt);
	});

	function isJob(id: string): boolean {
		return lineageData?.edges.some((e) => e.job_mrn === id) ?? false;
	}

	// An edge that carries column mappings traces them on the canvas. Any other edge opens what it connects: the job it runs into or out of, or the asset at its far end.
	function onEdgeActivate(e: CustomEvent<MmLineageEdgeActivateDetail>) {
		if (e.detail.columns?.length) return;
		const { source, target } = e.detail;
		const pick = isJob(source)
			? source
			: isJob(target)
				? target
				: source === currentId
					? target
					: source;
		if (!pick || pick === currentId || isGroupId(pick)) return;
		selectedId = pick;
		if (canvas) canvas.selected = pick;
	}

	let caption = $derived.by(() => {
		if (error && !lineageData) return m.lineage_caption_not_loaded();
		if (!lineageData) return '';
		const assets = Math.max(lineageData.nodes.length, 1);
		const links = oneRelationPerPair(lineageData.edges).length;
		return [
			m.lineage_caption_assets({ count: assets, formatted: formatNumber(assets) }),
			m.lineage_caption_edges({
				count: links,
				formatted: formatNumber(links)
			}),
			m.lineage_caption_depth({ depth: formatNumber(depth) }),
			...(lineageData?.more_links ? [m.lineage_caption_links_left_out()] : [])
		].join(' · ');
	});

	function onSelect(e: CustomEvent<MmLineageSelectDetail>) {
		const id = e.detail.id ?? '';
		// Groups expand on activation; leaving them selected would offer to add lineage to something that is not an asset.
		if (id && isGroupId(id)) {
			if (canvas) canvas.selected = selectedId;
			return;
		}
		selectedId = id;
	}

	function onActivate(e: CustomEvent<MmLineageActivateDetail>) {
		const id = e.detail.id;
		if (isGroupId(id)) {
			if (expandedGroups.has(id)) expandedGroups.delete(id);
			else expandedGroups.add(id);
			return;
		}
		selectedId = id;
		if (canvas) canvas.selected = id;
	}

	function onOptions(e: CustomEvent<MmLineageOptionsDetail>) {
		depth = e.detail.depth;
		if (e.detail.showObserved !== showObserved) {
			showObserved = e.detail.showObserved;
			rememberToggle(OBSERVED_KEY, showObserved);
		}
		// The canvas reports options only for the viewer's own changes, so a changed Structure value is their choice to keep.
		if (e.detail.showStructure !== showStructure) {
			linkedStructure = false;
			chosenStructure = e.detail.showStructure;
			rememberToggle(STRUCTURE_KEY, e.detail.showStructure);
		}
		// The server cut the graph at the depth it was asked for, so a deeper view needs a new request.
		if (depth > fetchedDepth) {
			clearTimeout(refetchTimer);
			refetchTimer = setTimeout(fetchLineage, 300);
		}
	}

	function setFull(on: boolean) {
		full = on;
		const url = new URL(page.url.href);
		if (on) url.searchParams.set('view', 'full');
		else url.searchParams.delete('view');
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- the current page's own URL with only the view parameter changed
		goto(url, { state: page.state, shallow: true, replace: true });
	}

	function onFullscreen(e: CustomEvent<MmLineageFullscreenDetail>) {
		setFull(e.detail.fullscreen);
	}

	$effect(() => {
		if (!full) return;
		const onKey = (e: KeyboardEvent) => {
			if (e.key !== 'Escape' || e.defaultPrevented) return;
			// The canvas, menus and dialogs handle their own Escape first.
			const path = e.composedPath();
			if (
				path.some(
					(t) =>
						t instanceof HTMLElement &&
						/^MM-(LINEAGE-CANVAS|MENU|DIALOG|CONFIRM-DIALOG)$/.test(t.tagName)
				)
			)
				return;
			setFull(false);
		};
		document.addEventListener('keydown', onKey);
		return () => document.removeEventListener('keydown', onKey);
	});

	function onAddLineage(e: CustomEvent<MmLineageAddDetail>) {
		addNodeId = e.detail.id;
		addDirection = e.detail.direction;
		addOpen = true;
	}

	async function addLineage(mrn: string) {
		// Upstream means the picked asset feeds the selected one; downstream the other way round.
		const [source, target] = addDirection === 'upstream' ? [mrn, addNodeId] : [addNodeId, mrn];
		const res = await fetchApi('/lineage/direct', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({ source, target })
		});
		if (!res.ok) {
			const body = await res.json().catch(() => ({}));
			throw new Error(body.error || m.lineage_create_error());
		}
		toasts.success(m.lineage_added());
		await fetchLineage();
	}

	async function onEdgeDelete(e: CustomEvent<MmLineageEdgeDeleteDetail>) {
		const { source, target, kind } = e.detail;
		const stored = lineageData?.edges ?? [];
		const candidates = oneRelationPerPair(stored).filter(
			(x) => x.source === source && x.target === target
		);
		const edge = candidates.find((x) => edgeKind(x.type) === kind) ?? candidates[0];
		if (!edge) return;
		if (edge.origin === 'linked') {
			toasts.info(m.lineage_delete_linked());
			return;
		}
		const links = linksOfLine(stored, edge).filter((l) => l.origin !== 'linked');
		const count = links.length;
		// A plugin or person declared one link on each partition, so they are deleted there.
		if (links.some((l) => l.partition_links && !(l.partition && l.partition_links === 1))) {
			toasts.info(m.lineage_delete_on_partitions());
			return;
		}
		const ok = await MmConfirmDialog.confirm({
			heading: count > 1 ? m.lineage_delete_heading_several({ count }) : m.lineage_delete_heading(),
			body:
				count > 1
					? m.lineage_delete_body_several({
							source: nameOf(source),
							target: nameOf(target),
							types: links.map((l) => l.type).join(', ')
						})
					: m.lineage_delete_body({ source: nameOf(source), target: nameOf(target) }),
			confirmLabel: count > 1 ? m.lineage_delete_edges({ count }) : m.lineage_delete_edge()
		});
		if (!ok) return;
		try {
			for (const link of links) {
				const res = await fetchApi(`/lineage/direct/${encodeURIComponent(link.id)}`, {
					method: 'DELETE'
				});
				if (!res.ok) throw new Error();
			}
			toasts.success(count > 1 ? m.lineage_deleted_several({ count }) : m.lineage_deleted());
		} catch (err) {
			console.error('Error deleting lineage:', err);
			toasts.error(m.lineage_delete_error());
		}
		await fetchLineage();
	}

	async function copyLink() {
		try {
			await navigator.clipboard.writeText(window.location.href);
			toasts.success(m.lineage_link_copied());
		} catch {
			toasts.error(m.lineage_link_copy_error());
		}
	}
</script>

<div class="lineage" class:lineage--full={full}>
	{#if full}
		<div class="lineage__head">
			<mm-page-header compact heading={m.lineage_of({ name: currentAsset.name })} {caption}>
				<mm-button
					slot="actions"
					variant="secondary"
					icon="arrow-back"
					onclick={() => setFull(false)}
				>
					{m.lineage_back_to({ name: currentAsset.name })}
				</mm-button>
				<mm-menu-button
					slot="actions"
					variant="ghost"
					icon="more-horiz"
					icon-only
					label={m.lineage_more_actions()}
				>
					<mm-menu onmm-select={copyLink}>
						<mm-menu-item icon="link">{m.lineage_copy_link()}</mm-menu-item>
					</mm-menu>
				</mm-menu-button>
			</mm-page-header>
		</div>
	{/if}
	<div
		class="lineage__body"
		bind:this={body}
		style:--lineage-fill={fillHeight ? `${fillHeight}px` : null}
	>
		<mm-lineage-canvas
			bind:this={canvas}
			class="lineage__canvas"
			label={m.lineage_of({ name: currentAsset.name })}
			{depth}
			maxDepth={20}
			{showObserved}
			hideStructure={!showStructure}
			fullscreen={full}
			hideMinimap={!full}
			editable={canManageAssets}
			loading={loading && !lineageData}
			error={lineageData ? '' : error}
			selected={selectedId}
			onmm-node-select={onSelect}
			onmm-node-activate={onActivate}
			onmm-options-change={onOptions}
			onmm-fullscreen-change={onFullscreen}
			onmm-add-lineage={onAddLineage}
			onmm-edge-delete={onEdgeDelete}
			onmm-edge-activate={onEdgeActivate}
			onmm-retry={fetchLineage}
		>
			{#if expandedGroups.size}
				<mm-button
					slot="actions"
					variant="ghost"
					size="sm"
					icon="expand-less"
					onclick={() => expandedGroups.clear()}
				>
					{m.lineage_collapse_groups()}
				</mm-button>
			{/if}
		</mm-lineage-canvas>
		{#if full && selectedNode}
			<LineageNodeBlade
				node={selectedNode}
				currentName={currentAsset.name}
				edges={selectedEdges}
				part={partOfLink(lineageData, currentId, selectedNode.id)}
				columnEdges={selectedColumnEdges}
				{nameOf}
				onClose={() => (selectedId = '')}
			/>
		{/if}
	</div>
</div>

{#if !full && selectedNode}
	<BladeSlot label={m.lineage_blade_label()}>
		<LineageNodeBlade
			node={selectedNode}
			currentName={currentAsset.name}
			edges={selectedEdges}
			part={partOfLink(lineageData, currentId, selectedNode.id)}
			columnEdges={selectedColumnEdges}
			{nameOf}
			onClose={() => (selectedId = '')}
		/>
	</BladeSlot>
{/if}

<AddLineageDialog
	bind:open={addOpen}
	direction={addDirection}
	assetName={nameOf(addNodeId)}
	onAdd={addLineage}
/>

<style>
	.lineage__body {
		display: flex;
		min-width: 0;
	}
	.lineage__canvas {
		flex: 1;
		min-width: 0;
		--mm-lineage-height: max(540px, var(--lineage-fill, 540px));
	}
	.lineage--full {
		position: fixed;
		inset: 0;
		/* Above the shell's sidebar and top bar, below toasts so "Link copied" still shows. */
		z-index: var(--mm-z-popover);
		display: flex;
		flex-direction: column;
		background: var(--mm-paper);
	}
	.lineage__head {
		padding: var(--space-4) var(--space-8);
	}
	.lineage--full .lineage__body {
		flex: 1;
		min-height: 0;
	}
	/* The canvas's own full screen is fixed to the viewport; here it sits under the page header instead, edge to edge. */
	.lineage--full .lineage__canvas {
		position: relative;
		inset: auto;
		z-index: auto;
		height: auto;
		border-inline: 0;
		border-block-end: 0;
		border-radius: 0;
	}
	@container (max-width: 640px) {
		.lineage__head {
			padding: var(--space-4);
		}
	}
</style>
