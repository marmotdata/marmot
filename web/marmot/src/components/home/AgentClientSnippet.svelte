<script lang="ts">
	import '@marmotdata/elements/code-sample.js';
	import '@marmotdata/elements/disclosure.js';
	import {
		claudeLink,
		cursorLink,
		gooseLink,
		kiroLink,
		kiroTakes,
		lmStudioLink,
		onTheInternet,
		vsCodeLink
	} from '#lib/mcp/clients.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { signInHosts } from '#lib/stores/signInHosts.ts';

	// How to add Marmot's MCP server to the common AI clients; clients sign in through OAuth in the browser, so no key is pasted anywhere
	type Client = 'claude-code' | 'claude' | 'cursor' | 'vscode';

	let client = $state<Client>('claude-code');

	const origin =
		typeof window === 'undefined' ? 'https://marmot.example.com' : window.location.origin;
	const mcpUrl = `${origin}/api/v1/mcp`;
	const ALLOW_HOST = 'https://marmotdata.io/docs/MCP/connect-a-client#allow-a-hosted-client';

	const clients: { id: Client; label: string }[] = [
		{ id: 'claude-code', label: 'Claude Code' },
		{ id: 'claude', label: 'Claude' },
		{ id: 'cursor', label: 'Cursor' },
		{ id: 'vscode', label: 'VS Code' }
	];
	const others = [
		{ name: 'goose', href: gooseLink(mcpUrl) },
		...(kiroTakes(mcpUrl) ? [{ name: 'Kiro', href: kiroLink(mcpUrl), external: true }] : []),
		{ name: 'LM Studio', href: lmStudioLink(mcpUrl) },
		{ name: 'VS Code Insiders', href: vsCodeLink(mcpUrl, 'vscode-insiders') }
	];

	const refuses = (host: string) => $signInHosts !== null && !$signInHosts.includes(host);

	const claudeCode = `claude mcp add --transport http marmot ${mcpUrl}`;
	const cursor = JSON.stringify({ mcpServers: { marmot: { url: mcpUrl } } }, null, 2);
	const vsCode = JSON.stringify({ servers: { marmot: { type: 'http', url: mcpUrl } } }, null, 2);
</script>

{#snippet add(name: string, href: string, external = false)}
	<div>
		<mm-button variant="primary" icon="add" {href} {external}>
			{m.home_connect_add_to({ client: name })}
		</mm-button>
	</div>
	{@render note(m.home_connect_then_sign_in())}
{/snippet}

{#snippet note(text: string)}
	<mm-text variant="caption" tone="secondary" block>{text}</mm-text>
{/snippet}

{#snippet adminFirst(text: string)}
	<mm-text variant="caption" tone="secondary" block>
		{text}
		<mm-link href={ALLOW_HOST} external>{m.home_connect_allow_how()}</mm-link>
	</mm-text>
{/snippet}

<div class="clients mm-stack" style="--mm-gap: var(--space-3)">
	<mm-segmented-control
		label={m.home_connect_client()}
		hide-label
		value={client}
		onmm-change={(e: CustomEvent<{ value: string }>) => (client = e.detail.value as Client)}
	>
		{#each clients as c (c.id)}
			<mm-segment value={c.id}>{c.label}</mm-segment>
		{/each}
	</mm-segmented-control>
	{#if client === 'claude-code'}
		<mm-code-sample language="shell" wrap label={m.home_connect_terminal()} code={claudeCode}
		></mm-code-sample>
		{@render note(m.home_connect_claude_code_signin())}
	{:else if client === 'claude'}
		{#if !onTheInternet(mcpUrl)}
			{@render note(m.home_connect_claude_unreachable())}
		{:else if refuses('claude.ai')}
			{@render adminFirst(m.home_connect_claude_admin())}
		{:else}
			{@render add('Claude', claudeLink(mcpUrl), true)}
			<mm-disclosure summary={m.home_connect_trouble()}>
				<div class="mm-stack" style="--mm-gap: var(--space-3)">
					{@render note(m.home_connect_claude_paste())}
					<mm-code-sample language="text" label={m.home_connect_mcp_url()} code={mcpUrl}
					></mm-code-sample>
				</div>
			</mm-disclosure>
		{/if}
	{:else if client === 'cursor'}
		{@render add('Cursor', cursorLink(mcpUrl))}
		<mm-disclosure summary={m.home_connect_trouble()}>
			<div class="mm-stack" style="--mm-gap: var(--space-3)">
				{@render note(m.home_connect_paste_file())}
				<mm-code-sample language="json" filename=".cursor/mcp.json" code={cursor}></mm-code-sample>
				{#if refuses('www.cursor.com')}
					{@render adminFirst(m.home_connect_cursor_admin())}
				{/if}
			</div>
		</mm-disclosure>
	{:else}
		{@render add('VS Code', vsCodeLink(mcpUrl))}
		<mm-disclosure summary={m.home_connect_trouble()}>
			<div class="mm-stack" style="--mm-gap: var(--space-3)">
				{@render note(m.home_connect_paste_file())}
				<mm-code-sample language="json" filename=".vscode/mcp.json" code={vsCode}></mm-code-sample>
			</div>
		</mm-disclosure>
	{/if}
	<mm-disclosure summary={m.home_connect_other_clients()}>
		<div class="mm-stack" style="--mm-gap: var(--space-3)">
			<div class="mm-cluster" style="--mm-gap: var(--space-2)">
				{#each others as o (o.name)}
					<mm-button size="sm" icon="add" href={o.href} external={o.external}>
						{m.home_connect_add_to({ client: o.name })}
					</mm-button>
				{/each}
			</div>
			{@render note(m.home_connect_any_client())}
			<mm-code-sample language="text" label={m.home_connect_mcp_url()} code={mcpUrl}
			></mm-code-sample>
		</div>
	</mm-disclosure>
</div>

<style>
	.clients {
		container-type: inline-size;
	}
	/* The clients stay in one row: closer together on a phone, and scrolled sideways where even that is too wide */
	mm-segmented-control {
		max-inline-size: 100%;
		overflow-x: auto;
		scrollbar-width: none;
	}
	mm-segmented-control::part(track) {
		max-inline-size: none;
	}
	mm-segment {
		flex: none;
	}
	@container (max-width: 20rem) {
		mm-segment {
			padding-inline: var(--space-1);
		}
	}
</style>
