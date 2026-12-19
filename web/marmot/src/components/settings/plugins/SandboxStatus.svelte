<script lang="ts">
	import '@marmotdata/elements/copy-value.js';
	import { m } from '#lib/paraglide/messages.js';
	import type { CommunityStatus } from '#lib/plugins/community.ts';
	import { BEST_EFFORT_LIMITS_DOCS, COMMUNITY_DOCS } from '#lib/plugins/community.ts';

	// Why community plugins cannot be used on this server and what to do about it; when they can, only a note where their limits are best-effort
	let { status }: { status: CommunityStatus } = $props();
</script>

{#if !status.enabled}
	<mm-callout tone="info" heading={m.community_disabled_heading()} data-testid="community-disabled">
		<div class="mm-stack" style="--mm-gap: var(--space-2)">
			<p class="m-0">{m.community_disabled_body()}</p>
			<p class="m-0">{m.community_disabled_setting()}</p>
			<a class="mm-link" href={COMMUNITY_DOCS} target="_blank" rel="external noopener noreferrer">
				{m.community_docs_link()}
			</a>
		</div>
	</mm-callout>
{:else if !status.ready && status.docker_command}
	<mm-callout tone="warning" heading={m.community_platform_heading()}>
		<div class="mm-stack" style="--mm-gap: var(--space-2)">
			<p class="m-0">{m.community_platform_body({ platform: status.platform })}</p>
			<mm-copy-value label={m.community_platform_command()} value={status.docker_command}
			></mm-copy-value>
			<a class="mm-link" href={COMMUNITY_DOCS} target="_blank" rel="external noopener noreferrer">
				{m.community_docs_link()}
			</a>
		</div>
	</mm-callout>
{:else if !status.ready}
	<mm-callout tone="danger" heading={m.community_not_ready_heading()}>
		<div class="mm-stack" style="--mm-gap: var(--space-2)">
			{#if status.reason}<p class="m-0">{status.reason}</p>{/if}
			<a class="mm-link" href={COMMUNITY_DOCS} target="_blank" rel="external noopener noreferrer">
				{m.community_docs_link()}
			</a>
		</div>
	</mm-callout>
{:else if status.resource_limits === 'watchdog'}
	<div class="mm-stack" style="--mm-gap: var(--space-1)" data-testid="community-best-effort">
		<p class="m-0">{m.community_limits_best_effort()}</p>
		{#if status.resource_limits_reason}
			<p class="m-0 mm-muted">{status.resource_limits_reason}</p>
		{/if}
		<a
			class="mm-link"
			href={BEST_EFFORT_LIMITS_DOCS}
			target="_blank"
			rel="external noopener noreferrer"
		>
			{m.community_limits_best_effort_link()}
		</a>
	</div>
{/if}
