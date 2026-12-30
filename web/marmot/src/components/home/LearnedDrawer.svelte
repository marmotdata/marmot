<script lang="ts">
	import '@marmotdata/elements/drawer.js';
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { columnList, sameIn, valueText } from '#components/schema/columnFacts.ts';
	import { fetchApi } from '#lib/api.ts';
	import type { Asset, RepeatedRows } from '#lib/assets/types.ts';
	import {
		ago,
		doubtWords,
		lessonWords,
		type Learned,
		type Lesson,
		type Question
	} from '#lib/home/learning.ts';
	import { assetRouteParams } from '#lib/mrn.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { formatRelativeTime } from '#lib/utils/format.ts';

	// What Marmot learned lately, and above it the guesses that only a person can settle, in the words and with the buttons of a table's own page.
	let {
		learned,
		onsettled,
		onclose
	}: {
		learned: Learned;
		/** Something was settled, by its line, so it is not asked again. */
		onsettled: (line: string) => void;
		onclose: () => void;
	} = $props();

	let busy = $state(false);
	let failed = $state(false);
	let said = $state('');
	let body: HTMLElement;

	const asks = $derived(learned.to_confirm);

	/** What was counted, by the line it is about. Nobody is asked to settle what they can't see the grounds of. */
	let grounds = $state.raw<Record<string, RepeatedRows>>({});
	onMount(async () => {
		const ids = [
			...new Set(learned.to_confirm.flatMap((q) => (q.what === 'repeats' && q.id ? [q.id] : [])))
		];
		const found = await Promise.all(
			ids.map(async (id) => {
				const res = await fetchApi(`/assets/${encodeURIComponent(id)}`).catch(() => null);
				const asset = res?.ok ? ((await res.json().catch(() => null)) as Asset | null) : null;
				return asset?.column_facts?.flatMap((f) => f.repeats ?? []) ?? [];
			})
		);
		grounds = Object.fromEntries(found.flat().map((r) => [r.id, r]));
	});

	/** Why Marmot thinks so. The table's own page says which numbers were compared. */
	function groundWords(q: Question, r: RepeatedRows): string {
		const said = {
			column: columnList(q.columns ?? []),
			value: valueText(r.value.value),
			when: sameIn(r)
		};
		return r.with
			? m.home_learned_twice({ ...said, other: valueText(r.with.value) })
			: m.home_learned_total(said);
	}

	const pageOf = (mrn: string | undefined) => {
		const route = mrn ? assetRouteParams(mrn) : null;
		return route ? resolve('/discover/[type]/[service]/[name]', route) : '';
	};

	async function settle(q: Question, right: boolean) {
		const at = asks.indexOf(q);
		busy = true;
		failed = false;
		said = '';
		const line = `/assets/table-facts/${encodeURIComponent(q.id!)}/${encodeURIComponent(q.line!)}`;
		const res = await (
			right ? fetchApi(`${line}/right`, { method: 'PUT' }) : fetchApi(line, { method: 'DELETE' })
		).catch(() => null);
		busy = false;
		if (!res?.ok) {
			failed = true;
			return;
		}
		said = m.home_learned_ask_done();
		onsettled(q.line!);
		await tick();
		// The button that was pressed is gone: on to the next one, or to what comes after
		const next = body.querySelectorAll<HTMLElement>('[data-ask]');
		(next[Math.min(at, next.length - 1)] ?? body).focus();
	}
</script>

{#snippet words(l: Lesson)}
	{#each lessonWords(l) as piece, i (i)}
		{@const href = pageOf(piece.mrn)}
		{#if href}<mm-link {href}>{piece.text}</mm-link>{:else}{piece.text}{/if}
	{/each}
{/snippet}

<mm-drawer open dismissible heading={m.home_learned_title()} onmm-close={onclose}>
	<div class="learned" tabindex="-1" bind:this={body}>
		<p class="mm-visually-hidden" role="status">{said}</p>
		{#if failed}
			<mm-callout tone="danger">{m.home_learned_failed()}</mm-callout>
		{/if}
		{#if asks.length > 0}
			<section aria-labelledby="learned-ask">
				<h3 id="learned-ask">{m.home_learned_ask()}</h3>
				<ul>
					{#each asks as q, i (i)}
						{@const ground = q.line ? grounds[q.line] : undefined}
						{@const may = !!q.may_confirm && !!q.id && (q.what === 'join' || !!ground)}
						<li>
							<p>{@render words(q)}</p>
							{#if q.what === 'join'}
								<p class="from">{doubtWords(q)}</p>
							{:else if ground}
								<p class="from">{groundWords(q, ground)}</p>
								{#if ground.differs?.length}
									<p class="from">
										{m.schema_known_same_differs({ columns: columnList(ground.differs) })}
									</p>
								{/if}
							{/if}
							{#if may}
								<div class="answers">
									<mm-button
										size="sm"
										icon="check"
										data-ask
										disabled={busy}
										onclick={() => settle(q, true)}
									>
										{m.schema_known_right()}
									</mm-button>
									<mm-button
										size="sm"
										variant="ghost"
										icon="close"
										disabled={busy}
										onclick={() => settle(q, false)}
									>
										{m.schema_known_not_right()}
									</mm-button>
								</div>
							{/if}
						</li>
					{/each}
				</ul>
			</section>
		{/if}
		{#if learned.newest.length > 0}
			<section aria-labelledby="learned-lately">
				<h3 id="learned-lately">{m.home_learned_lately()}</h3>
				<ul>
					{#each learned.newest as l, i (i)}
						<li>
							<p>{@render words(l)}</p>
							<p class="from">
								{#if l.standing === 'likely'}
									{m.home_learned_likely()}, <time datetime={l.at}>{ago(l.at)}</time>
								{:else if l.confirmed}
									<time datetime={l.at}>
										{m.schema_known_confirmed({ name: l.confirmed.by, day: ago(l.at) })}
									</time>
								{:else}
									<time datetime={l.at}>{formatRelativeTime(l.at)}</time>
								{/if}
							</p>
						</li>
					{/each}
				</ul>
			</section>
		{:else if asks.length === 0}
			<p class="from">{m.home_learned_none()}</p>
		{/if}
	</div>
</mm-drawer>

<style>
	.learned {
		display: grid;
		gap: var(--space-6);
		font: var(--text-dense);
		overflow-wrap: anywhere;
		outline: none;
	}
	h3 {
		margin: 0;
		padding-block-end: var(--space-1);
		font: var(--text-label);
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: grid;
		gap: var(--space-1);
		padding-block: var(--space-3);
		border-block-start: 1px solid var(--mm-rule);
	}
	p {
		margin: 0;
	}
	.answers {
		display: flex;
		gap: var(--space-2);
	}
	.from {
		color: var(--mm-text-2);
		font: var(--text-caption);
	}
</style>
