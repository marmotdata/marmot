<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { onAccessChange } from '#lib/iam/myAccess.ts';
	import { getNeeds } from '#lib/home/api.ts';
	import {
		kindsInWords,
		moreNeeds,
		needTitle,
		needWhy,
		type Need,
		type NeedKind,
		type Needs
	} from '#lib/home/needs.ts';

	// What waits for whoever is looking, under the ask box on Home. It says that nothing does only when every kind they may see was read, and names those.
	let {
		nothingThere = '',
		quiet = false
	}: {
		/** What to say in place of "Nothing needs you" where there is nothing yet that could. */
		nothingThere?: string;
		/** Say nothing at all when nothing waits, as the page says it already. */
		quiet?: boolean;
	} = $props();

	const ICONS: Record<NeedKind, string> = {
		change: 'approval',
		pipeline: 'sync-problem',
		review: 'schedule'
	};

	let needs = $state<Needs | null>(null);
	let failed = $state(false);
	let more = $derived(needs ? moreNeeds(needs) : []);
	let unread = $derived(needs?.unread ?? []);

	const pageOf = (n: Need) =>
		n.kind === 'change'
			? resolve('/actions/[id]', { id: n.id })
			: n.kind === 'pipeline'
				? resolve('/runs/[id]', { id: n.id })
				: resolve('/knowledge/[id]', { id: n.id });
	const listOf = (kind: NeedKind) =>
		kind === 'change'
			? resolve('/actions')
			: kind === 'pipeline'
				? `${resolve('/runs')}?status=mine`
				: `${resolve('/knowledge/browse')}?show=review,mine&sort=review`;

	let turn = 0;
	async function load() {
		const mine = ++turn;
		try {
			const found = await getNeeds();
			if (mine !== turn) return;
			needs = found;
			failed = false;
		} catch {
			// What was read before may no longer be so
			if (mine !== turn) return;
			needs = null;
			failed = true;
		}
	}

	onAccessChange(load);
	onMount(() => {
		void load();
		const onVisible = () => {
			if (document.visibilityState === 'visible') void load();
		};
		document.addEventListener('visibilitychange', onVisible);
		return () => document.removeEventListener('visibilitychange', onVisible);
	});
</script>

{#snippet line(icon: string, heading: string, rest = '', retry = false)}
	<div class="line">
		<mm-icon name={icon} aria-hidden="true"></mm-icon>
		<p>
			<strong>{heading}</strong>
			{rest}
		</p>
		{#if retry}
			<mm-button size="sm" icon="refresh" onclick={load}>{m.home_retry()}</mm-button>
		{/if}
	</div>
{/snippet}

{#if failed}
	{@render line('error', m.home_needs_unread(), '', true)}
{:else if !needs}
	{#if !quiet}
		<div class="line" aria-busy="true"></div>
	{/if}
{:else if needs.rows.length > 0}
	<mm-section level={2} heading={m.home_needs_heading()}>
		<mm-list aria-label={m.home_needs_heading()}>
			{#each needs.rows as n (n.kind + n.id)}
				<mm-list-item secondary={needWhy(n)}>
					<mm-icon slot="start" name={ICONS[n.kind]} aria-hidden="true"></mm-icon>
					{needTitle(n)}
					<mm-button slot="end" size="sm" href={pageOf(n)}>
						{n.kind === 'pipeline' ? m.home_needs_open() : m.home_needs_review_action()}<span
							class="mm-visually-hidden"
						>
							&nbsp;{needTitle(n)}
						</span>
					</mm-button>
				</mm-list-item>
			{/each}
		</mm-list>
		{#if more.length > 0 || unread.length > 0}
			<div class="more">
				{#each more as { kind, label } (kind)}
					<mm-link href={listOf(kind)}>{label}</mm-link>
				{/each}
				{#if unread.length > 0}
					<mm-text variant="dense" tone="secondary">
						{m.home_needs_unread_some({ things: kindsInWords(unread) })}
					</mm-text>
				{/if}
			</div>
		{/if}
	</mm-section>
{:else if unread.length > 0}
	{@render line('error', m.home_needs_unread_some({ things: kindsInWords(unread) }), '', true)}
{:else if quiet}
	<!-- The setup list says what to do -->
{:else if nothingThere}
	{@render line('info', nothingThere)}
{:else if needs.looked.length > 0}
	{@render line(
		'check-circle',
		m.home_needs_none(),
		m.home_needs_looked({ things: kindsInWords(needs.looked.map((l) => l.kind)) })
	)}
{/if}

<style>
	.line {
		display: flex;
		align-items: center;
		gap: var(--space-3);
		min-block-size: var(--space-12);
		padding-block: var(--space-2);
		box-sizing: border-box;
		border-block: 1px solid var(--mm-rule);
	}
	.line p {
		flex: 1;
		margin: 0;
		color: var(--mm-text-2);
	}
	.line strong {
		color: var(--mm-text);
	}
	.line mm-icon {
		flex: none;
		color: var(--mm-text-3);
	}
	.more {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2) var(--space-5);
		padding-block-start: var(--space-3);
	}
</style>
