<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import type { AssetTool, AssetTools } from '#lib/changes/api.ts';
	import { riskLine, visible } from '#lib/changes/view.ts';

	// What plugins' tools can read or change about this asset. Nothing is started here: a change is asked for in chat or by an agent, so the list says so and offers no button.
	let { tools, managed = [] }: { tools: AssetTool[]; managed?: AssetTools['managed_by'] } =
		$props();

	let managers = $derived([...new Set(managed.map((e) => visible(e.manager || e.says)))]);

	let groups = $derived([
		{ heading: m.changes_tools_reads(), tools: tools.filter((t) => t.read_only) },
		{ heading: m.changes_tools_changes(), tools: tools.filter((t) => !t.read_only) }
	]);

	const detail = (t: AssetTool) =>
		[
			visible(t.description),
			t.read_only ? '' : riskLine(t),
			t.read_only
				? ''
				: t.approvals
					? m.changes_approvals_needed({ count: t.approvals })
					: m.changes_approvals_none()
		]
			.filter(Boolean)
			.join(' · ');
</script>

<div class="mm-stack" style="--mm-gap: var(--space-6)">
	<mm-text variant="dense" tone="secondary" block>
		{m.changes_asset_intro()}
		<mm-link href={resolve('/actions')}>{m.changes_all_open()}</mm-link>
	</mm-text>
	{#if managers.length}
		<mm-description-list>
			<mm-description term={m.changes_managed()}>
				{m.changes_managed_asset({ names: managers.join(', ') })}
			</mm-description>
		</mm-description-list>
	{/if}
	{#each groups as group (group.heading)}
		{#if group.tools.length}
			<mm-section level={2} heading={group.heading}>
				<mm-list aria-label={group.heading}>
					{#each group.tools as tool (`${tool.pipeline}/${tool.name}`)}
						<mm-list-item secondary={detail(tool)}>
							{visible(tool.title || tool.name)}
							{#if !tool.connected}
								<mm-status-pill slot="badges" status="warning">
									{m.changes_tool_not_connected()}
								</mm-status-pill>
							{/if}
							<mm-text slot="end" variant="dense" tone="secondary">
								{visible(tool.pipeline)}
							</mm-text>
						</mm-list-item>
					{/each}
				</mm-list>
			</mm-section>
		{/if}
	{/each}
</div>
