<script lang="ts">
	import { onMount } from 'svelte';
	import { html, nothing } from 'lit';
	import '@marmotdata/elements/combobox.js';
	import type { DataTableColumn } from '@marmotdata/elements/classes/data-table';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import type { MmDialog } from '@marmotdata/elements/dialog.js';
	import {
		createGroupMapping,
		deleteGroupMapping,
		listGroupMappings,
		listSeenGroups
	} from '#lib/sso/api.ts';
	import { groupSighting, type GroupSighting } from '#lib/sso/groups.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { providerName } from '#lib/users/format.ts';
	import { formatRelativeTime } from '#lib/utils/format.ts';
	import type { GroupMapping, SeenGroup, SSOProviderStatus } from '#lib/sso/types.ts';
	import type { Role } from '#lib/roles/types.ts';
	import type { Team } from '#lib/teams/types.ts';

	// Groups from the identity provider, each giving a role, a team or both. They are applied at every sign-in, and a mapped role replaces the default one.
	let {
		providers,
		roles,
		teams,
		onChange
	}: {
		providers: SSOProviderStatus[];
		roles: Role[];
		teams: Team[];
		onChange?: (mappings: GroupMapping[]) => void;
	} = $props();

	let mappings = $state<GroupMapping[]>([]);
	let loading = $state(true);
	let error = $state('');
	let dialog = $state<MmDialog>();
	let provider = $state('');
	let group = $state('');
	let roleId = $state('');
	let teamId = $state('');
	let formError = $state('');
	let groupError = $state('');
	let saving = $state(false);
	// Null until the groups seen at sign-in have loaded, so no mapping is flagged on a guess.
	let seen = $state<SeenGroup[] | null>(null);
	let seenError = $state('');
	let fixing = $state<string | null>(null);
	let expanded = $state<Record<string, boolean>>({});

	const SEEN_PREVIEW = 8;

	let multipleProviders = $derived(providers.length > 1);

	let seenByProvider = $derived.by(() => {
		const byProvider: Record<string, SeenGroup[]> = {};
		for (const g of seen ?? []) (byProvider[g.provider] ??= []).push(g);
		return byProvider;
	});

	// Every configured provider, then any provider that sent groups but is no longer configured.
	let seenProviders = $derived([
		...providers.map((p) => ({ type: p.type, name: p.name })),
		...Object.keys(seenByProvider)
			.filter((type) => !providers.some((p) => p.type === type))
			.map((type) => ({ type, name: providerName(type) }))
	]);

	let sightings = $derived.by(() => {
		const out: Record<string, GroupSighting> = {};
		if (!seen) return out;
		for (const g of mappings)
			out[g.id] = groupSighting(g.sso_group_name, seenByProvider[g.provider] ?? []);
		return out;
	});

	let anyNear = $derived(Object.values(sightings).some((s) => s.kind === 'near'));

	let suggestions = $derived(
		(seenByProvider[provider] ?? []).filter(
			(g) => !mappings.some((x) => x.provider === provider && x.sso_group_name === g.group_name)
		)
	);

	async function load() {
		loading = true;
		error = '';
		try {
			mappings = await listGroupMappings();
			onChange?.(mappings);
		} catch (err) {
			error = err instanceof Error ? err.message : m.sso_mappings_load_error();
		} finally {
			loading = false;
		}
	}

	async function loadSeen() {
		seenError = '';
		try {
			seen = await listSeenGroups();
		} catch (err) {
			seen = null;
			seenError = err instanceof Error ? err.message : m.sso_seen_load_error();
		}
	}

	// A mapping's group name cannot be edited, so the fix adds the mapping again under the exact name and then removes the old one, which keeps the old one if the add fails.
	async function useSeenName(mapping: GroupMapping, exact: string) {
		fixing = mapping.id;
		try {
			await createGroupMapping({
				provider: mapping.provider,
				sso_group_name: exact,
				role_id: mapping.role_id || undefined,
				team_id: mapping.team_id || undefined,
				member_role: mapping.member_role
			});
			await deleteGroupMapping(mapping.id);
			toasts.success(m.sso_mapping_fixed_toast({ group: exact }));
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.sso_mapping_fix_failed());
		} finally {
			fixing = null;
			await load();
		}
	}

	function sightingCell(g: GroupMapping) {
		const s = sightings[g.id];
		if (!s) return nothing;
		if (s.kind === 'seen')
			return html`<span class="mm-muted"
				>${m.sso_mapping_seen_at({ time: formatRelativeTime(s.seen.last_seen_at) })}</span
			>`;
		const text =
			s.kind === 'unseen'
				? m.sso_mapping_unseen()
				: s.differs === 'case'
					? m.sso_mapping_near_case({ group: s.seen.group_name })
					: m.sso_mapping_near_spaces({ group: s.seen.group_name });
		return html`<mm-text variant="dense" tone="warning" title=${text}>${text}</mm-text>`;
	}

	function openAdd() {
		provider = providers[0]?.type ?? '';
		group = '';
		roleId = '';
		teamId = '';
		formError = '';
		groupError = '';
		dialog?.show();
	}

	async function save(e?: Event) {
		e?.preventDefault();
		groupError = group.trim() ? '' : m.sso_mapping_error_group();
		formError = roleId || teamId ? '' : m.sso_mapping_error_target();
		if (groupError || formError) return;
		saving = true;
		try {
			await createGroupMapping({
				provider,
				sso_group_name: group.trim(),
				role_id: roleId || undefined,
				team_id: teamId || undefined
			});
			dialog?.close();
			toasts.success(m.sso_mapping_added_toast({ group: group.trim() }));
			await load();
		} catch (err) {
			formError = err instanceof Error ? err.message : m.sso_mapping_add_failed();
		} finally {
			saving = false;
		}
	}

	async function remove(mapping: GroupMapping) {
		const ok = await MmConfirmDialog.confirm({
			heading: m.sso_mapping_delete_heading({ group: mapping.sso_group_name }),
			body: m.sso_mapping_delete_body(),
			confirmLabel: m.sso_mapping_delete()
		});
		if (!ok) return;
		try {
			await deleteGroupMapping(mapping.id);
			toasts.success(m.sso_mapping_deleted_toast({ group: mapping.sso_group_name }));
			await load();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.sso_mapping_delete_failed());
		}
	}

	let columns = $derived<DataTableColumn<GroupMapping>[]>([
		{ key: 'sso_group_name', header: m.sso_mapping_col_group(), type: 'mono', width: 260 },
		...(multipleProviders
			? [
					{
						key: 'provider',
						header: m.sso_column_provider(),
						width: 140,
						value: (g: GroupMapping) => providerName(g.provider)
					}
				]
			: []),
		{
			key: 'role_name',
			header: m.sso_mapping_col_role(),
			width: 160,
			value: (g) => (g.role_name ? g.role_name : m.sso_mapping_default_role())
		},
		{
			key: 'team_name',
			header: m.sso_mapping_col_team(),
			width: 240,
			value: (g) => g.team_name || m.sso_mapping_no_team()
		},
		...(seen
			? [
					{
						key: 'seen',
						header: m.sso_mapping_col_seen(),
						width: 280,
						sortable: false,
						render: sightingCell
					}
				]
			: []),
		{
			key: 'actions',
			header: m.common_actions(),
			width: anyNear ? 240 : 120,
			minWidth: 120,
			align: 'end',
			render: (g) => {
				const s = sightings[g.id];
				const near = s?.kind === 'near' ? s.seen.group_name : '';
				return html`<span class="mm-cluster" style="--mm-gap: var(--space-1); flex-wrap: nowrap"
					>${
						near
							? html`<mm-button
									size="sm"
									variant="ghost"
									label=${m.sso_mapping_use_aria({ from: g.sso_group_name, group: near })}
									?loading=${fixing === g.id}
									?disabled=${fixing !== null}
									@click=${() => useSeenName(g, near)}
									>${m.sso_mapping_use({ group: near.trim() || near })}</mm-button
								>`
							: nothing
					}<mm-button
						size="sm"
						variant="ghost"
						icon="delete"
						label=${m.sso_mapping_delete_aria({ group: g.sso_group_name })}
						@click=${() => remove(g)}
						>${m.common_delete()}</mm-button
					></span
				>`;
			}
		}
	]);

	onMount(() => {
		load();
		loadSeen();
	});
</script>

<mm-section heading={m.sso_mappings_heading()} description={m.sso_mappings_description()}>
	{#if providers.length}
		<mm-button slot="actions" icon="add" onclick={openAdd}>{m.sso_mapping_add()}</mm-button>
	{/if}
	<mm-data-table
		label={m.sso_mappings_heading()}
		row-key="id"
		{columns}
		rows={mappings}
		{loading}
		{error}
		empty-heading={m.sso_mappings_empty_title()}
		empty-text={providers.length
			? m.sso_mappings_empty_body()
			: m.sso_mappings_empty_no_providers()}
		onmm-retry={load}
	></mm-data-table>
</mm-section>

{#if (providers.length || seen?.length) && (seen || seenError)}
	<mm-section heading={m.sso_seen_heading()}>
		{#if seenError}
			<mm-callout tone="danger" compact>{seenError}</mm-callout>
		{:else if seen && !seen.length}
			<mm-text variant="dense" tone="secondary" block>{m.sso_seen_empty()}</mm-text>
		{:else if seen}
			<div class="mm-stack" style="--mm-gap: var(--space-5)">
				{#each seenProviders as p (p.type)}
					{@const groups = seenByProvider[p.type] ?? []}
					{@const shown = expanded[p.type] ? groups : groups.slice(0, SEEN_PREVIEW)}
					<div class="mm-stack" style="--mm-gap: var(--space-2)">
						{#if seenProviders.length > 1}
							<mm-text variant="label" block>{p.name}</mm-text>
						{/if}
						{#if groups.length}
							<mm-list dense>
								{#each shown as g (g.group_name)}
									<mm-list-item>
										<mm-text variant="mono-dense">{g.group_name}</mm-text>
										<mm-text slot="end" variant="dense" tone="tertiary" numeric
											>{formatRelativeTime(g.last_seen_at)}</mm-text
										>
									</mm-list-item>
								{/each}
							</mm-list>
							{#if groups.length > SEEN_PREVIEW}
								<div>
									<mm-button
										size="sm"
										variant="text"
										onclick={() => (expanded = { ...expanded, [p.type]: !expanded[p.type] })}
										>{expanded[p.type]
											? m.sso_seen_show_fewer()
											: m.sso_seen_show_all({ count: groups.length })}</mm-button
									>
								</div>
							{/if}
						{:else}
							<mm-text variant="dense" tone="secondary" block>{m.sso_seen_empty()}</mm-text>
						{/if}
					</div>
				{/each}
			</div>
		{/if}
	</mm-section>
{/if}

<mm-dialog bind:this={dialog} heading={m.sso_mapping_add()} size="sm">
	<form class="mm-stack" style="--mm-gap: var(--space-5)" novalidate onsubmit={save}>
		{#if formError}
			<mm-callout tone="danger" compact>{formError}</mm-callout>
		{/if}
		{#if multipleProviders}
			<mm-select
				label={m.sso_column_provider()}
				value={provider}
				onmm-change={(e: CustomEvent<MmValueDetail>) => (provider = e.detail.value)}
			>
				{#each providers as p (p.type)}
					<mm-option value={p.type} label={p.name}></mm-option>
				{/each}
			</mm-select>
		{/if}
		<mm-combobox
			label={m.sso_mapping_col_group()}
			required
			allow-custom
			value={group}
			error={groupError}
			help={m.sso_mapping_group_help()}
			onmm-input={(e: CustomEvent<{ query: string }>) => (group = e.detail.query)}
			onmm-change={(e: CustomEvent<{ value: string }>) => (group = e.detail.value)}
		>
			{#each suggestions as g (g.group_name)}
				<mm-option value={g.group_name} label={g.group_name}></mm-option>
			{/each}
		</mm-combobox>
		<mm-select
			label={m.sso_mapping_col_role()}
			value={roleId}
			help={m.sso_mapping_role_help()}
			onmm-change={(e: CustomEvent<MmValueDetail>) => (roleId = e.detail.value)}
		>
			<mm-option value="" label={m.sso_mapping_default_role()}></mm-option>
			{#each roles as role (role.id)}
				<mm-option value={role.id} label={role.name}></mm-option>
			{/each}
		</mm-select>
		<mm-select
			label={m.sso_mapping_col_team()}
			value={teamId}
			onmm-change={(e: CustomEvent<MmValueDetail>) => (teamId = e.detail.value)}
		>
			<mm-option value="" label={m.sso_mapping_no_team()}></mm-option>
			{#each teams as team (team.id)}
				<mm-option value={team.id} label={team.name}></mm-option>
			{/each}
		</mm-select>
	</form>
	<mm-button slot="footer" data-close="cancel" disabled={saving}>{m.common_cancel()}</mm-button>
	<mm-button slot="footer" variant="primary" icon="add" loading={saving} onclick={save}
		>{m.sso_mapping_add()}</mm-button
	>
</mm-dialog>
