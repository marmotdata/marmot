<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { auth } from '#lib/stores/auth.ts';
	import { toast, type MmToaster } from '@marmotdata/elements/toast.js';
	import type { MmMenuButton } from '@marmotdata/elements/menu-button.js';
	import { toasts } from '#lib/stores/toast.ts';
	import { pluginLogo } from '#lib/plugins/logo.ts';
	import { formatNumber } from '#lib/utils/format.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { parse } from '#lib/connect/parse.ts';
	import {
		ignoreSuggestion,
		listSuggestions,
		nameOf,
		readingFor,
		restoreSuggestion,
		type SourceSuggestion
	} from '#lib/connect/suggestions.ts';

	interface Props {
		search?: string;
		// Which plugins can be picked now: none before they are loaded, as the form needs them
		allows: (pluginId: string) => boolean;
		// Without it the form for a new pipeline opens on what was picked
		onconnect?: (found: SourceSuggestion) => void;
		// Off in a drawer, which would cover the way to undo what was ignored
		menu?: boolean;
		// How many the search leaves, a pasted connection among them, so that the page does not say nothing matches
		count?: number;
	}

	let {
		search = '',
		allows,
		onconnect = (s) =>
			goto(resolve(`/pipelines/new?found=${encodeURIComponent(s.id)}` as '/pipelines/new')),
		menu = true,
		count = $bindable(0)
	}: Props = $props();

	const FEW = 3;
	const LOOK_AGAIN_MS = 5000;

	let found = $state<SourceSuggestion[]>([]);
	let all = $state(false);
	// The pipeline whose first run has still to say what there is
	let reading = $state('');
	let next: ReturnType<typeof setTimeout> | undefined;
	let query = $derived(search.trim().toLowerCase());
	let matching = $derived(
		found.filter(
			(s) =>
				allows(s.plugin_id) &&
				[s.name, s.plugin_id, s.address, s.seen.name, s.seen.host].some((t) =>
					t.toLowerCase().includes(query)
				)
		)
	);
	let shown = $derived(all || query ? matching : matching.slice(0, FEW));

	// An address with its password, typed or pasted in the search, is read in the browser as Ask Marmot reads one
	let pasted = $derived.by(() => {
		const read = parse(search);
		return read && allows(read.plugin) ? read : null;
	});

	$effect(() => {
		count = matching.length + (pasted ? 1 : 0);
	});

	async function load() {
		if (!auth.hasPermission('ingestion', 'manage') || !auth.hasPermission('assets', 'view')) return;
		clearTimeout(next);
		const waited = reading !== '';
		try {
			({ suggestions: found } = await listSuggestions());
			reading = found.length > 0 ? '' : await readingFor();
		} catch {
			// The plugins are there to pick from without it
			reading = '';
		}
		// Once more after the run has ended, as what it saw is saved a moment later
		if (!gone && found.length === 0 && (reading || waited)) next = setTimeout(load, LOOK_AGAIN_MS);
	}

	/** Opens the form on what was pasted. The password goes along in memory, as from the chat, and never in the address. */
	function connectPasted() {
		if (!pasted) return;
		assistant.keepPaste({ ...pasted, once: true });
		const query = new URLSearchParams({ plugin: pasted.plugin, schedule: 'daily' });
		goto(resolve(`/pipelines/new?${query}` as '/pipelines/new'));
	}

	function whereSeen(s: SourceSuggestion): string {
		const { address, seen } = s;
		const { name, host, image } = seen;
		if (seen.kind === 'file') {
			const place = seen.others
				? m.found_sources_in_files({
						file: name,
						repository: host,
						count: seen.others,
						formatted: formatNumber(seen.others)
					})
				: m.found_sources_in_file({ file: name, repository: host });
			return address ? m.found_sources_address_in_file({ address, place }) : place;
		}
		return image
			? m.found_sources_seen_image({ source: s.name, image, host })
			: m.found_sources_seen({ source: s.name, host });
	}

	let list = $state<HTMLElement>();
	// The row that got the focus after the one before it was ignored by keyboard, and the notice right behind it
	let focused = $state('');
	let behind = $state<MmToaster>();

	async function ignore(s: SourceSuggestion, byKeyboard: boolean) {
		const at = shown.findIndex((f) => f.id === s.id);
		try {
			await ignoreSuggestion(s.id);
			await load();
			focused = byKeyboard ? ((shown[at] ?? shown.at(-1))?.id ?? '') : '';
			await tick();
			const notice = toast({
				tone: 'success',
				message: m.found_sources_ignored({ name: nameOf(s) }),
				action: m.found_sources_undo(),
				duration: 8000,
				toaster: focused ? behind : undefined,
				onAction: () => restore(s)
			});
			if (!byKeyboard) return;
			if (focused) await focusRow(focused);
			else {
				await notice.updateComplete;
				notice.shadowRoot?.querySelector<HTMLElement>('[part=action]')?.focus();
			}
		} catch {
			toasts.error(m.found_sources_ignore_error());
		}
	}

	async function focusRow(id: string) {
		const button = list?.querySelector<MmMenuButton>(`[data-found="${CSS.escape(id)}"]`);
		await button?.updateComplete;
		button?.focus();
	}

	async function restore(s: SourceSuggestion) {
		try {
			await restoreSuggestion(s.id);
			await load();
		} catch {
			toasts.error(m.found_sources_undo_error());
		}
	}

	let gone = false;
	onMount(() => {
		void load();
		return () => {
			gone = true;
			clearTimeout(next);
		};
	});
</script>

{#if pasted}
	<div>
		<mm-button variant="secondary" onclick={connectPasted}>
			<mm-provider-logo slot="icon" provider={pluginLogo(pasted.plugin)} size="16" decorative
			></mm-provider-logo>
			{m.assistant_pasted_connect({ place: pasted.place })}
		</mm-button>
	</div>
{/if}
{#if shown.length > 0}
	<div class="mm-stack" style="--mm-gap: var(--space-1)">
		<mm-text variant="label" block>{m.found_sources_heading()}</mm-text>
		<mm-list bind:this={list} aria-label={m.found_sources_heading()}>
			{#each shown as s (s.id)}
				<mm-list-item interactive secondary={whereSeen(s)} onmm-activate={() => onconnect(s)}>
					<mm-provider-logo
						slot="start"
						provider={pluginLogo(s.plugin_id, s.icon)}
						size="20"
						decorative
					></mm-provider-logo>
					{nameOf(s)}
					{#if menu}<mm-menu-button
							slot="end"
							data-found={s.id}
							variant="ghost"
							size="sm"
							icon="more-horiz"
							icon-only
							label={m.found_sources_actions({ name: nameOf(s) })}
							placement="bottom-end"
						>
							<mm-menu
								label={m.found_sources_actions({ name: nameOf(s) })}
								onmm-select={(e: CustomEvent<{ item: HTMLElement }>) =>
									ignore(s, e.detail.item.matches(':focus-visible'))}
							>
								<mm-menu-item value="ignore" icon="visibility-off">
									{m.found_sources_ignore()}
								</mm-menu-item>
							</mm-menu>
						</mm-menu-button>{/if}
				</mm-list-item>
				{#if s.id === focused}<mm-toaster bind:this={behind}></mm-toaster>{/if}
			{/each}
		</mm-list>
		{#if shown.length < matching.length}
			<div>
				<mm-button size="sm" variant="ghost" onclick={() => (all = true)}>
					{m.found_sources_more({ count: matching.length - shown.length })}
				</mm-button>
			</div>
		{/if}
	</div>
{:else if reading && !query}
	<mm-text variant="dense" tone="secondary" block>
		{m.found_sources_reading({ pipeline: reading })}
	</mm-text>
{/if}
