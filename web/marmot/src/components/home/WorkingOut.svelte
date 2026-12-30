<script lang="ts">
	import { onMount } from 'svelte';
	import { fetchApi } from '#lib/api.ts';
	import { listQueryHistory } from '#lib/dataquery/api.ts';
	import { firstRead, type CatalogCounts, type FirstRead, type SetupRun } from '#lib/home/setup.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';

	// What Marmot is doing with the first sources of a new server, in the numbers of its runs and of its own queries. It says nothing when nothing is under way.
	interface Props {
		/** Whether this person may see queries, the ones Marmot counts with among them. */
		canQuery: boolean;
		/** A first read has ended, so the page has more to show. */
		onread: () => void;
	}
	let { canQuery, onread }: Props = $props();

	const AGAIN_MS = 3000;
	// Counting starts a little after the read, and each query takes its time
	const COUNTING_MS = 30 * 1000;
	/** With as many runs behind it no Marmot is new, and whether a read is the first cannot be told. */
	const RUNS = 50;

	let read = $state<FirstRead | null>(null);
	let total = $state(0);
	let counted = $state(0);
	let timer: ReturnType<typeof setTimeout> | undefined;
	let gone = false;

	const count = (n: number) => ({ count: n, formatted: formatNumber(n) });

	async function json<T>(path: string): Promise<T | null> {
		const res = await fetchApi(path).catch(() => null);
		return res?.ok ? ((await res.json()) as T) : null;
	}

	async function look() {
		clearTimeout(timer);
		const runs = (await json<{ runs?: SetupRun[] }>(`/ingestion/runs?limit=${RUNS}`))?.runs ?? [];
		const before = read?.phase;
		const now = runs.length < RUNS ? firstRead(runs, Date.now()) : null;
		if (now?.phase === 'writing') {
			const sum = await json<CatalogCounts>('/assets/summary');
			total = Object.values(sum?.types ?? {}).reduce((n, t) => n + (t.count ?? 0), 0);
		}
		const history =
			canQuery && now?.phase === 'read'
				? await listQueryHistory({ caller: 'marmot:marmot', source: now.name, limit: 1 }).catch(
						() => null
					)
				: null;
		if (gone) return;
		const last = history?.queries[0];
		const counting =
			!!last && Date.now() - new Date(last.completed_at ?? Date.now()).getTime() < COUNTING_MS;
		counted = counting ? history!.total : 0;
		read = now;
		if (before && before !== 'read' && now?.phase !== before && (!now || now.phase === 'read'))
			onread();
		if (now) timer = setTimeout(look, AGAIN_MS);
	}

	onMount(() => {
		void look();
		return () => {
			gone = true;
			clearTimeout(timer);
		};
	});

	let doing = $derived.by(() => {
		if (!read) return '';
		const { phase, name, things } = read;
		if (phase === 'connecting') return m.home_working_connecting({ name });
		if (phase === 'reading') return m.home_working_reading({ name });
		if (phase === 'writing') return m.home_working_writing({ name });
		return things
			? m.home_working_found({ name, ...count(things) })
			: m.home_working_read({ name });
	});
	let beside = $derived.by(() => {
		if (!read) return '';
		if (read.phase === 'read') return read.links ? m.home_working_links(count(read.links)) : '';
		return read.phase === 'writing' && total ? m.home_working_so_far(count(total)) : '';
	});
	let after = $derived.by(() => {
		if (counted) return m.home_working_counting(count(counted));
		return read?.others ? m.home_working_others(count(read.others)) : '';
	});
</script>

<!-- Only a new phase is read out, not every number on the way -->
<p class="mm-visually-hidden" role="status">{doing}</p>
{#if read}
	<div class="working">
		<p><span aria-hidden="true">{doing}</span> {beside}</p>
		{#if after}<p>{after}</p>{/if}
	</div>
{/if}

<style>
	.working {
		text-align: center;
		font: var(--text-dense);
		font-variant-numeric: tabular-nums;
		color: var(--mm-text-2);
	}
	.working p {
		margin: 0;
	}
	.working span {
		color: var(--mm-text);
	}
</style>
