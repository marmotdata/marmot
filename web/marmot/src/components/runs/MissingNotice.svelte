<script lang="ts">
	import { fetchApi } from '#lib/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { auth } from '#lib/stores/auth.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { formatList } from '#lib/utils/format.ts';
	import type { JobRun } from './pipeline';

	// What a run kept because none of its type came, with the one press that says it is gone. The server's own warning is for where there is no button.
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

	let open = $state(false);
	let removing = $state(false);

	const mayRemove = $derived(
		auth.hasPermission('ingestion', 'manage') && auth.hasPermission('assets', 'manage')
	);
	let types = $derived(
		formatList((run.missing?.types ?? []).map((t) => m.runs_missing_type({ ...t })))
	);
	let count = $derived((run.missing?.types ?? []).reduce((n, t) => n + t.count, 0));

	async function remove(e: CustomEvent) {
		e.preventDefault();
		removing = true;
		try {
			const res = await fetchApi(
				`/runs/${encodeURIComponent(run.plugin_run_id ?? '')}/remove-missing`,
				{ method: 'POST' }
			);
			const answer = await res.json().catch(() => ({}));
			if (!res.ok) throw new Error(answer.error || m.runs_missing_error());
			toasts.success(m.runs_missing_removed_toast({ count: answer.assets_deleted ?? 0 }));
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.runs_missing_error());
		} finally {
			removing = false;
			open = false;
			onremoved();
		}
	}
</script>

{#if run.missing?.removed_at}
	<mm-text block variant="dense" tone="secondary">
		{m.runs_missing_removed_by({ by: run.missing.removed_by ?? '', types })}
	</mm-text>
{:else if run.missing}
	<mm-callout tone="warning" heading={m.runs_missing_heading({ types })}>
		{m.runs_missing_body()}
		{#if latest && mayRemove && run.plugin_run_id}
			<mm-button slot="actions" size="sm" variant="secondary" onclick={() => (open = true)}>
				{m.runs_missing_remove()}
			</mm-button>
		{/if}
	</mm-callout>
	<mm-confirm-dialog
		{open}
		heading={m.runs_missing_confirm({ count })}
		body={m.runs_missing_confirm_body({ types })}
		confirm-label={m.runs_missing_confirm_button({ count })}
		loading={removing}
		onmm-confirm={remove}
		onmm-close={() => (open = false)}
	></mm-confirm-dialog>
{/if}
