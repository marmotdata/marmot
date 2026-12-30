<script lang="ts">
	import { untrack } from 'svelte';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import {
		ChangeError,
		getConnectionRepositories,
		getToolRepositories,
		type Option,
		type ToolRepositories
	} from '#lib/changes/api.ts';
	import { visible } from '#lib/changes/view.ts';

	interface Props {
		/** The pipeline, or the connection of one nobody has saved yet. */
		pipelineId?: string;
		connection?: string;
		/** The ids of the private repositories tools may read. */
		chosen: number[];
		/** Whether tools can read through the connection, once the server has said. */
		canRead?: Option | null;
		/** Called with every choice somebody makes. */
		onchoose?: (ids: number[]) => void;
		/** What is on, so that what is in the way of it is asked again when it changes. */
		on?: string;
	}

	// Which private repositories the tools of a GitHub connection may read. None is chosen until somebody does, since everyone who uses tools here reads what is.
	let {
		pipelineId,
		connection,
		chosen = $bindable([]),
		canRead = $bindable(null),
		onchoose,
		on = ''
	}: Props = $props();

	let data = $state<ToolRepositories | null>(null);
	let error = $state('');
	let hidden = $derived(data?.repositories.filter((r) => r.private) ?? []);
	let open = $derived((data?.repositories.length ?? 0) - hidden.length);
	let all = $derived(hidden.length > 0 && hidden.every((r) => chosen.includes(r.id)));

	async function load() {
		const asked = pipelineId ?? connection;
		error = '';
		try {
			const got = pipelineId
				? await getToolRepositories(pipelineId)
				: await getConnectionRepositories(connection ?? '');
			if (asked !== (pipelineId ?? connection)) return;
			const first = !data;
			data = got;
			canRead = got.can_read;
			if (pipelineId && first) chosen = got.repositories.filter((r) => r.chosen).map((r) => r.id);
		} catch (e) {
			if (asked !== (pipelineId ?? connection)) return;
			// What is shown already still holds
			if (!data) error = e instanceof ChangeError ? e.message : m.pipelines_private_error();
		}
	}

	$effect(() => {
		if (!pipelineId && !connection) return;
		data = null;
		void load();
	});

	let known = untrack(() => on);
	$effect(() => {
		if (on === known) return;
		known = on;
		void load();
	});

	function choose(ids: number[]) {
		chosen = ids;
		onchoose?.(ids);
	}
</script>

{#if error}
	<mm-callout tone="danger" compact>
		{error}
		<mm-button slot="actions" size="sm" variant="secondary" onclick={load}>
			{m.common_retry()}
		</mm-button>
	</mm-callout>
{:else if !data}
	<mm-skeleton count={2}></mm-skeleton>
{:else if data.can_read.allowed}
	{#if hidden.length}
		<fieldset>
			<legend>{m.pipelines_private_heading()}</legend>
			<p class="mm-caption m-0">{m.pipelines_private_hint()}</p>
			<div class="repositories">
				{#each hidden as repo (repo.id)}
					<mm-checkbox
						label={visible(repo.name)}
						checked={chosen.includes(repo.id)}
						onmm-change={(e: CustomEvent<{ checked: boolean }>) =>
							choose(
								e.detail.checked
									? [...chosen.filter((id) => id !== repo.id), repo.id]
									: chosen.filter((id) => id !== repo.id)
							)}
					></mm-checkbox>
				{/each}
			</div>
			<div>
				<mm-button
					size="sm"
					variant="secondary"
					onclick={() => choose(all ? [] : hidden.map((r) => r.id))}
				>
					{all
						? m.pipelines_private_none()
						: m.pipelines_private_all({
								count: hidden.length,
								formatted: hidden.length.toLocaleString()
							})}
				</mm-button>
			</div>
		</fieldset>
	{/if}
	{#if open}
		<p class="mm-caption m-0">
			{m.pipelines_private_public({ count: open, formatted: open.toLocaleString() })}
		</p>
	{/if}
	{#each data.problems ?? [] as problem (problem.code)}
		<mm-callout tone="warning" compact>
			{visible(problem.reason)}
			{#if problem.path?.startsWith('/')}
				<mm-link slot="actions" href={resolve(problem.path as '/')}>
					{visible(problem.label ?? '')}
				</mm-link>
			{/if}
		</mm-callout>
	{/each}
{/if}

<style>
	fieldset {
		display: grid;
		gap: var(--space-3);
		margin: 0;
		padding: 0;
		border: 0;
		min-inline-size: 0;
	}
	legend {
		padding: 0;
		margin-block-end: var(--space-1);
		font-weight: 500;
	}
	.repositories {
		display: grid;
		gap: var(--space-2);
		max-block-size: 16rem;
		overflow-y: auto;
		overflow-wrap: anywhere;
	}
</style>
