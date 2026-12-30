<script lang="ts">
	import { onMount } from 'svelte';
	import { SvelteMap } from 'svelte/reactivity';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import {
		ChangeError,
		getPipelineTools,
		setPipelineTools,
		type Option,
		type PipelineTool,
		type PipelineTools,
		type PipelineTrigger,
		type TriggerSettings
	} from '#lib/changes/api.ts';
	import {
		needsSettings,
		selectionOf,
		undoNeeds,
		withReads,
		withTool,
		withTrigger,
		type Selection
	} from '#lib/changes/pipelineTools.ts';
	import { riskLine, visible } from '#lib/changes/view.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { formatStamp } from './pipeline.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import TriggerDialog from './TriggerDialog.svelte';
	import PrivateRepositories from './PrivateRepositories.svelte';
	import ToolResultsNotice from '#components/assistant/ToolResultsNotice.svelte';

	// What a pipeline's plugin can read, change and watch for, and which of it is switched on. Everyone who may see the pipeline sees the whole list; the switches answer only to those the API says may use them.
	let { pipelineId }: { pipelineId: string } = $props();

	// How long the runner may take to pick up a switch before its silence means something
	const SETTLE_MS = 20_000;
	const POLL_MS = 3000;

	let data = $state<PipelineTools | null>(null);
	let error = $state('');
	let forbidden = $state(false);
	let now = $state(Date.now());
	let switchedAt = $state(0);
	/** What someone just chose, shown until the server's answer is in, by tool:name or event:name. */
	const chosen = new SvelteMap<string, boolean>();
	let editing = $state<PipelineTrigger | null>(null);
	let turningOn = $state(false);
	let dialogBusy = $state(false);
	let dialogError = $state('');

	let readSwitch = $state<HTMLElement>();
	let privateRepositories = $state<number[]>([]);
	let connected = $state<Option | null>(null);
	let unsaved = $state(0);
	let groups = $derived(
		data
			? [
					{
						heading: m.changes_tools_reads(),
						reads: true,
						tools: data.tools.filter((t) => t.read_only)
					},
					{
						heading: m.changes_tools_changes(),
						reads: false,
						tools: data.tools.filter((t) => !t.read_only)
					}
				].filter((g) => g.tools.length)
			: []
	);
	let readsOn = $derived(
		data
			? [
					...data.tools.filter((t) => t.read_only && t.on).map((t) => t.name),
					data.updated_at ?? ''
				].join(' ')
			: ''
	);
	let own = $derived(data?.runner === 'own');
	let settling = $derived(now - switchedAt < SETTLE_MS);
	let anyOn = $derived(!!data && (data.tools.some((t) => t.on) || data.triggers.some((t) => t.on)));
	let offline = $derived(!!data && anyOn && !data.connected && !settling);
	// Someone who can neither switch on nor off is told why once, above the list
	let locked = $derived(!!data && !data.can_switch_on.allowed && !own);

	async function load() {
		try {
			data = await getPipelineTools(pipelineId);
			error = '';
		} catch (e) {
			if (data) return;
			forbidden = e instanceof ChangeError && e.status === 403;
			error = e instanceof Error ? e.message : m.changes_error_failed();
		}
	}

	// Saves go one after another and each starts from what the server has now, so two quick switches both count
	let queue: Promise<unknown> = Promise.resolve();
	function save(change: (s: Selection) => Selection, readsOnly = false): Promise<void> {
		const run = async () => {
			const next = change(selectionOf(await getPipelineTools(pipelineId)));
			data = await setPipelineTools(pipelineId, next.tools, next.triggers, readsOnly);
			switchedAt = now = Date.now();
		};
		const done = queue.then(run);
		queue = done.catch(() => {});
		return done;
	}

	async function flip(
		keys: string[],
		on: boolean,
		change: (s: Selection) => Selection,
		readsOnly = false
	) {
		for (const key of keys) chosen.set(key, on);
		try {
			await save(change, readsOnly);
		} catch (e) {
			toasts.error(e instanceof Error ? e.message : m.changes_error_failed());
			await load();
		} finally {
			for (const key of keys) chosen.delete(key);
		}
	}

	/** Switches everything that only reads, and leaves changes and events as they are. */
	function switchReads(on: boolean) {
		const reads = data?.tools.filter((t) => t.read_only) ?? [];
		const keys = ['reads', ...reads.map((t) => `tool:${t.name}`)];
		void flip(keys, on, (s) => withReads(s, reads, on), true);
	}

	/** Lets tools read these private repositories and no other. */
	async function chooseRepositories(ids: number[]) {
		const run = async () => {
			const now = selectionOf(await getPipelineTools(pipelineId));
			data = await setPipelineTools(pipelineId, now.tools, now.triggers, true, ids);
		};
		const done = queue.then(run);
		queue = done.catch(() => {});
		await done.catch((e) => {
			toasts.error(e instanceof Error ? e.message : m.changes_error_failed());
			// Read again what is chosen
			unsaved++;
		});
	}

	function switchTool(t: PipelineTool, on: boolean) {
		void flip([`tool:${t.name}`], on, (s) => withTool(s, t.name, on));
	}

	function switchTrigger(t: PipelineTrigger, on: boolean) {
		if (on && needsSettings(t)) {
			// Shown as on while its settings are filled in, and off again if they are dropped
			chosen.set(`event:${t.name}`, true);
			turningOn = true;
			dialogError = '';
			editing = t;
			return;
		}
		void flip([`event:${t.name}`], on, (s) => withTrigger(s, t.name, on ? {} : null));
	}

	async function saveSettings(settings: TriggerSettings) {
		if (!editing) return;
		const name = editing.name;
		dialogBusy = true;
		dialogError = '';
		try {
			await save((s) => withTrigger(s, name, settings));
			closeDialog();
		} catch (e) {
			dialogError = e instanceof Error ? e.message : m.changes_error_failed();
		} finally {
			dialogBusy = false;
		}
	}

	function closeDialog() {
		if (editing) chosen.delete(`event:${editing.name}`);
		editing = null;
		turningOn = false;
	}

	function pill(t: PipelineTool): { label: string; status: 'info' | 'warning' } | null {
		if (!t.on || t.serving) return null;
		if (settling) return { label: m.changes_tool_starting(), status: 'info' };
		return data?.connected
			? { label: m.changes_tool_policy(), status: 'warning' }
			: { label: m.changes_tool_not_connected(), status: 'warning' };
	}

	const detail = (t: PipelineTool) =>
		[
			t.read_only ? '' : riskLine(t),
			t.read_only || t.approvals === undefined
				? ''
				: t.approvals
					? m.changes_approvals_needed({ count: t.approvals })
					: m.changes_approvals_none()
		]
			.filter(Boolean)
			.join(' · ');

	const barred = (on: boolean) =>
		!data || own || !(on ? data.can_switch_off : data.can_switch_on).allowed;

	onMount(() => {
		void load();
		const timer = setInterval(() => {
			now = Date.now();
			// A quick off and on still restarts the runner, so it is watched for a while after every switch
			if (
				document.hidden ||
				!(
					settling ||
					data?.tools.some((t) => t.on && !t.serving) ||
					data?.triggers.some((t) => t.on && t.problem)
				)
			)
				return;
			void load();
		}, POLL_MS);
		return () => clearInterval(timer);
	});
</script>

{#snippet toggle(key: string, name: string, on: boolean, change: (on: boolean) => void, no = false)}
	{@const off = barred(on) || (no && !on)}
	<!-- Made afresh when it may be used, since a switch that was disabled can stay disabled -->
	{#key off}
		<mm-switch
			label={m.changes_switch_label({ name })}
			hide-label
			state-label
			checked={chosen.get(key) ?? on}
			disabled={off}
			onmm-change={(e: CustomEvent<{ checked: boolean }>) => change(e.detail.checked)}
		></mm-switch>
	{/key}
{/snippet}

{#if forbidden}
	<NoAccess thing={m.changes_tools_thing()} compact />
{:else if error}
	<mm-callout tone="danger" heading={error}>
		<mm-button slot="actions" size="sm" variant="secondary" onclick={load}>
			{m.common_retry()}
		</mm-button>
	</mm-callout>
{:else if !data}
	<mm-skeleton count={4}></mm-skeleton>
{:else if !data.tools.length && !data.triggers.length}
	<mm-empty-state compact heading={m.changes_tools_none()} description={m.changes_tools_none_body()}
	></mm-empty-state>
{:else}
	<div class="mm-stack" style="--mm-gap: var(--space-6)">
		<mm-text variant="dense" tone="secondary" block>
			{m.changes_tools_intro()}
			<mm-link href={resolve(`/actions?pipeline=${encodeURIComponent(pipelineId)}` as '/actions')}>
				{m.changes_tools_see_changes()}
			</mm-link>
		</mm-text>

		{#if own}
			<mm-callout tone="info" heading={m.changes_tools_own()}>
				{m.changes_tools_own_body()}
			</mm-callout>
		{:else if locked}
			<mm-callout tone="info" heading={m.changes_tools_locked()}>
				{visible(data.can_switch_on.reason ?? '')}
			</mm-callout>
		{/if}
		{#if offline}
			<mm-callout tone="warning" heading={m.changes_tools_offline()}>
				{m.changes_tools_offline_body()}
			</mm-callout>
		{/if}

		{#each groups as group (group.heading)}
			<!-- What is in the way of changes is the pipeline's, so it is said once and not on each tool -->
			<mm-section
				level={2}
				heading={group.heading}
				description={visible(group.tools[0].problem ?? '')}
			>
				{#if group.reads}
					{@const reading = group.tools.some((t) => t.on)}
					{@const off = barred(reading)}
					<div class="mm-stack" style="--mm-gap: var(--space-3); padding-block-end: var(--space-3)">
						{#key off}
							<mm-switch
								bind:this={readSwitch}
								label={m.pipelines_read_label()}
								description={m.pipelines_read_hint()}
								checked={chosen.get('reads') ?? reading}
								disabled={off}
								onmm-change={(e: CustomEvent<{ checked: boolean }>) =>
									switchReads(e.detail.checked)}
							></mm-switch>
						{/key}
						{#if reading && data.connection && data.can_switch_on.allowed}
							{#key unsaved}
								<PrivateRepositories
									{pipelineId}
									bind:chosen={privateRepositories}
									bind:canRead={connected}
									onchoose={chooseRepositories}
									on={readsOn}
								/>
							{/key}
							{#if connected && !connected.allowed}
								<mm-callout tone="warning" compact>
									{visible(connected.reason ?? '')}
									{#if connected.code === 'connect_again'}
										<mm-link
											slot="actions"
											href={resolve('/pipelines/[id]/edit', { id: pipelineId })}
										>
											{m.pipelines_github_again()}
										</mm-link>
									{/if}
								</mm-callout>
							{/if}
						{/if}
						{#if reading}<ToolResultsNotice source returnTo={readSwitch} />{/if}
					</div>
				{/if}
				<mm-list aria-label={group.heading}>
					{#each group.tools as tool (tool.name)}
						{@const badge = pill(tool)}
						{@const more = detail(tool)}
						{@const reverse = undoNeeds(tool, data.tools)}
						<mm-list-item>
							{visible(tool.title || tool.name)}
							{#if badge}
								<mm-status-pill slot="badges" status={badge.status}>{badge.label}</mm-status-pill>
							{/if}
							<span slot="secondary" class="about">
								<span>{visible(tool.description)}</span>
								{#if tool.empty_list || tool.off_setting}
									<span>
										{#if tool.empty_list && tool.off_setting}
											{m.changes_tools_reads_nothing_both({
												list: visible(tool.empty_list),
												setting: visible(tool.off_setting)
											})}
										{:else if tool.empty_list}
											{m.changes_tools_reads_nothing({ list: visible(tool.empty_list) })}
										{:else}
											{m.changes_tools_reads_nothing_off({
												setting: visible(tool.off_setting ?? '')
											})}
										{/if}
										{#if data.can_switch_on.allowed}
											<mm-link href={resolve('/pipelines/[id]/edit', { id: pipelineId })}>
												{tool.off_setting
													? m.changes_tools_reads_nothing_change()
													: m.changes_tools_reads_nothing_add()}
											</mm-link>
										{/if}
									</span>
								{/if}
								{#if more}<span class="risk">{more}</span>{/if}
								{#if reverse}
									<span class="risk">
										{m.changes_tools_undo_needs({ name: visible(reverse.title || reverse.name) })}
									</span>
								{/if}
							</span>
							<span slot="end">
								{@render toggle(
									`tool:${tool.name}`,
									visible(tool.title || tool.name),
									tool.on,
									(on) => switchTool(tool, on),
									!!tool.problem
								)}
							</span>
						</mm-list-item>
					{/each}
				</mm-list>
			</mm-section>
		{/each}

		{#if data.triggers.length}
			<mm-section level={2} heading={m.changes_events()} description={m.changes_events_body()}>
				<mm-list aria-label={m.changes_events()}>
					{#each data.triggers as trigger (trigger.name)}
						<mm-list-item>
							{visible(trigger.title || trigger.name)}
							{#if trigger.on && trigger.problem}
								<mm-status-pill slot="badges" status="warning">
									{m.changes_event_not_watching()}
								</mm-status-pill>
							{/if}
							<span slot="secondary" class="about">
								{#if trigger.problem}<strong>{visible(trigger.problem)}</strong>{/if}
								<span>{visible(trigger.description)}</span>
							</span>
							{#if trigger.on && trigger.settings && data.can_switch_on.allowed && !own}
								<mm-button
									slot="end"
									size="sm"
									variant="ghost"
									icon="tune"
									onclick={() => {
										dialogError = '';
										turningOn = false;
										editing = trigger;
									}}
								>
									{m.changes_event_settings()}
								</mm-button>
							{/if}
							<span slot="end">
								{@render toggle(
									`event:${trigger.name}`,
									visible(trigger.title || trigger.name),
									trigger.on,
									(on) => switchTrigger(trigger, on),
									!!trigger.problem
								)}
							</span>
						</mm-list-item>
					{/each}
				</mm-list>
			</mm-section>
		{/if}

		{#if data.updated_at && data.updated_by}
			<mm-text variant="dense" tone="secondary" block>
				{m.changes_tools_updated({
					name: visible(data.updated_by),
					when: formatStamp(data.updated_at)
				})}
			</mm-text>
		{/if}
	</div>
{/if}

{#if editing}
	<TriggerDialog
		trigger={editing}
		{turningOn}
		busy={dialogBusy}
		error={dialogError}
		onsave={saveSettings}
		onclose={closeDialog}
	/>
{/if}

<style>
	.about {
		display: grid;
		gap: var(--space-1);
		overflow-wrap: anywhere;
		white-space: normal;
	}
	.risk {
		color: var(--mm-text-3);
	}
</style>
