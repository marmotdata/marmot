<script lang="ts">
	import { onMount } from 'svelte';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import { needsReapproval } from '#lib/plugins/permissions.ts';
	import {
		approveCommunity,
		communityRegistry,
		compareVersions,
		latestVersion,
		CommunityForbiddenError,
		CommunityUnavailableError,
		listCommunity,
		removeCommunity,
		resolveCommunity,
		resolveCommunityUpdate,
		updateCommunity,
		type CommunityRecord,
		type CommunityReview,
		type CommunityStatus,
		type RegistryEntry
	} from '#lib/plugins/community.ts';
	import CommunityBrowse from './CommunityBrowse.svelte';
	import CommunityInstallReview from './CommunityInstallReview.svelte';
	import CommunityPluginRow from './CommunityPluginRow.svelte';
	import SandboxStatus from './SandboxStatus.svelte';

	// The Community tab of Settings, Plugins: the approved community plugins with their updates, the registry to browse and install by reference, which also works when the registry can't be reached
	let { onUpdatesChange }: { onUpdatesChange?: (count: number) => void } = $props();

	const canManage = $derived(holdsAtRoot($myAccess, 'plugins:manage'));

	let status = $state<CommunityStatus | null>(null);
	let records = $state<CommunityRecord[]>([]);
	let entries = $state<RegistryEntry[]>([]);
	let notAllowed = $state<string[]>([]);
	let loading = $state(true);
	let unavailable = $state(false);
	let loadError = $state('');
	let registryError = $state('');
	let busyId = $state<string | null>(null);

	// The review open in the blade, and what approving it does
	let reviewOpen = $state(false);
	let reviewLoading = $state(false);
	let reviewError = $state('');
	let review = $state<CommunityReview | null>(null);
	let reviewRef = { ref: '', identity: '', update: '' };
	let approving = $state(false);

	let ref = $state('');
	let identity = $state('');

	let byId = $derived(new Map(entries.map((e) => [`${e.namespace}/${e.name}`.toLowerCase(), e])));

	let forbidden = $state(false);

	async function load() {
		loading = true;
		loadError = '';
		unavailable = false;
		forbidden = false;
		try {
			const res = await listCommunity();
			status = res.status;
			records = res.plugins ?? [];
		} catch (err) {
			if (err instanceof CommunityUnavailableError) unavailable = true;
			else if (err instanceof CommunityForbiddenError) forbidden = true;
			else loadError = err instanceof Error ? err.message : m.community_load_error();
		} finally {
			loading = false;
		}
		if (status?.enabled) loadRegistry();
	}

	async function loadRegistry() {
		registryError = '';
		try {
			const listing = await communityRegistry();
			entries = listing.plugins ?? [];
			notAllowed = listing.not_allowed ?? [];
		} catch (err) {
			registryError = err instanceof Error ? err.message : m.community_registry_error();
		}
	}

	onMount(load);

	// How many approved plugins have a newer version in the registry, for the tab's count
	$effect(() => {
		const count = records.filter((r) => {
			const e = byId.get(r.id);
			const latest = latestVersion(e);
			return latest && r.enabled && compareVersions(latest.version, r.version) > 0;
		}).length;
		onUpdatesChange?.(count);
	});

	async function openReview(load: () => Promise<CommunityReview>, refs: typeof reviewRef) {
		reviewRef = refs;
		reviewOpen = true;
		reviewLoading = true;
		reviewError = '';
		review = null;
		try {
			review = await load();
		} catch (err) {
			reviewError = err instanceof Error ? err.message : m.community_review_error();
		} finally {
			reviewLoading = false;
		}
	}

	function reviewFromRegistry(id: string) {
		openReview(() => resolveCommunity(id), { ref: id, identity: '', update: '' });
	}

	function reviewByReference() {
		if (!ref.trim()) return;
		openReview(() => resolveCommunity(ref.trim(), identity.trim()), {
			ref: ref.trim(),
			identity: identity.trim(),
			update: ''
		});
	}

	// An update that asks for nothing new is one click; one whose permissions grew opens the review with only what it adds
	async function startUpdate(record: CommunityRecord) {
		busyId = record.id;
		try {
			const next = await resolveCommunityUpdate(record.id);
			if (!needsReapproval(next.growth) && !next.notices.some((n) => n.kind === 'blocked')) {
				await updateCommunity(record.id, next);
				toasts.success(m.community_update_success({ name: record.id, version: next.version }));
				await load();
				return;
			}
			reviewRef = { ref: '', identity: '', update: record.id };
			review = next;
			reviewError = '';
			reviewOpen = true;
		} catch (err) {
			toasts.error(
				err instanceof Error ? err.message : m.community_update_error({ name: record.id })
			);
		} finally {
			busyId = null;
		}
	}

	async function approve() {
		if (!review) return;
		approving = true;
		try {
			if (reviewRef.update) {
				await updateCommunity(reviewRef.update, review);
				toasts.success(m.community_update_success({ name: review.id, version: review.version }));
			} else {
				await approveCommunity(review, reviewRef.ref, reviewRef.identity);
				toasts.success(m.community_install_success({ name: review.id }));
				ref = '';
				identity = '';
			}
			reviewOpen = false;
			await load();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.community_install_error());
		} finally {
			approving = false;
		}
	}

	async function remove(record: CommunityRecord) {
		const ok = await MmConfirmDialog.confirm({
			heading: m.community_remove_heading({ name: record.id }),
			body: m.community_remove_body(),
			confirmLabel: m.community_row_remove(),
			confirmIcon: 'delete',
			tone: 'danger'
		});
		if (!ok) return;
		busyId = record.id;
		try {
			await removeCommunity(record.id);
			toasts.success(m.community_remove_success({ name: record.id }));
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.community_remove_error());
		} finally {
			busyId = null;
			await load();
		}
	}
</script>

<div class="mm-stack" style="--mm-gap: var(--space-8)">
	<mm-callout tone="warning" data-testid="community-notice"
		>{m.community_third_party_notice()}</mm-callout
	>
	{#if unavailable}
		<mm-empty-state
			heading={m.community_unavailable_heading()}
			description={m.community_unavailable_body()}
		></mm-empty-state>
	{:else if forbidden}
		<NoAccess thing={m.community_no_access_thing()} compact />
	{:else if loading}
		<mm-skeleton loading count={3}></mm-skeleton>
	{:else if loadError}
		<mm-callout tone="danger" heading={m.community_load_error()}>
			{loadError}
			<mm-button slot="actions" size="sm" icon="refresh" onclick={load}
				>{m.common_retry()}</mm-button
			>
		</mm-callout>
	{:else if status}
		<SandboxStatus {status} />

		{#if status.enabled}
			<mm-section heading={m.community_installed_heading()}>
				{#if records.length === 0}
					<mm-empty-state
						compact
						heading={m.community_installed_empty_heading()}
						description={m.community_installed_empty_body()}
					></mm-empty-state>
				{:else}
					<mm-list aria-label={m.community_installed_heading()}>
						{#each records as record (record.id)}
							<CommunityPluginRow
								{record}
								entry={byId.get(record.id)}
								{canManage}
								busy={busyId === record.id}
								onUpdate={() => startUpdate(record)}
								onRemove={() => remove(record)}
							/>
						{/each}
					</mm-list>
				{/if}
			</mm-section>

			<mm-section heading={m.community_browse_heading()}>
				{#if registryError}
					<mm-callout tone="warning" compact heading={m.community_registry_error()}>
						{m.community_registry_error_body()}
						<mm-button slot="actions" size="sm" icon="refresh" onclick={loadRegistry}
							>{m.common_retry()}</mm-button
						>
					</mm-callout>
				{:else}
					<CommunityBrowse
						{entries}
						{notAllowed}
						installed={records.map((r) => r.id)}
						{canManage}
						onReview={reviewFromRegistry}
					/>
				{/if}
			</mm-section>

			<mm-section
				heading={m.community_reference_heading()}
				description={m.community_reference_description()}
			>
				<form
					class="mm-stack reference"
					style="--mm-gap: var(--space-4)"
					onsubmit={(e) => {
						e.preventDefault();
						reviewByReference();
					}}
				>
					<mm-text-field
						label={m.community_reference_image()}
						help={m.community_reference_image_help()}
						mono
						required
						autocomplete="off"
						value={ref}
						disabled={!canManage}
						onmm-input={(e: CustomEvent<{ value: string }>) => (ref = e.detail.value)}
					></mm-text-field>
					<mm-text-field
						label={m.community_reference_identity()}
						help={m.community_reference_identity_help()}
						mono
						autocomplete="off"
						value={identity}
						disabled={!canManage}
						onmm-input={(e: CustomEvent<{ value: string }>) => (identity = e.detail.value)}
					></mm-text-field>
					<div>
						<mm-button type="submit" variant="secondary" disabled={!canManage || !ref.trim()}
							>{m.community_reference_review()}</mm-button
						>
					</div>
					{#if !canManage}
						<mm-text block variant="caption" tone="secondary">{m.community_ask_admin()}</mm-text>
					{/if}
				</form>
			</mm-section>
		{/if}
	{/if}
</div>

{#if reviewOpen}
	<CommunityInstallReview
		{review}
		loading={reviewLoading}
		error={reviewError}
		canApprove={canManage}
		busy={approving}
		onApprove={approve}
		onClose={() => (reviewOpen = false)}
	/>
{/if}

<style>
	.reference {
		max-inline-size: 32rem;
	}
</style>
