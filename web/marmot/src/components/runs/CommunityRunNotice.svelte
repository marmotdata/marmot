<script lang="ts">
	import type { MmDialog } from '@marmotdata/elements/dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { toasts } from '#lib/stores/toast.ts';
	import {
		allowanceNeeds,
		confirmAllowances,
		isCommunityId,
		listCommunity,
		type AllowanceNeeds,
		type CommunityRecord
	} from '#lib/plugins/community.ts';
	import AllowanceConfirm from './AllowanceConfirm.svelte';
	import { allowable } from './allowanceGate.svelte.ts';
	import type { Pipeline } from './pipeline';

	// Why a community plugin's pipeline cannot run, with the way out: a plugin the plugin index blocked says why and which version fixes it, and a pipeline whose settings name a private endpoint or local path nobody allowed offers the same question the pipeline form asks
	let {
		pipeline,
		failed,
		canEdit,
		explains = $bindable(false)
	}: {
		pipeline: Pipeline;
		/** Whether the latest run failed, which is when a missing allowance is worth looking for. */
		failed: boolean;
		canEdit: boolean;
		/** Set while this notice says why the latest run failed, so the page does not say it a second time. */
		explains?: boolean;
	} = $props();

	let record = $state<CommunityRecord | null | undefined>(undefined);
	let needs = $state<AllowanceNeeds | null>(null);
	let saving = $state(false);
	let dialog = $state<MmDialog>();

	let id = $derived(pipeline.plugin_id);

	$effect(() => {
		if (!isCommunityId(id)) return;
		listCommunity()
			.then((res) => (record = res.plugins.find((p) => p.id === id) ?? null))
			.catch(() => (record = undefined));
	});

	$effect(() => {
		needs = null;
		if (!isCommunityId(id) || !failed) return;
		allowanceNeeds(pipeline.name, id, pipeline.config)
			.then((res) => (needs = res.needs.length > 0 ? res : null))
			.catch(() => (needs = null));
	});

	$effect(() => {
		explains = needs !== null;
	});

	let heading = $derived.by(() => {
		if (!needs) return '';
		if (needs.needs.length > 1) return m.community_run_needs_many({ pipeline: pipeline.name });
		const n = needs.needs[0];
		if (n.kind === 'path')
			return n.write
				? m.community_run_needs_change({ pipeline: pipeline.name, path: n.value })
				: m.community_run_needs_read({ pipeline: pipeline.name, path: n.value });
		return m.community_run_needs_connect({ pipeline: pipeline.name, value: n.value });
	});

	async function allow() {
		if (!needs) return;
		saving = true;
		try {
			await confirmAllowances(pipeline.name, id, allowable(needs));
			toasts.success(m.community_run_allowed({ pipeline: pipeline.name }));
			dialog?.close();
			needs = null;
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.community_run_allow_error());
		} finally {
			saving = false;
		}
	}
</script>

{#if isCommunityId(id)}
	{#if record === null}
		<mm-callout tone="danger" heading={m.community_run_not_approved({ name: id })}>
			{m.community_run_not_approved_body()}
		</mm-callout>
	{:else if record && !record.enabled}
		<mm-callout tone="danger" heading={m.community_run_blocked({ name: id })}>
			{record.disabled_reason ?? ''}
		</mm-callout>
	{/if}
	{#if needs}
		<mm-callout tone="warning" {heading} data-testid="community-run-needs">
			{canEdit ? m.community_run_needs_body() : m.community_run_needs_ask()}
			{#if canEdit}
				<mm-button slot="actions" size="sm" variant="secondary" onclick={() => dialog?.show()}>
					{m.community_run_review_allow()}
				</mm-button>
			{/if}
		</mm-callout>
		<mm-dialog bind:this={dialog} heading={m.community_run_dialog_heading()} size="md">
			<AllowanceConfirm {needs} />
			<mm-button slot="footer" data-close="cancel" disabled={saving}>{m.common_cancel()}</mm-button>
			<mm-button
				slot="footer"
				variant="primary"
				loading={saving}
				disabled={saving || allowable(needs).length === 0}
				onclick={allow}
			>
				{m.community_run_allow()}
			</mm-button>
		</mm-dialog>
	{/if}
{/if}
