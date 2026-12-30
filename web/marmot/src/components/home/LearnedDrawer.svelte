<script lang="ts">
	import '@marmotdata/elements/drawer.js';
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import { columnList, sameIn, valueText } from '#components/schema/columnFacts.ts';
	import { fetchApi } from '#lib/api.ts';
	import { ignoreSuggestion } from '#lib/connect/suggestions.ts';
	import type { Asset, RepeatedRows } from '#lib/assets/types.ts';
	import {
		ago,
		doubtWords,
		lessonWords,
		wouldHelpWords,
		type Learned,
		type Lesson,
		type Question,
		type WouldHelp
	} from '#lib/home/learning.ts';
	import { assetRouteParams } from '#lib/mrn.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber, formatRelativeTime } from '#lib/utils/format.ts';

	// What Marmot learned lately, and above it what only a person can settle: a source worth connecting, and guesses in the words and with the buttons of a table's own page.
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
	const help = $derived(learned.would_help);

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

	const settle = (q: Question, right: boolean) => {
		const line = `/assets/table-facts/${encodeURIComponent(q.id!)}/${encodeURIComponent(q.line!)}`;
		return answer(
			q.line!,
			asks.indexOf(q) + (help ? 1 : 0),
			m.home_learned_ask_done(),
			async () => {
				const res = await (right
					? fetchApi(`${line}/right`, { method: 'PUT' })
					: fetchApi(line, { method: 'DELETE' }));
				return res.ok;
			}
		);
	};

	const refuse = (w: WouldHelp) =>
		answer(w.id, 0, m.found_sources_ignored({ name: w.name }), async () => {
			await ignoreSuggestion(w.id);
			return true;
		});

	/** Sends an answer to what stands `at` that place among those with an answer, and goes on to the next. */
	async function answer(line: string, at: number, done: string, send: () => Promise<boolean>) {
		busy = true;
		failed = false;
		said = '';
		const sent = await send().catch(() => false);
		busy = false;
		if (!sent) {
			failed = true;
			return;
		}
		said = done;
		onsettled(line);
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
		{#if asks.length > 0 || help}
			<section aria-labelledby="learned-ask">
				<h3 id="learned-ask">{m.home_learned_ask()}</h3>
				<ul>
					{#if help}
						<li>
							<p>{wouldHelpWords(help)}</p>
							<p class="from">
								{m.home_learned_point_help({
									name: help.name,
									readable: formatNumber(help.readable)
								})}
							</p>
							<div class="answers">
								<mm-button
									size="sm"
									icon="link"
									data-ask
									disabled={busy}
									href={`${resolve('/pipelines/new')}?plugin=${encodeURIComponent(help.plugin_id)}`}
								>
									{m.home_learned_connect()}
								</mm-button>
								<mm-button
									size="sm"
									variant="ghost"
									icon="close"
									disabled={busy}
									onclick={() => refuse(help)}
								>
									{m.home_learned_suggest_not()}
								</mm-button>
							</div>
						</li>
					{/if}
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
		{:else if asks.length === 0 && !help}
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
