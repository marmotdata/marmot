<script lang="ts">
	import type { Snippet } from 'svelte';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { fetchApi } from '#lib/api.ts';
	import { signInProvider } from '#lib/plugins/permissions.ts';
	import type { CommunitySignIn } from '#lib/plugins/community.ts';

	// A community plugin's one-click OAuth sign-in, in place of its token field: Marmot runs the provider's sign-in, keeps the refresh token itself and saves only a grant in the field, which it trades for a short-lived token before each run. A pasted token keeps working for custom setups.

	interface Props {
		pluginId: string;
		signIn: CommunitySignIn;
		/** The field's current value, a grant once connected or a pasted token. */
		value: unknown;
		onchange: (value: string | undefined) => void;
		/** Where the sign-in's token goes, said when a link chose the address. */
		sentTo?: string;
		/** Renders the plugin's own token field. */
		token: Snippet;
	}

	let { pluginId, signIn, value, onchange, sentTo = '', token }: Props = $props();

	// What a saved sensitive field reads as; sent back unchanged, the server keeps the stored grant
	const MASK = '********';
	const CHANNEL = 'marmot-oauth-connect';
	const GRANT_PREFIX = 'moa1.';

	let provider = $derived(signInProvider({ type: 'oauth2', authorize_url: signIn.authorize_url }));
	let current = $derived(typeof value === 'string' ? value : '');
	let connected = $derived(current.startsWith(GRANT_PREFIX) || current === MASK);
	// A pasted token keeps the token field; anything else starts on the sign-in button
	let useToken = $state(false);
	$effect.pre(() => {
		if (current !== '' && !current.startsWith(GRANT_PREFIX) && current !== MASK) useToken = true;
	});

	let pending = $state(false);
	let error = $state('');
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
			const res = await fetchApi('/integrations/oauth/redeem', {
				method: 'POST',
				body: JSON.stringify({ code, state })
			});
			const data = res.ok ? ((await res.json()) as { grant?: string }) : null;
			if (!data || typeof data.grant !== 'string' || !data.grant.startsWith(GRANT_PREFIX)) {
				fail(m.community_sign_in_failed({ provider }));
				return;
			}
			error = '';
			pending = false;
			onchange(data.grant);
		} catch {
			fail(m.community_sign_in_failed({ provider }));
		}
	}

	function handle(data: unknown) {
		if (!cleanup || typeof data !== 'object' || data === null) return;
		const msg = data as { type?: unknown; code?: unknown; state?: unknown };
		if (msg.type === 'marmot:oauth-callback') {
			if (typeof msg.code !== 'string' || typeof msg.state !== 'string') return;
			cleanup();
			cleanup = null;
			redeem(msg.code, msg.state);
		} else if (msg.type === 'marmot:oauth-error') {
			fail(m.community_sign_in_failed({ provider }));
		}
	}

	async function connect() {
		error = '';
		cleanup?.();
		// Opened before the request so the browser treats it as the click's own window; not noopener, since the callback answers through window.opener
		const popup = window.open('', CHANNEL, 'popup,width=720,height=800');
		if (!popup) {
			error = m.pipelines_github_popup_blocked();
			return;
		}
		pending = true;
		const onMessage = (event: MessageEvent) => {
			if (event.origin !== window.location.origin || event.source !== popup) return;
			handle(event.data);
		};
		const channel = typeof BroadcastChannel === 'undefined' ? null : new BroadcastChannel(CHANNEL);
		if (channel) channel.onmessage = (event: MessageEvent) => handle(event.data);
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
			const res = await fetchApi('/integrations/oauth/connect', {
				method: 'POST',
				body: JSON.stringify({ plugin_id: pluginId, token_field: signIn.token_field })
			});
			const { url } = res.ok ? ((await res.json()) as { url?: string }) : { url: undefined };
			if (typeof url !== 'string' || !url.startsWith('https://')) {
				popup.close();
				fail(m.community_sign_in_failed({ provider }));
				return;
			}
			popup.location.href = url;
		} catch {
			popup.close();
			fail(m.community_sign_in_failed({ provider }));
		}
	}
</script>

<div class="mm-stack" style="--mm-gap: var(--space-2)" data-field-path={signIn.token_field}>
	{#if useToken || !signIn.configured}
		{@render token()}
		{#if signIn.configured}
			<div>
				<mm-button
					size="sm"
					variant="ghost"
					onclick={() => {
						useToken = false;
						onchange(undefined);
					}}
				>
					{m.community_sign_in_use_provider({ provider })}
				</mm-button>
			</div>
		{:else}
			<p class="mm-caption m-0">
				{m.community_sign_in_not_registered({ provider })}
				<a class="mm-link" href={resolve('/settings/integrations')}>
					{m.community_sign_in_integrations_link()}
				</a>
			</p>
		{/if}
	{:else if connected}
		<div class="mm-cluster" style="--mm-gap: var(--space-3)">
			<mm-status-pill status="success" icon="check">
				{m.community_sign_in_connected({ provider })}
			</mm-status-pill>
			<mm-button size="sm" variant="ghost" onclick={() => onchange(undefined)}>
				{m.community_sign_in_disconnect()}
			</mm-button>
		</div>
	{:else}
		<div class="mm-cluster" style="--mm-gap: var(--space-3)">
			<mm-button variant="secondary" icon="login" loading={pending} onclick={connect}>
				{m.community_sign_in_button({ provider })}
			</mm-button>
			<mm-button
				size="sm"
				variant="ghost"
				onclick={() => {
					useToken = true;
					onchange(undefined);
				}}
			>
				{m.community_sign_in_use_token()}
			</mm-button>
		</div>
	{/if}
	{#if sentTo && !(useToken || !signIn.configured)}
		<p class="mm-caption m-0">{sentTo}</p>
	{/if}
	{#if error}
		<mm-callout tone="danger" compact>{error}</mm-callout>
	{/if}
</div>
