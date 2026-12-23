<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import type { StatusTone } from '@marmotdata/elements/classes/status-pill.js';
	import { m } from '#lib/paraglide/messages.js';
	import { ChangeError, getLocalRunner, type LocalRunnerState } from '#lib/changes/api.ts';
	import { visible } from '#lib/changes/view.ts';
	import { formatStamp } from '#components/runs/pipeline.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// What the runner on this server is doing and what someone has to put right
	const REFRESH_MS = 10_000;

	let runner = $state<LocalRunnerState | null>(null);
	let forbidden = $state(false);
	let error = $state('');

	const STATUS: Record<
		LocalRunnerState['status'],
		{ tone: StatusTone; label: () => string; body: () => string }
	> = {
		disabled: {
			tone: 'neutral',
			label: m.changes_runner_disabled,
			body: m.changes_runner_disabled_body
		},
		idle: { tone: 'neutral', label: m.changes_runner_idle, body: m.changes_runner_idle_body },
		leading: {
			tone: 'success',
			label: m.changes_runner_leading,
			body: m.changes_runner_leading_body
		},
		waiting_for_lock: {
			tone: 'info',
			label: m.changes_runner_elsewhere,
			body: m.changes_runner_elsewhere_body
		},
		needs_encryption_key: {
			tone: 'danger',
			label: m.changes_runner_needs_you,
			body: m.changes_runner_key_body
		},
		policy_invalid: {
			tone: 'danger',
			label: m.changes_runner_needs_you,
			body: m.changes_runner_policy_body
		},
		pooler: {
			tone: 'danger',
			label: m.changes_runner_needs_you,
			body: m.changes_runner_pooler_body
		}
	};

	let words = $derived.by(() => {
		if (!runner) return null;
		if (runner.status === 'leading' && !runner.healthy)
			return {
				tone: 'warning' as StatusTone,
				label: m.changes_runner_connecting,
				body: m.changes_runner_connecting_body
			};
		return (
			STATUS[runner.status] ?? {
				tone: 'neutral' as StatusTone,
				label: () => visible(runner?.status ?? ''),
				body: () => ''
			}
		);
	});

	async function load() {
		try {
			runner = await getLocalRunner();
			error = '';
			forbidden = false;
		} catch (e) {
			if (runner) return;
			forbidden = e instanceof ChangeError && e.status === 403;
			error = e instanceof Error ? e.message : m.changes_error_failed();
		}
	}

	onMount(() => {
		void load();
		const timer = setInterval(() => {
			if (!document.hidden) void load();
		}, REFRESH_MS);
		return () => clearInterval(timer);
	});
</script>

{#if forbidden}
	<NoAccess thing={m.changes_runner_thing()} compact />
{:else if error}
	<mm-callout tone="danger" heading={error}>
		<mm-button slot="actions" size="sm" variant="secondary" icon="refresh" onclick={load}>
			{m.common_retry()}
		</mm-button>
	</mm-callout>
{:else if !runner || !words}
	<mm-skeleton loading count={3}></mm-skeleton>
{:else}
	<div class="mm-stack" style="--mm-gap: var(--space-8)">
		<mm-section
			level={2}
			heading={m.changes_runner_heading()}
			description={m.changes_runner_about()}
		>
			<div class="mm-stack" style="--mm-gap: var(--space-4)">
				<div class="mm-cluster">
					<mm-status-pill status={words.tone}>{words.label()}</mm-status-pill>
					<mm-text variant="dense" tone="secondary">
						{m.changes_runner_since({ when: formatStamp(runner.since) })}
					</mm-text>
				</div>
				{#if words.tone === 'danger'}
					<mm-callout tone="danger" heading={words.body()}>
						{visible(runner.message ?? '')}
					</mm-callout>
				{:else}
					<mm-text variant="dense" block>{words.body()}</mm-text>
					{#if runner.message}
						<mm-text variant="dense" tone="secondary" block>{visible(runner.message)}</mm-text>
					{/if}
				{/if}
				{#if runner.restarts > 0}
					<mm-text variant="dense" tone="secondary" block>
						{m.changes_runner_restarts({ count: runner.restarts })}
					</mm-text>
				{/if}
			</div>
		</mm-section>

		{#if runner.problems.length}
			<mm-section level={2} heading={m.changes_problems()} description={m.changes_problems_body()}>
				<mm-list aria-label={m.changes_problems()}>
					{#each runner.problems as p, i (i)}
						<mm-list-item secondary={visible(p.message)}>{visible(p.pipeline)}</mm-list-item>
					{/each}
				</mm-list>
			</mm-section>
		{/if}

		{#if runner.audit_faults.length}
			<mm-section level={2} heading={m.changes_faults()}>
				<div class="mm-stack" style="--mm-gap: var(--space-4)">
					<mm-callout tone="danger" heading={m.changes_faults_what()}>
						<div class="lines">
							<span>{m.changes_faults_effect()}</span>
							<span>{m.changes_faults_do()}</span>
						</div>
						<mm-button slot="actions" size="sm" variant="secondary" href={resolve('/actions')}>
							{m.changes_all_open()}
						</mm-button>
					</mm-callout>
					<mm-list aria-label={m.changes_faults()}>
						{#each runner.audit_faults as f, i (i)}
							<mm-list-item>
								{visible(f.message)}
								<span slot="secondary" class="file">
									{m.changes_fault_found({ when: formatStamp(f.found) })} · {visible(f.file)}
								</span>
							</mm-list-item>
						{/each}
					</mm-list>
				</div>
			</mm-section>
		{/if}
	</div>
{/if}

<style>
	.lines {
		display: grid;
		gap: var(--space-2);
	}
	.file {
		overflow-wrap: anywhere;
		white-space: normal;
	}
</style>
