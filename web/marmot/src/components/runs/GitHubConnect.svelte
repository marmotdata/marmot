<script lang="ts">
	import type { Snippet } from 'svelte';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { fetchApi } from '#lib/api.ts';
	import type { GitHubStatus } from '#lib/integrations/github.ts';
	import type { ConfigObject } from './pipeline';

	// How a GitHub pipeline, of the core plugin or of a community plugin that declares the github sign-in, signs in, in place of the plugin's token field: Connect to GitHub when the server can, an access token otherwise or by choice. Connecting fills the plugin's hidden connection field with a grant Marmot trades for a short-lived token before each run.

	interface Props {
		config: ConfigObject;
		status: GitHubStatus;
		onedit: (path: string) => void;
		/** Renders the plugin's own access token field. */
		token: Snippet;
		/** Called after switching between the two ways, for anything else that holds a token to follow. */
		onswitch?: (useToken: boolean) => void;
		/** Where the sign-in's token goes, said when a link chose the address. */
		sentTo?: string;
		/** Whether the plugin has an owner setting, which connecting fills with the account the App was installed on. */
		hasOwner?: boolean;
	}

	let {
		config = $bindable(),
		status,
		onedit,
		token,
		onswitch,
		sentTo = '',
		hasOwner = true
	}: Props = $props();

	// What a saved sensitive field reads as; sent back unchanged, the server keeps the stored grant
	const MASK = '********';
	const CHANNEL = 'marmot-github-connect';

	interface RedeemResponse {
		grant: string;
		installation: { id: number; account: string; account_type: string };
		repositories: number;
	}

	// A saved token keeps the token; anything else starts on Connect to GitHub
	let useToken = $state(
		typeof config.token === 'string' && config.token !== '' && !config.connection
	);
	// What the other way held, put back if the user switches back before saving
	let stash: { token?: ConfigObject[string]; connection?: ConfigObject[string] } = {};

	let pending = $state(false);
	let error = $state('');
	let connected = $state<{ account: string; repositories: number } | null>(null);
	let connection = $derived(typeof config.connection === 'string' ? config.connection : '');

	function switchTo(token: boolean) {
		const drop = token ? 'connection' : 'token';
		const restore = token ? 'token' : 'connection';
		if (config[drop] !== undefined && config[drop] !== '') stash[drop] = config[drop];
		delete config[drop];
		if (stash[restore] !== undefined) {
			config[restore] = stash[restore];
			delete stash[restore];
		}
		useToken = token;
		error = '';
		onswitch?.(token);
		onedit(drop);
	}

	// Connect to GitHub may become possible while the form is open, and must not hide a token typed before
	$effect(() => {
		if (!status.available) useToken = !!config.token && !config.connection;
	});

	// Set by a connect in progress; cleared once a message has been handled, so a second copy of it is ignored
	let cleanup: (() => void) | null = null;
	$effect(() => () => cleanup?.());

	function fail(message: string) {
		error = message;
		pending = false;
		cleanup?.();
		cleanup = null;
	}

	async function redeem(code: string, state: string) {
		try {
			const res = await fetchApi('/integrations/github/redeem', {
				method: 'POST',
				body: JSON.stringify({ code, state })
			});
			const data = res.ok ? ((await res.json()) as RedeemResponse) : null;
			if (!data || typeof data.grant !== 'string' || data.grant === '') {
				fail(m.pipelines_github_failed());
				return;
			}
			config.connection = data.grant;
			connected = { account: data.installation.account, repositories: data.repositories };
			// The organisation is whoever the App was installed on, unless one is already set
			if (hasOwner && !config.owner) {
				config.owner = data.installation.account;
				onedit('owner');
			}
			error = '';
			pending = false;
			onedit('connection');
		} catch {
			fail(m.pipelines_github_failed());
		}
	}

	function handle(data: unknown) {
		if (!cleanup || typeof data !== 'object' || data === null) return;
		const msg = data as { type?: unknown; code?: unknown; state?: unknown };
		if (msg.type === 'marmot:github-callback') {
			if (typeof msg.code !== 'string' || typeof msg.state !== 'string') return;
			cleanup();
			cleanup = null;
			redeem(msg.code, msg.state);
		} else if (msg.type === 'marmot:github-error') {
			fail(m.pipelines_github_failed());
		}
	}

	async function connect() {
		error = '';
		cleanup?.();
		// Opened before the request so the browser treats it as the click's own window and does not block it; not noopener, since the callback answers through window.opener
		const popup = window.open('', 'marmot-github-connect', 'popup,width=720,height=800');
		if (!popup) {
			error = m.pipelines_github_popup_blocked();
			return;
		}
		pending = true;

		const onMessage = (event: MessageEvent) => {
			if (event.origin !== window.location.origin || event.source !== popup) return;
			handle(event.data);
		};
		// The callback also announces itself here, in case a page on the way cut the opener
		const channel = typeof BroadcastChannel === 'undefined' ? null : new BroadcastChannel(CHANNEL);
		if (channel) channel.onmessage = (event: MessageEvent) => handle(event.data);
		// A closed popup ends the wait but not the listening: a page that cut the opener also makes the popup read as closed, and its answer still arrives on the channel
		const closed = window.setInterval(() => {
			if (popup.closed) {
				window.clearInterval(closed);
				pending = false;
			}
		}, 500);
		window.addEventListener('message', onMessage);
		cleanup = () => {
			window.removeEventListener('message', onMessage);
			channel?.close();
			window.clearInterval(closed);
		};

		try {
			const res = await fetchApi('/integrations/github/connect', { method: 'POST' });
			const { url } = res.ok ? ((await res.json()) as { url?: string }) : { url: undefined };
			const local = typeof url === 'string' && url.startsWith(window.location.origin + '/');
			if (typeof url !== 'string' || !(url.startsWith('https://') || local)) {
				popup.close();
				fail(m.pipelines_github_failed());
				return;
			}
			popup.location.href = url;
		} catch {
			popup.close();
			fail(m.pipelines_github_failed());
		}
	}

	function disconnect() {
		delete config.connection;
		connected = null;
		error = '';
		onedit('connection');
	}
</script>

<div class="mm-stack" style="--mm-gap: var(--space-2)" data-field-path="connection">
	{#if !status.available || useToken}
		{@render token()}
		{#if status.available}
			<div>
				<mm-button size="sm" variant="ghost" onclick={() => switchTo(false)}>
					{m.pipelines_github_use_app()}
				</mm-button>
			</div>
		{:else if status.can_set_up}
			<p class="mm-caption m-0">
				{m.pipelines_github_set_up_hint()}
				<!-- In a tab of its own, since this form holds what nobody has saved yet -->
				<a
					class="mm-link"
					href={resolve('/settings/integrations?from=pipeline' as '/settings/integrations')}
					target="_blank"
				>
					{m.pipelines_github_set_up_link()}
				</a>
			</p>
		{/if}
	{:else if connection}
		<div class="mm-cluster" style="--mm-gap: var(--space-3)">
			<mm-status-pill status="success" icon="check">
				{m.pipelines_github_connected()}
			</mm-status-pill>
			{#if connected && connection !== MASK}
				<span class="mm-muted">
					{m.pipelines_github_connected_detail({
						account: connected.account,
						count: connected.repositories,
						formatted: connected.repositories.toLocaleString()
					})}
				</span>
			{/if}
			{#if connection === MASK}
				<mm-button size="sm" variant="secondary" loading={pending} onclick={connect}>
					{m.pipelines_github_again()}
				</mm-button>
			{/if}
			<mm-button size="sm" variant="ghost" onclick={disconnect}>
				{m.pipelines_github_disconnect()}
			</mm-button>
		</div>
	{:else}
		<div class="mm-cluster" style="--mm-gap: var(--space-3)">
			<mm-button variant="secondary" loading={pending} onclick={connect}>
				<mm-provider-logo slot="icon" provider="github" size={16} decorative></mm-provider-logo>
				{m.pipelines_github_connect()}
			</mm-button>
			<mm-button size="sm" variant="ghost" onclick={() => switchTo(true)}>
				{m.pipelines_github_use_token()}
			</mm-button>
		</div>
		<p class="mm-caption m-0">{m.pipelines_github_connect_hint()}</p>
	{/if}
	{#if sentTo && !(useToken || !status.available)}
		<p class="mm-caption m-0">{sentTo}</p>
	{/if}
	{#if error}
		<mm-callout tone="danger" compact>{error}</mm-callout>
	{/if}
</div>
