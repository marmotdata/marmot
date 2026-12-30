<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { onAccessChange } from '#lib/iam/myAccess.ts';
	import { getNeeds } from '#lib/home/api.ts';
	import { assetRouteParams } from '#lib/mrn.ts';
	import { formatRelativeTime } from '#lib/utils/format.ts';
	import {
		failedTitle,
		kindsInWords,
		moreNeeds,
		needTitle,
		needWhy,
		type FailedJob,
		type Need,
		type NeedKind,
		type Needs
	} from '#lib/home/needs.ts';

	// What waits for whoever is looking, under the ask box on Home. It says that nothing does only when every kind they may see was read, and never that all is well. A job of the catalog that failed is told of in one line.
	let {
		nothingThere = '',
		quiet = false,
		asking = false
	}: {
		/** What to say in place of "Nothing waits for you" where there is nothing yet that could. */
		nothingThere?: string;
		/** Say nothing at all when nothing waits, as the page says it already. */
		quiet?: boolean;
		/** Something waits elsewhere on the page, or that isn't known yet. The line then stays empty and keeps its room. */
		asking?: boolean;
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
	const jobPage = (job: FailedJob) => {
		const route = assetRouteParams(job.mrn);
		return route ? resolve('/discover/[type]/[service]/[name]', route) : undefined;
	};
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
			<mm-button size="sm" variant="ghost" icon="refresh" onclick={load}>
				{m.home_retry()}
			</mm-button>
		{/if}
	</div>
{/snippet}

{#snippet jobFailed(job: FailedJob)}
	<div class="line">
		<mm-icon name="error" aria-hidden="true"></mm-icon>
		<p>
			<mm-link href={jobPage(job)}>{failedTitle(job)}</mm-link>
			<time datetime={job.at}>{formatRelativeTime(job.at)}</time>
		</p>
	</div>
{/snippet}

{#if failed}
	{@render line('error', m.home_needs_unread(), '', true)}
{:else if !needs}
	{#if !quiet}
		<div class="line" aria-busy="true"></div>
	{/if}
{:else if needs.rows.length > 0}
	<section aria-labelledby="needs-you">
		<h2 id="needs-you">{m.home_needs_heading()}</h2>
		<ul>
			{#each needs.rows as n (n.kind + n.id)}
				<li>
					<mm-icon name={ICONS[n.kind]} aria-hidden="true"></mm-icon>
					<span class="what">
						<strong>{needTitle(n)}</strong>
						<span class="why">{needWhy(n)}</span>
					</span>
					<mm-button size="sm" href={pageOf(n)}>
						{n.kind === 'pipeline' ? m.home_needs_open() : m.home_needs_review_action()}<span
							class="mm-visually-hidden"
						>
							&nbsp;{needTitle(n)}
						</span>
					</mm-button>
				</li>
			{/each}
		</ul>
		{#if more.length > 0 || unread.length > 0}
			<div class="more">
				{#each more as { kind, label } (kind)}
					<mm-link href={listOf(kind)}>{label}</mm-link>
				{/each}
				{#if unread.length > 0}
					<span class="why">{m.home_needs_unread_some({ things: kindsInWords(unread) })}</span>
				{/if}
			</div>
		{/if}
	</section>
	{#if needs.failed}{@render jobFailed(needs.failed)}{/if}
{:else if needs.failed}
	{@render jobFailed(needs.failed)}
	{#if unread.length > 0}
		{@render line('error', m.home_needs_unread_some({ things: kindsInWords(unread) }), '', true)}
	{/if}
{:else if unread.length > 0}
	{@render line('error', m.home_needs_unread_some({ things: kindsInWords(unread) }), '', true)}
{:else if quiet}
	<!-- The setup list says what to do -->
{:else if nothingThere}
	{@render line('info', nothingThere)}
{:else if asking}
	<div class="line"></div>
{:else if needs.looked.length > 0}
	{@render line('inbox', m.home_needs_none())}
{/if}

<style>
	/* One quiet line where nothing waits, so that the page below keeps the room */
	.line {
		display: flex;
		align-items: center;
		justify-content: center;
		gap: var(--space-2);
		min-block-size: var(--space-6);
		font: var(--text-caption);
		color: var(--mm-text-2);
	}
	.line p {
		margin: 0;
	}
	strong {
		font-weight: 600;
		color: var(--mm-text);
	}
	mm-icon {
		flex: none;
		color: var(--mm-text-3);
	}
	h2 {
		margin: 0;
		padding-block-end: var(--space-1);
		font: var(--text-label);
		color: var(--mm-text);
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: flex;
		align-items: center;
		gap: var(--space-3);
		padding-block: var(--space-1);
		font: var(--text-dense);
		border-block-start: 1px solid var(--mm-rule);
	}
	li:last-child {
		border-block-end: 1px solid var(--mm-rule);
	}
	.what {
		display: flex;
		flex: 1;
		flex-wrap: wrap;
		column-gap: var(--space-2);
		min-inline-size: 0;
		overflow-wrap: anywhere;
	}
	.why {
		color: var(--mm-text-2);
	}
	.more {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-5);
		padding-block-start: var(--space-2);
		font: var(--text-caption);
	}
</style>
