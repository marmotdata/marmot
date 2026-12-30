<script lang="ts">
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { onDestroy } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { setCrumbs } from '#lib/mm/index.ts';
	import {
		deletePage,
		editPage,
		getPage,
		PageError,
		refreshPage,
		undoPage,
		type Page,
		type PartEdit
	} from '#lib/pages/api.ts';
	import { readOn, sourcesOf } from '#lib/pages/figures.ts';
	import { pages } from '#lib/pages/state.svelte.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';
	import { formatList } from '#lib/utils/format.ts';
	import { onAccessChange } from '#lib/iam/myAccess.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import PageEditor from '#components/pages/PageEditor.svelte';
	import PageBrand from '#components/pages/PageBrand.svelte';
	import PageBody from '#components/pages/PageBody.svelte';
	import PageSources from '#components/pages/PageSources.svelte';
	import ShareDialog from '#components/pages/ShareDialog.svelte';

	// A page made from an answer, as its owner reads it. It shows what was read last and never asks a source by itself: only Refresh does.
	let { id }: { id: string } = $props();

	let shown = $state<Page | null>(null);
	let failed = $state<PageError | null>(null);
	/** Why the last refresh, undo or delete did not happen. */
	let refused = $state<{ heading: string; error: PageError } | null>(null);
	let busy = $state<'' | 'refresh' | 'undo' | 'save'>('');
	let editing = $state(false);
	let unsaved = $state<PageError | null>(null);

	let sharing = $state(false);
	const canManage = $derived(!!shown?.mine && auth.hasPermission('pages', 'manage'));
	const cards = $derived(shown ? shown.parts.flatMap((p) => (p.result ? [p.result] : [])) : []);
	const sources = $derived(shown ? sourcesOf(shown.parts) : []);
	const caption = $derived.by(() => {
		if (!shown) return '';
		const when = readOn(shown.taken_at);
		const taken = sources.length
			? m.pages_read_from({ sources: formatList(sources), when })
			: m.pages_read({ when });
		if (shown.owner) return `${m.pages_shared_by({ name: shown.owner })} · ${taken}`;
		return shown.shared ? `${m.pages_shared()} · ${taken}` : taken;
	});

	$effect(() => {
		void load();
	});
	// Not over a page that is there, which someone may be editing
	onAccessChange(() => {
		if (failed) void load();
	});
	$effect(() => {
		setCrumbs([
			{ label: m.nav_pages(), href: resolve('/pages') },
			{ label: shown?.title ?? m.pages_one() }
		]);
	});

	let left = false;
	onDestroy(() => (left = true));

	const asError = (err: unknown) => (err instanceof PageError ? err : new PageError('failed'));

	async function load() {
		failed = refused = unsaved = null;
		editing = false;
		try {
			shown = await getPage(id);
		} catch (err) {
			shown = null;
			failed = asError(err);
			if (failed.code === 'not_found') pages.forget(id);
		}
	}

	async function change(
		what: 'refresh' | 'undo',
		heading: string,
		send: (p: Page) => Promise<Page>
	) {
		if (!shown || busy) return;
		busy = what;
		refused = null;
		try {
			shown = await send(shown);
		} catch (err) {
			refused = { heading, error: asError(err) };
		} finally {
			busy = '';
		}
	}

	async function save(title: string, parts: PartEdit[]) {
		if (!shown || busy) return;
		busy = 'save';
		unsaved = null;
		try {
			shown = await editPage(shown, title, parts);
			editing = false;
		} catch (err) {
			unsaved = asError(err);
		} finally {
			busy = '';
		}
	}

	function closeSharing(shared: boolean | undefined) {
		sharing = false;
		if (shown && shared !== undefined) shown.shared = shared;
	}

	function edit() {
		refused = unsaved = null;
		editing = true;
	}

	async function remove() {
		const ok = await MmConfirmDialog.confirm({
			heading: m.pages_delete_heading(),
			body: shown?.shared ? m.pages_delete_body_shared() : m.pages_delete_body(),
			confirmLabel: m.pages_delete()
		});
		if (!ok) return;
		try {
			await deletePage(id);
			pages.forget(id);
			if (!left) await goto(resolve('/pages'));
		} catch (err) {
			refused = { heading: m.pages_not_deleted(), error: asError(err) };
		}
	}
</script>

{#if failed}
	<div class="page">
		{#if failed.code === 'no_permission' || failed.code === 'own_sign_in_required'}
			<NoAccess thing={m.pages_thing()} />
		{:else}
			<mm-empty-state
				heading={failed.code === 'not_found'
					? m.pages_not_found()
					: failed.code.endsWith('_data_access')
						? m.pages_closed()
						: m.pages_load_error()}
				description={failed.message}
				seed={9}
			>
				{#if failed.code === 'unreadable'}
					<mm-button slot="action" onclick={remove}>{m.pages_delete()}</mm-button>
				{:else}
					<mm-button slot="action" href={resolve('/pages')}>{m.pages_all()}</mm-button>
				{/if}
				{#if failed.code === 'lost_data_access'}
					<mm-button slot="action" variant="ghost" onclick={remove}>{m.pages_delete()}</mm-button>
				{/if}
			</mm-empty-state>
			{#if refused}
				<mm-callout tone="warning" heading={refused.heading}>{refused.error.message}</mm-callout>
			{/if}
		{/if}
	</div>
{:else if !shown}
	<div class="page"><mm-skeleton loading count={6}></mm-skeleton></div>
{:else if editing}
	<div class="page">
		<PageBrand brand={shown.brand}>
			<PageEditor
				page={shown}
				saving={busy === 'save'}
				error={unsaved}
				onsave={save}
				oncancel={() => (editing = false)}
				onreload={load}
			/>
		</PageBrand>
	</div>
{:else}
	<div class="page">
		<PageBrand brand={shown.brand} busy={busy !== ''}>
			<mm-page-header heading={shown.title} {caption}>
				{#if canManage}
					<mm-menu-button
						slot="actions"
						icon="more-horiz"
						icon-only
						label={m.pages_more()}
						onmm-select={(e: CustomEvent<{ value: string }>) =>
							e.detail.value === 'delete' && remove()}
					>
						<mm-menu>
							<mm-menu-item value="delete" icon="delete" danger>{m.pages_delete()}</mm-menu-item>
						</mm-menu>
					</mm-menu-button>
					{#if shown.can_undo}
						<mm-button
							slot="actions"
							class="undo"
							icon="undo"
							loading={busy === 'undo'}
							disabled={busy !== '' && busy !== 'undo'}
							onclick={() => change('undo', m.pages_not_undone(), undoPage)}
						>
							{m.pages_undo()}
						</mm-button>
					{/if}
					<mm-button slot="actions" icon="edit" disabled={busy !== ''} onclick={edit}>
						{m.common_edit()}
					</mm-button>
					<mm-button
						slot="actions"
						icon="refresh"
						loading={busy === 'refresh'}
						disabled={busy !== '' && busy !== 'refresh'}
						onclick={() => change('refresh', m.pages_not_refreshed(), refreshPage)}
					>
						{m.pages_refresh()}
					</mm-button>
					<mm-button
						slot="actions"
						icon="person-add"
						disabled={busy !== ''}
						onclick={() => (sharing = true)}
					>
						{m.pages_share()}
					</mm-button>
				{/if}
			</mm-page-header>

			{#if refused}
				<mm-callout tone="warning" heading={refused.heading}>
					{refused.error.message}
					{#if refused.error.code === 'changed'}
						<mm-button slot="actions" size="sm" onclick={load}>
							{m.pages_load_again()}
						</mm-button>
					{/if}
				</mm-callout>
			{/if}

			<PageBody parts={shown.parts} onedit={canManage ? edit : undefined} />

			{#if cards.some((c) => c.statement)}
				<footer><PageSources {cards} /></footer>
			{/if}
		</PageBrand>
		{#if sharing}
			<ShareDialog {id} onclose={closeSharing} />
		{/if}
	</div>
{/if}

<style>
	.page {
		display: grid;
		gap: var(--space-8);
		max-inline-size: 56rem;
		margin-inline: auto;
		min-inline-size: 0;
	}
	/* It comes and goes, so it stands where it moves none of the others from under a hand: first where they end the line, last where they start it */
	.undo {
		order: -1;
	}
	@media (max-width: 640px) {
		.undo {
			order: 1;
		}
	}
	footer {
		border-block-start: 1px solid var(--mm-rule);
		padding-block-start: var(--space-3);
	}
</style>
