<script lang="ts">
	import { untrack } from 'svelte';
	import { isWebUrl } from '#lib/sanitize.ts';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { fetchApi } from '#lib/api.ts';
	import { setPageShows } from '#lib/assistant/onPage.ts';
	import { getAssetQueryPreview } from '#lib/dataquery/api.ts';
	import type { LineageEdge } from '#lib/lineage/types.ts';
	import type { Asset, AssetTabCounts, EnrichedExternalLink } from '#lib/assets/types.ts';
	import { setCrumbs, BladeSlot } from '#lib/mm/index.ts';
	import {
		discoverPath,
		discoverPathname,
		type DiscoverPathname,
		zoneOf,
		parseMRN,
		providerSegment
	} from '#lib/mrn.ts';
	import DocumentationSystem from '#components/docs/DocumentationSystem.svelte';
	import { kindOfType, knowledgeKinds, loadKinds } from '#lib/knowledge/kinds.ts';
	import AssetMetadata from '#components/asset/AssetMetadata.svelte';
	import Lineage from '#components/lineage/Lineage.svelte';
	import { flowNeighbourCount, keyNeighbourIds, partitionIds } from '#components/lineage/graph.ts';
	import AssetTools from '#components/asset/AssetTools.svelte';
	import { getAssetTools, type AssetTools as ToolsOfAsset } from '#lib/changes/api.ts';
	import AssetAccount from '#components/asset/AssetAccount.svelte';
	import AssetContents from '#components/asset/AssetContents.svelte';
	import { whatStays } from '#components/asset/contents.ts';
	import SchemaEditor from '#components/schema/SchemaEditor.svelte';
	import AssetEnvironmentsView from '#components/asset/AssetEnvironmentsView.svelte';
	import AssetRunHistory from '#components/asset/AssetRunHistory.svelte';
	import AgentRunsView from '#components/asset/AgentRunsView.svelte';
	import AssetQueryPanel from '#components/dataquery/AssetQueryPanel.svelte';
	import SubscribeButton from '#components/asset/SubscribeButton.svelte';
	import AssetPageBlade from '#components/asset/AssetPageBlade.svelte';
	import AssetReplacement from '#components/asset/AssetReplacement.svelte';
	import AssetOwnerPicker, { type AssetOwner } from '#components/asset/AssetOwnerPicker.svelte';
	import AssetLinksEditor from '#components/asset/AssetLinksEditor.svelte';
	import MarkdownRenderer from '#components/ui/MarkdownRenderer.svelte';
	import { linkIcon, providerKey } from '#components/asset/assetFormat.ts';
	import { onAccessChange } from '#lib/iam/myAccess.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { formatRelativeTime } from '#lib/utils/index.ts';
	import { formatDate, formatNumber } from '#lib/utils/format.ts';
	import { formatBytes } from '#lib/settings/system.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { MenuSelectDetail } from '@marmotdata/elements/classes/menu.js';
	import type { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import '@marmotdata/elements/code-sample.js';
	import { shownTags } from '#lib/utils/tags.ts';

	type TabId =
		| 'documentation'
		| 'metadata'
		| 'schema'
		| 'lineage'
		| 'runs'
		| 'run-history'
		| 'queries'
		| 'query'
		| 'environments'
		| 'contents'
		| 'tools';

	interface TabDef {
		id: TabId;
		label: string;
		icon: string;
		count?: number;
	}

	let asset = $state<Asset | null>(null);
	let enrichedLinks = $state<EnrichedExternalLink[]>([]);
	let loading = $state(true);
	let error: string | null = $state(null);
	let missing = $state(false);

	let owners: AssetOwner[] = $state([]);
	let counts = $state<AssetTabCounts | null>(null);
	let tools = $state<ToolsOfAsset['tools']>([]);
	let managed = $state<ToolsOfAsset['managed_by']>([]);
	let children: Asset[] = $state([]);
	// The lineage one step around the asset
	let around = $state<{ edges: LineageEdge[]; assets: Asset[] }>({ edges: [], assets: [] });
	let parents: Asset[] = $state([]);
	// The tables this one's keys lead to, and those whose keys lead to it
	let pointsTo: Asset[] = $state([]);
	// Assets one data-flow edge away; null until known, so the tab falls back to the server's count meanwhile.
	let flowNeighbours = $state<number | null>(null);
	// How many partitions the table has, which its Contents tab lists
	let partitions = $state(0);
	/** What the delete dialog says of what is in the asset. */
	let staying = $state('');
	let loadingChildren = $state(false);

	let editingNotes = $state(false);
	let notesDraft = $state('');
	let savingNotes = $state(false);

	let tagDraft = $state('');
	let tagPopoverOpen = $state(false);

	let deleteDialog = $state<MmConfirmDialog>();
	let deleting = $state(false);
	// The page of an agent that runs in Marmot, which this asset mirrors: deleting the asset would only bring it back
	let agentHref = $derived.by(() => {
		const id = asset?.metadata?.marmot_agent_id;
		return typeof id === 'string' && id ? resolve('/agents/[id]', { id }) : '';
	});

	// The blade starts folded on tabs that need the width; a fold or unfold by hand holds until the tab changes.
	let bladeOverride = $state<boolean | null>(null);

	let canManageAssets = $derived(auth.hasPermission('assets', 'manage'));
	const canQueryData = $derived(auth.hasPermission('assets', 'query'));

	let assetType = $derived(page.params.type ?? '');
	let assetService = $derived(page.params.service ?? '');
	let assetName = $derived(page.params.name ?? '');

	let isAgent = $derived((asset?.type || '').toLowerCase() === 'agent');
	// An agent that runs in Marmot lists its runs on its own page, so only agents that report from elsewhere have them here
	let hasRuns = $derived(isAgent && !asset?.metadata?.marmot_agent_id);
	// A knowledge entry has its own page under Knowledge, so the catalog view only shows when asked for with ?view=asset.
	let isKnowledge = $derived(!!kindOfType(asset?.type, $knowledgeKinds));
	$effect(() => {
		loadKinds().catch(() => {});
	});
	$effect(() => {
		if (isKnowledge && asset?.id && page.url.searchParams.get('view') !== 'asset') {
			goto(resolve('/knowledge/[id]', { id: asset.id }), { replace: true });
		}
	});
	let isTable = $derived(
		['table', 'view', 'dataset'].some((k) => (asset?.type || '').toLowerCase().includes(k))
	);
	// Links arrive from whatever described the asset, so only web addresses become buttons
	let manualLinks = $derived((asset?.external_links ?? []).filter((l) => isWebUrl(l.url)));
	let ruleLinks = $derived(enrichedLinks.filter((l) => l.source !== 'asset' && isWebUrl(l.url)));

	// Providers whose assets form a drive tree worth browsing as folders; other providers nest too, but their structure reads better as lineage.
	const driveProviders = new Set(['googledrive', 'sharepoint']);

	let tabs = $derived.by((): TabDef[] => {
		if (!asset) return [];
		const a = asset;
		const envCount = a.environments ? Object.keys(a.environments).length : 0;
		const all: (TabDef & { show: boolean })[] = [
			{ id: 'metadata', label: m.discover_tab_metadata(), icon: 'data-object', show: !isAgent },
			{
				id: 'documentation',
				label: m.common_documentation(),
				icon: 'description',
				show: true
			},
			{
				id: 'runs',
				label: m.discover_tab_runs(),
				icon: 'play-arrow',
				count: counts?.agent_runs || undefined,
				show: hasRuns
			},
			{
				id: 'schema',
				label: m.discover_tab_schema(),
				icon: 'view-column',
				count: a.column_count || undefined,
				show: !isAgent && !isKnowledge
			},
			{
				id: 'lineage',
				label: m.discover_tab_lineage(),
				icon: 'account-tree',
				// Containment moves no data, so a repository holding 36 branches is not "Lineage 36"; with no flows the tab carries no number and the canvas opens on its structure instead.
				count: (flowNeighbours ?? counts?.lineage) || undefined,
				show: true
			},
			{
				id: 'run-history',
				label: m.asset_page_tab_run_history(),
				icon: 'history',
				count: counts?.runs || undefined,
				show: !!a.has_run_history
			},
			{
				id: 'queries',
				label: m.discover_tab_queries(),
				icon: 'query-stats',
				count: counts?.queries || undefined,
				show: canQueryData && isTable && !!a.mrn
			},
			{ id: 'query', label: m.discover_tab_query(), icon: 'code', show: !!a.query },
			{
				id: 'environments',
				label: m.discover_tab_environments(),
				icon: 'layers',
				count: envCount,
				show: envCount > 0
			},
			{
				id: 'contents',
				label: m.discover_tab_contents(),
				icon: 'folder-open',
				count: children.length,
				show:
					partitions > 0 ||
					(driveProviders.has((a.providers?.[0] ?? '').toLowerCase()) &&
						(children.length > 0 || parents.length > 0))
			},
			{
				id: 'tools',
				label: m.changes_tools_tab(),
				icon: 'construction',
				count: tools.length,
				show: tools.length > 0
			},
			{ id: 'metadata', label: m.discover_tab_metadata(), icon: 'data-object', show: isAgent }
		];
		return all.filter((t) => t.show);
	});

	let requestedTab = $derived(page.url.searchParams.get('tab'));
	let activeTab = $derived.by((): TabId => {
		const ids = tabs.map((t) => t.id);
		if (requestedTab && ids.includes(requestedTab as TabId)) return requestedTab as TabId;
		return hasRuns ? 'runs' : isKnowledge ? 'documentation' : 'metadata';
	});

	const wideTabs = new Set<TabId>(['schema', 'lineage', 'runs', 'run-history', 'queries']);
	let bladeCollapsed = $derived(bladeOverride ?? wideTabs.has(activeTab));

	$effect(() => {
		// Reading activeTab resets the manual fold whenever the tab changes.
		void activeTab;
		bladeOverride = null;
	});

	$effect(() => {
		const typeLabel = assetType ? assetType.charAt(0).toUpperCase() + assetType.slice(1) : '';
		setCrumbs([
			{ label: m.asset_page_crumb_discover(), href: resolve('/discover') },
			...(typeLabel
				? [
						{
							label: typeLabel,
							href: `${resolve('/discover')}?types=${encodeURIComponent(assetType)}`
						}
					]
				: []),
			{ label: asset?.name ?? assetName }
		]);
	});

	function tabHref(id: TabId): string {
		// Docs keep their page in ?page=, which belongs to the documentation tab only.
		const kept = [...page.url.searchParams].filter(([k]) => k !== 'tab' && k !== 'page');
		return `?${new URLSearchParams([...kept, ['tab', id]]).toString()}`;
	}

	// A legacy or moved MRN resolves to the asset, so the address bar moves to the asset's current page and old bookmarks stay tidy.
	function canonicalise(found: Asset) {
		const parsed = parseMRN(found.mrn);
		if (!parsed || parsed.kind !== 'asset') return;
		const same =
			parsed.type === assetType &&
			providerSegment(parsed) === assetService &&
			parsed.name === assetName;
		const path = discoverPath(found.mrn);
		if (same || !path) return;
		goto(
			resolve(`${discoverPathname(path)}${page.url.search}${page.url.hash}` as DiscoverPathname),
			{
				replace: true,
				reset: false
			}
		);
	}

	async function fetchAsset() {
		try {
			loading = true;
			error = null;
			missing = false;
			const response = await fetchApi(
				`/assets/lookup?${new URLSearchParams({ type: assetType, service: assetService, name: assetName })}`
			);
			if (response.status === 404) {
				asset = null;
				missing = true;
				return;
			}
			if (!response.ok) {
				throw new Error(m.discover_asset_fetch_error());
			}
			const data = await response.json();
			enrichedLinks = data.enriched_external_links || [];
			asset = data;
			canonicalise(data);
		} catch (err) {
			console.error('Error fetching asset:', err);
			error = err instanceof Error ? err.message : m.discover_asset_load_error();
		} finally {
			loading = false;
		}
	}

	// Containment is stored as CONTAINS lineage, so an asset's children are the immediate targets of its CONTAINS edges.
	async function fetchChildren() {
		if (!asset?.id || !asset?.mrn) {
			children = [];
			around = { edges: [], assets: [] };
			parents = [];
			pointsTo = [];
			flowNeighbours = null;
			partitions = 0;
			staying = '';
			return;
		}
		const self = asset.mrn;
		loadingChildren = true;
		try {
			const response = await fetchApi(`/lineage/assets/${asset.id}?limit=1`);
			if (!response.ok) throw new Error('Failed to fetch contents');
			const data = await response.json();
			const contains = (data.edges || []).filter(
				(edge: { type?: string }) => (edge.type || '').toUpperCase() === 'CONTAINS'
			) as { source: string; target: string }[];
			const childMrns = new Set(contains.filter((e) => e.source === self).map((e) => e.target));
			const parentMrns = new Set(contains.filter((e) => e.target === self).map((e) => e.source));
			const assets: Asset[] = (data.nodes || [])
				.map((node: { asset?: Asset }) => node.asset)
				.filter((a: Asset | undefined): a is Asset => !!a);
			around = { edges: data.edges || [], assets };
			children = assets.filter((a) => childMrns.has(a.mrn));
			parents = assets.filter((a) => parentMrns.has(a.mrn));
			const keys = keyNeighbourIds(data.edges || [], self);
			pointsTo = assets.filter((a) => keys.to.has(a.mrn));
			flowNeighbours = flowNeighbourCount(data.edges || [], self);
			partitions = partitionIds(data, self).size;
			staying = whatStays(data, self);
		} catch (err) {
			console.error('Failed to fetch contents:', err);
			children = [];
			around = { edges: [], assets: [] };
			parents = [];
			flowNeighbours = null;
			partitions = 0;
			staying = '';
		} finally {
			loadingChildren = false;
		}
	}

	// Tab counts are a nicety, so a failure leaves the tabs without numbers rather than showing an error.
	async function fetchCounts() {
		if (!asset?.id) return;
		const id = asset.id;
		try {
			const response = await fetchApi(`/assets/counts/${encodeURIComponent(id)}`);
			if (response.ok && asset?.id === id) counts = await response.json();
		} catch {
			counts = null;
		}
	}

	// The tab is there only when a plugin's tool works on this asset, so a failure or a missing permission leaves the page as it was
	async function fetchTools() {
		if (!asset?.id || !auth.hasPermission('tool', 'use')) return;
		const id = asset.id;
		try {
			const found = await getAssetTools(id);
			if (asset?.id === id) ({ tools, managed_by: managed } = found);
		} catch {
			tools = [];
		}
	}

	onAccessChange(fetchTools);

	async function fetchOwners() {
		if (!asset?.id) return;
		try {
			const response = await fetchApi(`/assets/owners/?asset_id=${asset.id}`);
			if (!response.ok) throw new Error('Failed to fetch owners');
			const data = await response.json();
			owners = data.owners || [];
		} catch (err) {
			console.error('Failed to fetch owners:', err);
			owners = [];
		}
	}

	async function addOwner(owner: AssetOwner) {
		if (!asset?.id || !canManageAssets) return;
		const response = await fetchApi(`/assets/owners/?asset_id=${asset.id}`, {
			method: 'POST',
			body: JSON.stringify({ owner_type: owner.type, owner_id: owner.id })
		});
		if (response.ok) {
			owners = [...owners, owner];
		} else {
			toasts.error(m.asset_page_owner_add_error());
		}
	}

	async function removeOwner(owner: AssetOwner) {
		if (!asset?.id || !canManageAssets) return;
		const response = await fetchApi(
			`/assets/owners/?asset_id=${asset.id}&owner_type=${owner.type}&owner_id=${owner.id}`,
			{ method: 'DELETE' }
		);
		if (response.ok) {
			owners = owners.filter((o) => !(o.id === owner.id && o.type === owner.type));
		} else {
			toasts.error(m.asset_page_owner_remove_error());
		}
	}

	let changingReplacement = $state(false);

	// Without a table it takes back what was said
	async function setReplacement(table?: string): Promise<boolean> {
		const of = asset;
		if (!of?.id || !canManageAssets) return false;
		changingReplacement = true;
		try {
			const response = await fetchApi(`/assets/replaced-by/${encodeURIComponent(of.id)}`, {
				method: table ? 'PUT' : 'DELETE',
				body: table && JSON.stringify({ asset_id: table })
			});
			const data = await response.json().catch(() => ({}));
			if (!response.ok) {
				toasts.error(data.error || m.asset_page_replacement_error());
				return false;
			}
			of.replaced = data.replaced;
			return true;
		} catch {
			toasts.error(m.asset_page_replacement_error());
			return false;
		} finally {
			changingReplacement = false;
		}
	}

	// One tag at a time, as saving the whole list would leave on what a source sends and undo what others changed since the page was opened
	let tagChanges: Promise<unknown> = Promise.resolve();

	// Each waits for the one before it, so the list shown is the one the last change left
	function changeTag(method: 'POST' | 'DELETE', tag: string): Promise<boolean> {
		const id = asset?.id;
		const change = tagChanges.then(() => sendTag(id, method, tag));
		tagChanges = change;
		return change;
	}

	async function sendTag(
		id: string | undefined,
		method: 'POST' | 'DELETE',
		tag: string
	): Promise<boolean> {
		if (!id) return false;
		try {
			const response = await fetchApi(`/assets/tags/${id}`, {
				method,
				body: JSON.stringify({ tag })
			});
			if (!response.ok) throw new Error(String(response.status));
			const tags = (await response.json()).tags ?? [];
			// Another asset may be open by now
			if (asset?.id === id) asset.tags = tags;
			return true;
		} catch {
			toasts.error(m.asset_page_tags_save_error());
			return false;
		}
	}

	async function addTag(e: SubmitEvent) {
		e.preventDefault();
		const tag = tagDraft.trim();
		if (!asset || !tag) return;
		if ((asset.tags ?? []).includes(tag)) {
			tagDraft = '';
			return;
		}
		if (await changeTag('POST', tag)) {
			tagDraft = '';
			tagPopoverOpen = false;
		}
	}

	function startEditingNotes() {
		notesDraft = asset?.user_description || '';
		editingNotes = true;
	}

	async function saveNotes(value: string) {
		if (!asset?.id) return;
		const trimmed = value.trim();
		savingNotes = true;
		try {
			const response = await fetchApi(`/assets/${asset.id}`, {
				method: 'PUT',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ user_description: trimmed })
			});
			if (!response.ok) throw new Error();
			if (trimmed) asset.user_description = trimmed;
			else delete asset.user_description;
			editingNotes = false;
		} catch {
			toasts.error(m.asset_page_notes_save_error());
		} finally {
			savingNotes = false;
		}
	}

	function onMoreSelect(e: CustomEvent<MenuSelectDetail>) {
		if (e.detail.value === 'edit-notes') startEditingNotes();
		if (e.detail.value === 'delete') deleteDialog?.show();
	}

	async function onDeleteConfirm(e: CustomEvent) {
		// Keep the dialog open with a spinner until the API answers.
		e.preventDefault();
		if (!asset?.id) return;
		deleting = true;
		try {
			const response = await fetchApi(`/assets/${asset.id}`, { method: 'DELETE' });
			if (!response.ok) {
				const data = await response.json().catch(() => ({}));
				throw new Error(data.error || m.asset_delete_error());
			}
			deleteDialog?.close('confirm');
			goto(resolve('/discover'));
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.asset_delete_error());
		} finally {
			deleting = false;
		}
	}

	// Size first, then freshness, as in "1,284 rows · 96 kB · Updated 5 hours ago".
	let caption = $derived.by(() => {
		if (!asset) return '';
		const parts: string[] = [];
		const zone = zoneOf(asset);
		if (zone) parts.push(m.asset_page_caption_zone({ zone }));
		if (asset.row_count != null) {
			parts.push(
				m.asset_size_rows({ count: asset.row_count, formatted: formatNumber(asset.row_count) })
			);
		}
		if (asset.size_bytes != null) parts.push(formatBytes(asset.size_bytes));
		if (asset.updated_at) {
			parts.push(m.asset_page_caption_updated({ when: formatRelativeTime(asset.updated_at) }));
		}
		return parts.join(' · ');
	});

	// The server picks a source that reaches the table and writes the preview in its dialect, so the name is never guessed here
	let queryPreview = $state<{ source: string; statement: string } | null>(null);
	$effect(() => {
		const id = asset?.id;
		queryPreview = null;
		if (!id || !canQueryData || !isTable) return;
		let current = true;
		getAssetQueryPreview(id)
			.then((p) => {
				if (current) queryPreview = p;
			})
			.catch(() => {});
		return () => {
			current = false;
		};
	});
	let queryHref = $derived(
		queryPreview
			? `${resolve('/query')}?${new URLSearchParams({ source: queryPreview.source, q: queryPreview.statement }).toString()}`
			: ''
	);

	// So that a change Marmot makes to this asset, and to no other, says the page is out of date
	$effect(() => {
		if (asset) setPageShows(page.url.pathname, [asset.id, asset.mrn]);
	});

	$effect(() => {
		if (assetType && assetService && assetName) {
			fetchAsset();
		}
	});

	$effect(() => {
		if (asset?.id) {
			counts = null;
			flowNeighbours = null;
			fetchOwners();
			fetchChildren();
			fetchCounts();
			tools = [];
			// What it reads of the viewer's access is not to start all of this again
			untrack(fetchTools);
			editingNotes = false;
		}
	});
</script>

{#if loading && !asset}
	<mm-loading active caption={m.discover_asset_loading()}></mm-loading>
{:else if missing}
	<!-- The same for everybody and for any link, so it tells nobody whether there was ever something here. -->
	<mm-empty-state
		heading={m.discover_asset_missing_heading()}
		description={m.discover_asset_missing_body()}
		level={1}
		seed={2}
	>
		<mm-button slot="action" icon="search" href={resolve('/discover')}>
			{m.errors_search_catalog()}
		</mm-button>
	</mm-empty-state>
{:else if error || !asset}
	<div class="mm-stack" style="--mm-gap: var(--space-5)">
		<mm-page-header heading={assetName}></mm-page-header>
		<mm-callout tone="danger" heading={m.asset_page_load_error_heading()}>
			{error ?? m.discover_asset_load_error()}
			<mm-button slot="actions" size="sm" variant="secondary" icon="refresh" onclick={fetchAsset}>
				{m.common_retry()}
			</mm-button>
		</mm-callout>
	</div>
{:else}
	<div class="mm-stack" style="--mm-gap: var(--space-5)">
		<mm-page-header
			heading={asset.name}
			provider={providerKey(asset)}
			caption={caption || undefined}
			mrn={asset.mrn}
		>
			{#if editingNotes}
				<div slot="description" class="mm-stack" style="--mm-gap: var(--space-2)">
					<mm-textarea
						label={m.asset_page_notes_label()}
						hide-label
						rows={2}
						autosize
						autofocus
						value={notesDraft}
						placeholder={m.asset_page_notes_placeholder()}
						onmm-input={(e: CustomEvent<{ value: string }>) => (notesDraft = e.detail.value)}
					></mm-textarea>
					<div class="mm-cluster">
						<mm-button
							variant="primary"
							size="sm"
							loading={savingNotes}
							onclick={() => saveNotes(notesDraft)}
						>
							{m.asset_page_save_notes()}
						</mm-button>
						<mm-button
							variant="ghost"
							size="sm"
							disabled={savingNotes}
							onclick={() => (editingNotes = false)}
						>
							{m.common_cancel()}
						</mm-button>
						{#if asset.user_description}
							<mm-button
								variant="ghost"
								size="sm"
								disabled={savingNotes}
								onclick={() => saveNotes('')}
							>
								{m.asset_page_remove_notes()}
							</mm-button>
						{/if}
					</div>
				</div>
			{:else if canManageAssets && !asset.user_description && !asset.description}
				<!-- Stands where the description would, as quiet as the rows for owners, tags and links below it. -->
				<mm-button
					slot="description"
					variant="ghost"
					size="sm"
					icon="add"
					style="margin-inline-start: calc(-1 * var(--space-3))"
					onclick={startEditingNotes}
				>
					{m.asset_page_add_description()}
				</mm-button>
			{:else if asset.user_description}
				<div slot="description">
					<MarkdownRenderer content={asset.user_description} rawHtml={false} />
				</div>
			{/if}

			{#each shownTags(asset.tags) as tag (tag)}
				<mm-tag
					slot="tags"
					href={`${resolve('/discover')}?tags=${encodeURIComponent(tag)}`}
					removable={canManageAssets}
					onmm-remove={() => changeTag('DELETE', tag)}
				>
					{tag}
				</mm-tag>
			{/each}
			{#if canManageAssets}
				<mm-popover
					slot="tags"
					label={m.asset_page_add_tag()}
					open={tagPopoverOpen}
					onmm-toggle={(e: CustomEvent<{ open: boolean }>) => (tagPopoverOpen = e.detail.open)}
				>
					<mm-button slot="trigger" variant="ghost" size="sm" icon="add">
						{m.asset_page_add_tag()}
					</mm-button>
					<form class="mm-stack" style="--mm-gap: var(--space-3)" onsubmit={addTag}>
						<mm-text-field
							label={m.asset_page_tag_label()}
							value={tagDraft}
							autofocus
							onmm-input={(e: CustomEvent<{ value: string }>) => (tagDraft = e.detail.value)}
						></mm-text-field>
						<div class="mm-cluster">
							<mm-button type="submit" variant="primary" size="sm" icon="add">
								{m.asset_page_add_tag()}
							</mm-button>
						</div>
					</form>
				</mm-popover>
			{/if}

			{#each owners as owner (`${owner.type}-${owner.id}`)}
				<mm-owner-chip
					slot="owners"
					name={owner.name}
					kind={owner.type === 'team' ? 'team' : 'person'}
					src={owner.profile_picture}
					href={owner.type === 'team'
						? resolve('/settings/teams/[id]', { id: owner.id })
						: undefined}
					email={owner.email}
					removable={canManageAssets}
					onmm-remove={() => removeOwner(owner)}
				></mm-owner-chip>
			{/each}
			{#if canManageAssets}
				<span slot="owners" style="display: contents">
					<AssetOwnerPicker {owners} onadd={addOwner} />
				</span>
			{/if}

			{#each manualLinks as link, i (`m-${i}-${link.url}`)}
				<mm-button slot="links" size="sm" href={link.url} external>
					<mm-icon slot="icon" name={linkIcon(link.icon)} aria-hidden="true"></mm-icon>
					{link.name}
				</mm-button>
			{/each}
			{#each ruleLinks as link, i (`r-${i}-${link.url}`)}
				<mm-button slot="links" size="sm" href={link.url} external>
					<mm-icon slot="icon" name={linkIcon(link.icon)} aria-hidden="true"></mm-icon>
					{link.name}
				</mm-button>
			{/each}
			{#if canManageAssets}
				<span slot="links" style="display: contents">
					<AssetLinksEditor bind:links={asset.external_links} assetId={asset.id} />
					{#if isTable && !asset.is_stub && !asset.replaced}
						<AssetReplacement {asset} onchoose={(table) => setReplacement(table.id)} />
					{/if}
				</span>
			{/if}

			<span slot="actions" style="display: contents">
				<SubscribeButton assetId={asset.id} />
			</span>
			{#if canManageAssets}
				<mm-menu-button
					slot="actions"
					variant="secondary"
					icon="more-horiz"
					icon-only
					label={m.asset_page_more_actions({ name: asset.name })}
				>
					<mm-menu onmm-select={onMoreSelect}>
						<mm-menu-item value="edit-notes" icon="edit-note">
							{m.asset_page_edit_notes()}
						</mm-menu-item>
						<mm-menu-separator></mm-menu-separator>
						<mm-menu-item value="delete" icon="delete" danger disabled={!!agentHref}>
							{m.asset_page_delete_asset()}
						</mm-menu-item>
					</mm-menu>
				</mm-menu-button>
			{/if}
			{#if queryPreview}
				<mm-button slot="actions" variant="primary" icon="terminal" href={queryHref}>
					{m.asset_page_query_table()}
				</mm-button>
			{/if}
		</mm-page-header>

		{#if agentHref}
			<mm-callout tone="info" heading={m.agents_asset_banner_heading()}>
				{m.agents_asset_banner_body()}
				<mm-button slot="actions" size="sm" href={agentHref}>
					{m.agents_asset_banner_action()}
				</mm-button>
			</mm-callout>
		{/if}

		{#if asset.protected_by_earlier && asset.tags?.includes('sensitive')}
			<mm-callout tone="info" compact>{m.asset_page_sensitive_earlier()}</mm-callout>
		{/if}

		{#if asset.replaced}
			{@const by = asset.replaced}
			{@const path = discoverPath(by.mrn)}
			<mm-callout tone="info" compact data-replaced>
				{m.asset_page_replaced_by()}
				<a class="mm-link" href={path ? resolve(discoverPathname(path)) : undefined}>{by.name}</a>.
				{m.asset_page_replaced_said({ who: by.said_by, when: formatDate(by.said_at) })}
				{#if by.confirmed_by}
					{m.asset_page_replaced_confirmed({ who: by.confirmed_by })}
				{:else if !by.confirmed}
					{by.owned
						? m.asset_page_replaced_unconfirmed_owner()
						: m.asset_page_replaced_unconfirmed()}
				{/if}
				{#if canManageAssets}
					{#if by.can_confirm}
						<mm-button
							slot="actions"
							size="sm"
							disabled={changingReplacement}
							onclick={() => setReplacement(by.id)}
						>
							{m.common_confirm()}
						</mm-button>
					{/if}
					<mm-button
						slot="actions"
						variant="ghost"
						size="sm"
						disabled={changingReplacement}
						onclick={() => setReplacement()}
					>
						{m.glossary_undo()}
					</mm-button>
				{/if}
			</mm-callout>
		{/if}

		<AssetAccount {asset} edges={around.edges} assets={around.assets} />

		<div class="mm-stack" style="--mm-gap: var(--space-6)">
			<!-- An asset has up to eleven tabs, so the count cap is lifted and tabs move into More only when the width runs out -->
			<mm-tabs
				label={m.asset_page_tabs_label({ name: asset.name })}
				value={activeTab}
				max-visible="12"
			>
				{#each tabs as t (t.id)}
					<mm-tab value={t.id} href={tabHref(t.id)} icon={t.icon} count={t.count}>{t.label}</mm-tab>
				{/each}
			</mm-tabs>

			{#if activeTab === 'documentation'}
				<DocumentationSystem entityType="asset" entityId={asset.mrn} />
			{:else if activeTab === 'metadata'}
				<AssetMetadata {asset} />
			{:else if activeTab === 'runs'}
				<AgentRunsView {asset} />
			{:else if activeTab === 'query'}
				<mm-code-sample
					language={(asset.query_language || 'sql').toLowerCase()}
					code={asset.query ?? ''}
					label={m.discover_tab_query()}
					wrap
				></mm-code-sample>
			{:else if activeTab === 'queries' && asset.mrn}
				<AssetQueryPanel mrn={asset.mrn} name={asset.name ?? ''} provider={providerKey(asset)} />
			{:else if activeTab === 'environments'}
				<AssetEnvironmentsView environments={asset.environments ?? {}} />
			{:else if activeTab === 'schema'}
				<SchemaEditor {asset} {pointsTo} />
			{:else if activeTab === 'run-history'}
				<AssetRunHistory {asset} />
			{:else if activeTab === 'contents'}
				<!-- The link to a table's partitions is far below this on a phone, so it leads to the id and the tabs stay in sight. -->
				<div id="contents" style:scroll-margin-block-start="8rem">
					<AssetContents {children} {parents} loading={loadingChildren} />
				</div>
			{:else if activeTab === 'tools'}
				<AssetTools {tools} {managed} />
			{:else if activeTab === 'lineage'}
				<Lineage currentAsset={asset} />
			{/if}
		</div>
	</div>

	<!-- The Lineage tab opens its own node blade, so the asset blade steps aside there to keep one blade on screen. -->
	{#if activeTab !== 'lineage'}
		{@const shown = asset}
		<BladeSlot label={m.asset_page_blade_heading()} persistent>
			{#snippet children(inPage)}
				<AssetPageBlade
					asset={shown}
					{inPage}
					collapsed={bladeCollapsed}
					oncollapse={(c) => (bladeOverride = c)}
				/>
			{/snippet}
		</BladeSlot>
	{/if}

	<mm-confirm-dialog
		bind:this={deleteDialog}
		heading={m.asset_page_delete_heading({ name: asset.name })}
		confirm-label={m.asset_page_delete_asset()}
		confirm-text={asset.name}
		loading={deleting}
		onmm-confirm={onDeleteConfirm}
	>
		<mm-text variant="dense" block>{m.asset_page_delete_body()} {staying}</mm-text>
	</mm-confirm-dialog>
{/if}
