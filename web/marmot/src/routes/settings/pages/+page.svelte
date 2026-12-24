<script lang="ts">
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import type { MmSwitchDetail } from '@marmotdata/elements/classes/switch.js';
	import { onMount } from 'svelte';
	import { allowLinks, closePage, openPages, PageError } from '#lib/pages/api.ts';
	import type { OpenPage, OpenPages } from '#lib/pages/api.ts';
	import { linkState } from '#lib/pages/figures.ts';
	import { m } from '#lib/paraglide/messages.js';
	import PageLook from '#components/pages/PageLook.svelte';
	import { formatList } from '#lib/utils/format.ts';

	// Who may show a page to whom: whether links for people outside Marmot are allowed, and every page that someone besides its owner may open.
	let open = $state<OpenPages | null>(null);
	let failed = $state<PageError | null>(null);
	let refused = $state('');
	let saving = $state(false);
	let toggle = $state<(HTMLElement & { checked: boolean }) | null>(null);

	onMount(load);

	const asError = (err: unknown) => (err instanceof PageError ? err : new PageError('failed'));

	async function load() {
		failed = null;
		try {
			open = await openPages();
		} catch (err) {
			failed = asError(err);
		}
	}

	async function change(send: () => Promise<OpenPages>) {
		if (saving) return;
		saving = true;
		refused = '';
		try {
			open = await send();
		} catch (err) {
			refused = asError(err).message;
		} finally {
			saving = false;
			if (toggle && open) toggle.checked = open.links_allowed;
		}
	}

	async function allow(allowed: boolean) {
		const links = open?.pages.filter((p) => p.link).length ?? 0;
		if (!allowed && links > 0) {
			const ok = await MmConfirmDialog.confirm({
				heading: m.settings_pages_off_heading({ count: links }),
				body: m.settings_pages_off_body(),
				confirmLabel: m.settings_pages_off()
			});
			if (!ok) {
				if (toggle) toggle.checked = true;
				return;
			}
		}
		await change(() => allowLinks(allowed));
	}

	async function stop(page: OpenPage) {
		const ok = await MmConfirmDialog.confirm({
			heading: m.settings_pages_stop_heading({ title: page.title }),
			body: m.settings_pages_stop_body({ owner: page.owner }),
			confirmLabel: m.settings_pages_stop()
		});
		if (ok) await change(() => closePage(page.id));
	}

	function said(page: OpenPage): string {
		const who = [
			page.people ? m.settings_pages_people({ count: page.people }) : '',
			page.teams ? m.settings_pages_teams({ count: page.teams }) : ''
		].filter(Boolean);
		return [
			page.owner,
			who.length ? m.settings_pages_with({ who: formatList(who) }) : '',
			page.link ? linkState(page.link) : ''
		]
			.filter(Boolean)
			.join(' · ');
	}
</script>

<svelte:head>
	<title>{m.settings_pages()} · {m.settings_title()}</title>
</svelte:head>

<mm-page-header heading={m.settings_pages()}></mm-page-header>

<PageLook />

{#if failed}
	<mm-callout tone="danger" heading={m.settings_pages_error()}>
		{failed.message}
		<mm-button slot="actions" size="sm" icon="refresh" onclick={load}>{m.common_retry()}</mm-button>
	</mm-callout>
{:else if !open}
	<mm-skeleton loading count={4}></mm-skeleton>
{:else}
	<mm-switch
		class="links"
		bind:this={toggle}
		label={m.settings_pages_allow()}
		description={m.settings_pages_allow_description()}
		checked={open.links_allowed}
		disabled={saving}
		onmm-change={(e: CustomEvent<MmSwitchDetail>) => allow(e.detail.checked)}
	></mm-switch>
	{#if refused}
		<mm-callout tone="danger" urgent>{refused}</mm-callout>
	{/if}
	{#if open.pages.length}
		<mm-section heading={m.settings_pages_open()}>
			<mm-list aria-label={m.settings_pages_open()}>
				{#each open.pages as page (page.id)}
					<mm-list-item secondary={said(page)}>
						{page.title}
						<mm-button
							slot="end"
							size="sm"
							variant="ghost"
							disabled={saving}
							onclick={() => stop(page)}
						>
							{m.settings_pages_stop()}<span class="mm-visually-hidden">&nbsp;{page.title}</span>
						</mm-button>
					</mm-list-item>
				{/each}
			</mm-list>
		</mm-section>
	{/if}
{/if}

<style>
	/* Who can open a page is another matter than how it looks */
	.links {
		margin-block-start: var(--space-6);
	}
</style>
