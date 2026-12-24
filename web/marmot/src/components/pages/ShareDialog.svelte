<script lang="ts">
	import '@marmotdata/elements/combobox.js';
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { fetchApi } from '#lib/api.ts';
	import { copyText } from '#lib/document/format.ts';
	import {
		getSharing,
		PageError,
		sharePage,
		unsharePage,
		type Share,
		type Sharing
	} from '#lib/pages/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';

	// Who may open a page. Picking a name is all it takes: it is shared at once and the page's address is copied, to be sent however they talk.
	let { id, onclose }: { id: string; onclose: () => void } = $props();

	type Found = {
		id: string;
		name: string;
		type: 'user' | 'team';
		username?: string;
		email?: string;
	};

	let sharing = $state<Sharing | null>(null);
	let failed = $state('');
	let refused = $state('');
	let said = $state('');
	let busy = $state('');
	let picker = $state<(HTMLElement & { value: string }) | null>(null);
	const found: Record<string, Found> = {};
	const key = (kind: string, id: string) => `${kind}:${id}`;
	const me = auth.getCurrentUserId();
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

	const message = (err: unknown) =>
		(err instanceof PageError ? err : new PageError('failed')).message;

	async function search(query: string, signal: AbortSignal) {
		if (!query.trim()) return [];
		const res = await fetchApi(`/owners/search?q=${encodeURIComponent(query)}&limit=20`, {
			signal
		});
		if (!res.ok) throw new Error(res.statusText);
		const has = new Set(sharing?.shares.map((s) => key(s.kind, s.id)));
		return (((await res.json()).owners ?? []) as Found[])
			.filter((o) => o.id !== me && !has.has(key(o.type, o.id)))
			.map((o) => {
				found[key(o.type, o.id)] = o;
				return {
					value: key(o.type, o.id),
					label: o.name || o.username || '',
					description: o.type === 'user' ? o.email || o.username : m.pages_share_team(),
					icon: o.type === 'team' ? 'groups' : 'person'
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
			sharing = await sharePage(id, who.type, who.id);
			const name = who.name || who.username || '';
			said = copied ? m.pages_share_done({ name }) : m.pages_share_done_only({ name });
		} catch (err) {
			refused = message(err);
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

	async function copy() {
		refused = '';
		said = (await copyText(address)) ? m.pages_share_copied() : address;
	}
</script>

<mm-dialog
	open
	heading={m.pages_share_heading()}
	description={m.pages_share_body()}
	onmm-close={onclose}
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
								label={m.pages_share_remove({ name: share.name })}
								loading={busy === key(share.kind, share.id)}
								onclick={() => remove(share)}
							>
								{m.pages_remove()}
							</mm-button>
						</mm-list-item>
					{/each}
				</mm-list>
			{/if}
			{#if sharing.found}
				<mm-text variant="caption" tone="secondary" block>
					{m.pages_share_found({ why: sharing.found })}
				</mm-text>
			{/if}
		{/if}
		<mm-text variant="dense" role="status" block hidden={!said}>{said}</mm-text>
	</div>
	<mm-button slot="footer" icon="link" onclick={copy}>{m.pages_share_copy()}</mm-button>
</mm-dialog>
