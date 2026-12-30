<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { listPages, PageError, type PageSummary, type SharedPage } from '#lib/pages/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { formatDate, formatDateTime } from '#lib/utils/format.ts';
	import { onAccessChange } from '#lib/iam/myAccess.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// The person's pages, those opened last first and the archived ones after them.
	setCrumbs([{ label: m.nav_pages() }]);

	let list = $state<PageSummary[] | null>(null);
	let shared = $state<SharedPage[]>([]);
	let available = $state(true);
	let failed = $state<PageError | null>(null);

	onMount(load);
	onAccessChange(load);

	async function load() {
		failed = null;
		try {
			({ pages: list, shared, available } = await listPages());
		} catch (err) {
			failed = err instanceof PageError ? err : new PageError('failed');
		}
	}
</script>

<div class="mm-stack" style="--mm-gap: var(--space-5)">
	<mm-page-header
		heading={m.nav_pages()}
		compact
		count={list?.length || undefined}
		description={m.pages_description()}
	></mm-page-header>

	{#if failed?.code === 'no_permission' || failed?.code === 'own_sign_in_required'}
		<NoAccess thing={m.pages_thing()} />
	{:else if failed}
		<mm-callout tone="danger" heading={m.pages_list_error()}>
			{failed.message}
			<mm-button slot="actions" size="sm" icon="refresh" onclick={load}>
				{m.common_retry()}
			</mm-button>
		</mm-callout>
	{:else if !list}
		<mm-skeleton loading count={5}></mm-skeleton>
	{:else if !available}
		<mm-empty-state heading={m.pages_no_key()} description={m.pages_no_key_body()} seed={9}>
			<mm-button
				slot="action"
				external
				href="https://marmotdata.io/docs/Configure#encryption-key-file"
			>
				{m.pages_no_key_docs()}
			</mm-button>
		</mm-empty-state>
	{:else if list.length === 0 && shared.length === 0}
		<mm-empty-state heading={m.pages_empty()} description={m.pages_empty_body()} seed={9}>
			{#if assistant.offered}
				<mm-button slot="action" variant="primary" onclick={() => assistant.show()}>
					{m.assistant_open()}
				</mm-button>
			{/if}
		</mm-empty-state>
	{:else}
		{#if list.length}
			<mm-list aria-label={m.nav_pages()}>
				{#each list as item (item.id)}
					<mm-list-item
						href={resolve('/pages/[id]', { id: item.id })}
						muted={item.archived}
						secondary={item.deleted_on
							? m.pages_archived_until({ when: formatDate(item.deleted_on) })
							: item.archived
								? m.pages_archived()
								: `${item.shared ? `${m.pages_shared()} · ` : ''}${m.pages_read({ when: formatDateTime(item.taken_at) })}`}
					>
						{item.title}
					</mm-list-item>
				{/each}
			</mm-list>
		{/if}
		{#if shared.length}
			<mm-section heading={m.pages_shared_with_you()}>
				<mm-list aria-label={m.pages_shared_with_you()}>
					{#each shared as item (item.id)}
						<mm-list-item
							href={resolve('/pages/[id]', { id: item.id })}
							secondary={`${m.pages_shared_by({ name: item.owner })} · ${m.pages_read({ when: formatDateTime(item.taken_at) })}`}
						>
							{item.title}
						</mm-list-item>
					{/each}
				</mm-list>
			</mm-section>
		{/if}
	{/if}
</div>
