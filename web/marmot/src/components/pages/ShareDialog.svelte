<script lang="ts">
	import '@marmotdata/elements/combobox.js';
	import '@marmotdata/elements/copy-value.js';
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { copyText } from '#lib/document/format.ts';
	import {
		because,
		endLink,
		findPeople,
		getSharing,
		makeLink,
		PageError,
		refusalText,
		sharePage,
		unsharePage,
		type Share,
		type Someone,
		type SharingLink,
		type Sharing
	} from '#lib/pages/api.ts';
	import { linkState } from '#lib/pages/figures.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';

	// Who may open a page. Picking a name is all it takes: it is shared at once and the page's address is copied, to be sent however they talk.
	let { id, onclose }: { id: string; onclose: (shared: boolean | undefined) => void } = $props();

	let sharing = $state<Sharing | null>(null);
	let failed = $state('');
	let refused = $state('');
	let said = $state('');
	let busy = $state('');
	let days = $state('7');
	/** The link just made, which is shown this once. */
	let made = $state('');
	let madeCopied = $state(false);
	/** Whether it took the place of another. */
	let replaced = $state(false);
	let picker = $state<(HTMLElement & { value: string }) | null>(null);
	/** Takes the focus when the button that had it is gone. */
	let linkSection = $state<HTMLElement | null>(null);
	const found: Record<string, Someone> = {};
	const key = (kind: string, id: string) => `${kind}:${id}`;
	const uid = $props.id();
	const address = $derived(new URL(resolve('/pages/[id]', { id }), location.href).href);

	onMount(load);

	async function load() {
		failed = '';
		try {
			sharing = await getSharing(id);
		} catch (err) {
			failed = message(err);
		}
	}

	const isShared = (s: Sharing) => s.shares.length > 0 || !!s.link.current;
	const message = (err: unknown) =>
		(err instanceof PageError ? err : new PageError('failed')).message;

	async function search(query: string, signal: AbortSignal) {
		const people = await findPeople(id, query, signal);
		return people.map((o) => {
			found[key(o.kind, o.id)] = o;
			return {
				value: key(o.kind, o.id),
				label: o.name,
				description: o.kind === 'team' ? m.pages_share_team() : o.username,
				icon: o.kind === 'team' ? 'groups' : 'person'
			};
		});
	}

	async function add(e: CustomEvent<{ value: string }>) {
		const who = found[e.detail.value];
		if (!who || busy) return;
		busy = e.detail.value;
		said = refused = '';
		// Copied first, since a browser only allows it in the moment of the click
		const copied = await copyText(address);
		try {
			sharing = await sharePage(id, who.kind, who.id);
			const added = sharing.shares.find((s) => s.kind === who.kind && s.id === who.id);
			const done =
				who.kind === 'team' && !added?.beyond
					? m.pages_share_done_team({ name: who.name })
					: m.pages_share_done({ name: who.name });
			said = copied ? `${done} ${m.pages_share_copied()}.` : done;
		} catch (err) {
			refused =
				err instanceof PageError && err.code === 'cannot_show_data'
					? m.pages_share_no_data({ name: who.name })
					: message(err);
		} finally {
			busy = '';
			await tick();
			if (picker) picker.value = '';
		}
	}

	async function remove(share: Share) {
		if (busy) return;
		busy = key(share.kind, share.id);
		said = refused = '';
		try {
			sharing = await unsharePage(id, share);
			picker?.focus();
		} catch (err) {
			refused = message(err);
		} finally {
			busy = '';
		}
	}

	/** Makes a link, in place of the one there is. */
	async function newLink() {
		if (busy) return;
		busy = 'link';
		said = refused = '';
		try {
			const before = sharing?.link.current;
			const { token, sharing: now } = await makeLink(id, before?.days ?? Number(days));
			sharing = now;
			replaced = !!before;
			made = new URL(`${resolve('/p')}#${token}`, location.href).href;
			madeCopied = await copyText(made);
		} catch (err) {
			refused = message(err);
			// What stands against it is said where the button was
			if (err instanceof PageError && ['no_link', 'links_off'].includes(err.code)) {
				refused = '';
				await load();
			}
		} finally {
			busy = '';
			await tick();
			linkSection?.focus();
		}
	}

	async function stopLink() {
		if (busy) return;
		busy = 'end';
		said = refused = '';
		try {
			sharing = await endLink(id);
			made = '';
			said = m.pages_link_ended();
		} catch (err) {
			refused = message(err);
		} finally {
			busy = '';
			await tick();
			linkSection?.focus();
		}
	}

	async function copy() {
		refused = '';
		said = (await copyText(address)) ? m.pages_share_copied() : address;
	}
</script>

{#snippet outside(link: SharingLink)}
	<section
		bind:this={linkSection}
		class="mm-stack outside"
		style="--mm-gap: var(--space-2)"
		tabindex="-1"
		aria-labelledby="{uid}-outside"
	>
		<mm-text id="{uid}-outside" variant="label" block>{m.pages_link_heading()}</mm-text>
		{#if !link.allowed}
			<mm-text variant="dense" tone="secondary" block>
				{#if auth.hasPermission('users', 'manage')}
					{m.pages_link_off()}
					<mm-link href={resolve('/settings/pages')}>{m.pages_link_allow()}</mm-link>
				{:else}
					{m.pages_link_off_ask()}
				{/if}
			</mm-text>
		{:else if link.current}
			{#if made}
				<mm-copy-value label={m.pages_link_heading()} hide-label truncate value={made}
				></mm-copy-value>
				<mm-text variant="dense" role="status" block>
					{madeCopied ? m.pages_link_made_copied() : m.pages_link_made()}
					{#if replaced}{m.pages_link_replaced()}{/if}
				</mm-text>
			{/if}
			<div class="row">
				<mm-text variant="dense" tone="secondary">
					{link.refused
						? `${m.pages_link_blocked()} ${refusalText(link.refused)}`
						: made
							? linkState(link.current)
							: `${linkState(link.current)}. ${m.pages_link_new_ends()}`}
				</mm-text>
				<span class="buttons">
					{#if !made && !link.refused}
						<mm-button size="sm" variant="ghost" loading={busy === 'link'} onclick={newLink}>
							{m.pages_link_new()}
						</mm-button>
					{/if}
					<mm-button size="sm" variant="ghost" loading={busy === 'end'} onclick={stopLink}>
						{m.pages_link_end()}
					</mm-button>
				</span>
			</div>
		{:else if link.refused}
			<mm-text variant="dense" tone="secondary" block>
				{m.pages_link_refused()}
				{refusalText(link.refused)}
			</mm-text>
		{:else}
			<mm-text variant="dense" tone="secondary" block>{m.pages_link_anyone()}</mm-text>
			<div class="row">
				<mm-segmented-control
					size="sm"
					label={m.pages_link_lasts()}
					hide-label
					value={days}
					onmm-change={(e: CustomEvent<{ value: string }>) => (days = e.detail.value)}
				>
					{#each ['7', '30'] as n (n)}
						<mm-segment value={n}>{m.pages_link_days({ days: n })}</mm-segment>
					{/each}
				</mm-segmented-control>
				<mm-button icon="link" loading={busy === 'link'} onclick={newLink}>
					{m.pages_link_make()}
				</mm-button>
			</div>
		{/if}
	</section>
{/snippet}

<mm-dialog
	open
	heading={m.pages_share_heading()}
	description={m.pages_share_body()}
	onmm-close={() => onclose(sharing ? isShared(sharing) : undefined)}
>
	<div class="mm-stack" style="--mm-gap: var(--space-4)">
		<mm-combobox
			bind:this={picker}
			label={m.pages_share_add()}
			loader={search}
			style="inline-size: 100%"
			onmm-change={add}
		></mm-combobox>
		{#if failed}
			<mm-callout tone="danger" heading={m.pages_share_error()}>
				{failed}
				<mm-button slot="actions" size="sm" onclick={load}>{m.common_retry()}</mm-button>
			</mm-callout>
		{:else if !sharing}
			<mm-skeleton loading count={2}></mm-skeleton>
		{:else}
			{#if refused}
				<mm-callout tone="warning" urgent>{refused}</mm-callout>
			{/if}
			{#if sharing.shares.length}
				<mm-list dense aria-label={m.pages_share_people()}>
					{#each sharing.shares as share (key(share.kind, share.id))}
						<mm-list-item>
							<mm-avatar
								slot="start"
								name={share.name}
								src={share.picture ?? ''}
								kind={share.kind === 'team' ? 'team' : 'person'}
								size="20"
								decorative
							></mm-avatar>
							{share.name}
							<mm-button
								slot="end"
								size="sm"
								variant="ghost"
								icon="close"
								icon-only
								label={m.pages_share_remove({ name: share.name })}
								loading={busy === key(share.kind, share.id)}
								onclick={() => remove(share)}
							></mm-button>
						</mm-list-item>
					{/each}
				</mm-list>
			{/if}
			{#if sharing.found && !(sharing.link.allowed && sharing.link.refused?.for === 'data')}
				<mm-text variant="caption" tone="secondary" block>
					{m.pages_share_found({ why: because(sharing.found) })}
				</mm-text>
			{/if}
			{#if sharing.words_hidden}
				<mm-text variant="caption" tone="secondary" block>{m.pages_share_words_hidden()}</mm-text>
			{/if}
			{@render outside(sharing.link)}
		{/if}
		<mm-text variant="dense" role="status" block hidden={!said}>{said}</mm-text>
	</div>
	<mm-button slot="footer" icon="link" onclick={copy}>{m.pages_share_copy()}</mm-button>
</mm-dialog>

<style>
	.outside {
		outline: none;
		border-block-start: 1px solid var(--mm-rule);
		padding-block-start: var(--space-4);
	}
	.buttons {
		display: flex;
		margin-inline-start: auto;
	}
	.row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-3);
	}
</style>
