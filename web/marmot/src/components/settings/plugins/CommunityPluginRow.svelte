<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import {
		changelogUrl,
		communityOwner,
		compareVersions,
		latestVersion,
		type CommunityRecord,
		type RegistryEntry
	} from '#lib/plugins/community.ts';
	import TierBadge from './TierBadge.svelte';

	// One approved community plugin: its version and tier, why it is disabled when it is, and an update when the registry lists a newer version
	let {
		record,
		entry,
		canManage,
		busy,
		onUpdate,
		onRemove
	}: {
		record: CommunityRecord;
		/** The plugin's registry entry, absent for one installed from its image or when the registry can't be reached. */
		entry?: RegistryEntry;
		canManage: boolean;
		busy: boolean;
		onUpdate: (version: string) => void;
		onRemove: () => void;
	} = $props();

	let latest = $derived(latestVersion(entry));
	let update = $derived(
		latest && compareVersions(latest.version, record.version) > 0 ? latest.version : ''
	);
	let blocked = $derived(!record.enabled);
</script>

<mm-list-item data-testid="community-row" data-plugin={record.id}>
	<span slot="secondary" class="mm-stack" style="--mm-gap: 0">
		<span>
			{blocked
				? (record.disabled_reason ?? m.community_row_disabled())
				: m.community_row_version({ version: record.version })}
		</span>
		<span>{m.community_third_party_published_by({ owner: communityOwner(record.id) })}</span>
	</span>
	<mm-icon slot="start" name="extension" aria-hidden="true"></mm-icon>
	<span class="mm-mono">{record.id}</span>
	<span slot="badges" class="mm-cluster" style="--mm-gap: var(--space-1)">
		<TierBadge tier={record.tier} />
		{#if blocked}
			<mm-status-pill status="danger" icon="block">{m.community_row_blocked()}</mm-status-pill>
		{:else if update}
			<mm-status-pill status="info" icon="sync">
				{m.community_row_update_available()}
			</mm-status-pill>
		{/if}
	</span>
	<span slot="end" class="mm-cluster" style="--mm-gap: var(--space-2)">
		{#if update}
			<a
				class="mm-link mm-caption"
				href={changelogUrl(record.source_repository, update)}
				target="_blank"
				rel="external noopener noreferrer"
			>
				{m.community_row_changelog()}
			</a>
			{#if canManage}
				<mm-button
					size="sm"
					variant="secondary"
					icon="sync"
					loading={busy}
					disabled={busy}
					onclick={() => onUpdate(update)}
				>
					{m.community_row_update({ version: update })}
				</mm-button>
			{/if}
		{/if}
		{#if canManage}
			<mm-button size="sm" variant="ghost" icon="delete" disabled={busy} onclick={onRemove}>
				{m.community_row_remove()}
			</mm-button>
		{/if}
	</span>
</mm-list-item>
