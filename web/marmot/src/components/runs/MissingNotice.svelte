<script lang="ts">
	import '@marmotdata/elements/progress.js';
	import { fetchApi } from '#lib/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { formatList } from '#lib/utils/format.ts';
	import { notFound, whatWasRemoved } from './missing.ts';
	import type { JobRun, MissingAssets } from './pipeline';

	// What a run kept because it found nothing where there was something, with the one press that says it is gone. The server's own warnings are for where there is no button.
	let {
		run,
		latest,
		onremoved
	}: {
		run: JobRun;
		/** Whether no later run has looked, as only then the server removes anything. */
		latest: boolean;
		onremoved: () => void;
	} = $props();

	const POLL_MS = 1500;

	let open = $state(false);
	let pressed = $state(false);
	// How far the removal is, read while it goes on.
	let read: { id: string; missing: MissingAssets } | undefined = $state();

	const mayRemove = $derived(
		auth.hasPermission('ingestion', 'manage') && auth.hasPermission('assets', 'manage')
	);
	let id = $derived(run.plugin_run_id ?? '');
	let missing = $derived(
		read && read.id === id && !run.missing?.removed_at ? read.missing : run.missing
	);
	let removing = $derived(!missing?.removed_at && (pressed || !!missing?.removing));
	let types = $derived(
		formatList((missing?.types ?? []).map((t) => m.runs_missing_type({ ...t })))
	);

	$effect(() => {
		if (!removing || !id) return;
		const of = id;
		let stopped = false;
		let timer: ReturnType<typeof setTimeout>;
		async function look() {
			const res = await fetchApi(`/runs/${encodeURIComponent(of)}`).catch(() => null);
			const now = res?.ok ? (await res.json().catch(() => null))?.summary?.missing : null;
			if (stopped) return;
			if (now) {
				read = { id: of, missing: now };
				if (!now.removing && !pressed) return onremoved();
			}
			timer = setTimeout(look, POLL_MS);
		}
		timer = setTimeout(look, POLL_MS);
		return () => {
			stopped = true;
			clearTimeout(timer);
		};
	});

	async function remove(e: CustomEvent) {
		e.preventDefault();
		open = false;
		pressed = true;
		try {
			const res = await fetchApi(`/runs/${encodeURIComponent(id)}/remove-missing`, {
				method: 'POST'
			});
			const answer = await res.json().catch(() => ({}));
			if (!res.ok) throw new Error(answer.error || m.runs_missing_error());
			read = { id, missing: answer.missing };
			const { removed = 0, still_described: still = 0, removed_at } = answer.missing ?? {};
			if (removed_at && removed + still > 0)
				toasts.success(
					[
						removed ? m.runs_missing_removed_toast({ count: removed }) : '',
						still ? m.runs_missing_still({ count: still }) : ''
					]
						.filter(Boolean)
						.join(' ')
				);
		} catch (err) {
			read = undefined;
			toasts.error(err instanceof Error ? err.message : m.runs_missing_error());
		} finally {
			pressed = false;
			if (!read?.missing.removing) onremoved();
		}
	}
</script>

{#if missing?.removed_at}
	<mm-text block variant="dense" tone="secondary">{whatWasRemoved(missing)}</mm-text>
{:else if missing && removing}
	<mm-progress
		label={m.runs_missing_progress()}
		value={(missing.removed ?? 0) + (missing.still_described ?? 0)}
		max={missing.count || 1}
		indeterminate={!missing.removed && !missing.still_described}
	></mm-progress>
{:else if missing}
	<mm-callout tone="warning" heading={notFound(missing)}>
		{missing.reasons?.join(' ') ||
			(missing.none_of?.length ? m.runs_missing_unlisted() : m.runs_missing_shut_out())}
		{#if latest}
			{mayRemove ? m.runs_missing_ask() : m.runs_missing_ask_others()}
		{/if}
		{#if latest && mayRemove && id}
			<mm-button slot="actions" size="sm" variant="secondary" onclick={() => (open = true)}>
				{m.runs_missing_remove()}
			</mm-button>
		{/if}
	</mm-callout>
	<mm-confirm-dialog
		{open}
		heading={missing.count
			? m.runs_missing_confirm({ count: missing.count })
			: m.runs_missing_confirm_links()}
		body={[
			missing.count ? m.runs_missing_confirm_body({ types }) : '',
			missing.count && missing.others ? m.runs_missing_confirm_links_too() : ''
		]
			.filter(Boolean)
			.join(' ')}
		confirm-label={missing.count
			? m.runs_missing_confirm_button({ count: missing.count })
			: m.runs_missing_remove()}
		onmm-confirm={remove}
		onmm-close={() => (open = false)}
	></mm-confirm-dialog>
{/if}
