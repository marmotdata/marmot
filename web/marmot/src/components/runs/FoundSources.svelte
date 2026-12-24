<script lang="ts">
	import { onMount } from 'svelte';
	import { auth } from '#lib/stores/auth.ts';
	import { toast } from '@marmotdata/elements/toast.js';
	import { toasts } from '#lib/stores/toast.ts';
	import { pluginLogo } from '#lib/plugins/logo.ts';
	import { formatNumber } from '#lib/utils/format.ts';
	import { m } from '#lib/paraglide/messages.js';
	import {
		ignoreSuggestion,
		listSuggestions,
		nameOf,
		restoreSuggestion,
		type SourceSuggestion
	} from '#lib/connect/suggestions.ts';

	interface Props {
		search: string;
		// Which plugins can be picked now: none before they are loaded, as the form needs them
		allows: (pluginId: string) => boolean;
		onconnect: (found: SourceSuggestion) => void;
		// How many the search leaves, so that the page does not say nothing matches
		count?: number;
	}

	let { search, allows, onconnect, count = $bindable(0) }: Props = $props();

	const FEW = 3;

	let found = $state<SourceSuggestion[]>([]);
	let all = $state(false);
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

	$effect(() => {
		count = matching.length;
	});

	async function load() {
		if (!auth.hasPermission('ingestion', 'manage') || !auth.hasPermission('assets', 'view')) return;
		try {
			({ suggestions: found } = await listSuggestions());
		} catch {
			// The plugins are there to pick from without it
		}
	}

	function whereSeen({ address, seen }: SourceSuggestion): string {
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
			? m.found_sources_seen_image({ name, image, host })
			: m.found_sources_seen({ name, host });
	}

	async function ignore(s: SourceSuggestion) {
		try {
			await ignoreSuggestion(s.id);
			await load();
			toast({
				tone: 'success',
				message: m.found_sources_ignored({ name: nameOf(s) }),
				action: m.found_sources_undo(),
				duration: 8000,
				onAction: () => restore(s)
			});
		} catch {
			toasts.error(m.found_sources_ignore_error());
		}
	}

	async function restore(s: SourceSuggestion) {
		try {
			await restoreSuggestion(s.id);
			await load();
		} catch {
			toasts.error(m.found_sources_undo_error());
		}
	}

	onMount(load);
</script>

{#if shown.length > 0}
	<div class="mm-stack" style="--mm-gap: var(--space-1)">
		<mm-text variant="label" block>{m.found_sources_heading()}</mm-text>
		<mm-list aria-label={m.found_sources_heading()}>
			{#each shown as s (s.id)}
				<mm-list-item interactive secondary={whereSeen(s)} onmm-activate={() => onconnect(s)}>
					<mm-provider-logo
						slot="start"
						provider={pluginLogo(s.plugin_id, s.icon)}
						size="20"
						decorative
					></mm-provider-logo>
					{s.name}
					<mm-menu-button
						slot="end"
						variant="ghost"
						size="sm"
						icon="more-horiz"
						icon-only
						label={m.found_sources_actions({ name: nameOf(s) })}
						placement="bottom-end"
					>
						<mm-menu
							label={m.found_sources_actions({ name: nameOf(s) })}
							onmm-select={() => ignore(s)}
						>
							<mm-menu-item value="ignore" icon="visibility-off">
								{m.found_sources_ignore()}
							</mm-menu-item>
						</mm-menu>
					</mm-menu-button>
				</mm-list-item>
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
{/if}
