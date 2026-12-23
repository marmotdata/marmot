<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import '@marmotdata/elements/copy-value.js';
	import '@marmotdata/elements/drawer.js';
	import { m } from '#lib/paraglide/messages.js';
	import { ApiError, toasts } from '#lib/stores/toast.ts';
	import { formatDate } from '#lib/utils/format.ts';
	import {
		chatErrorWords,
		createLinkCode,
		getStatus,
		listMyLinks,
		unlinkAccount,
		type ChatLink,
		type ChatLinkCode,
		type ChatStatus
	} from '#lib/chat/api.ts';
	import { ensureRecentSignIn } from '#lib/auth/stepUp.ts';
	import { confirmPageUrl, signedInRecently } from '#lib/auth/stepUpApi.ts';
	import { newLink, platformToLink } from '#lib/chat/links.ts';
	import { platformName } from '#lib/chat/platforms.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// The person's own chat accounts. One is linked by sending the bot a code from it, which proves the account is theirs, and the page sees it arrive by itself.

	const POLL_MS = 3_000;
	const PURPOSE = { kind: 'chat_link' };

	let status = $state<ChatStatus | null>(null);
	let links = $state<ChatLink[] | null>(null);
	let error = $state('');
	let refused = $state(false);
	let code = $state<ChatLinkCode | null>(null);
	let expired = $state(false);
	let asking = $state('');

	let connected = $derived(status?.platforms.filter((p) => p.connected) ?? []);

	async function load() {
		error = '';
		refused = false;
		try {
			[status, links] = await Promise.all([getStatus(), listMyLinks()]);
		} catch (err) {
			refused = err instanceof ApiError && err.status === 403;
			error = chatErrorWords(err, m.chat_links_error());
		}
	}

	// Set while the person is asked to confirm it's them, so that coming back without having done so does not ask again
	const ASKED_KEY = 'marmot:chat-link-asked';

	// The bot's button leads here with ?link=slack, which does what pressing that platform's button does
	onMount(async () => {
		await load();
		const asked = page.url.searchParams.get('link');
		const provider = platformToLink(asked, status?.platforms ?? [], links ?? []);
		const before = sessionStorage.getItem(ASKED_KEY);
		sessionStorage.removeItem(ASKED_KEY);
		if (!provider) return;
		// Nothing was clicked here, so the browser would block a window: the confirm page opens in this tab and comes back
		if (!signedInRecently() && !before) {
			sessionStorage.setItem(ASKED_KEY, provider);
			window.location.assign(confirmPageUrl(PURPOSE, `/account/chat?link=${provider}`));
			return;
		}
		if (signedInRecently()) await ask(provider);
		// A reload then makes no new code
		void goto(resolve('/account/chat'), { replace: true, reset: false });
	});

	async function ask(provider: string) {
		if (asking) return;
		asking = provider;
		try {
			if (!(await ensureRecentSignIn(PURPOSE))) return;
			code = await createLinkCode(provider);
			expired = false;
		} catch (err) {
			toasts.error(chatErrorWords(err, m.chat_code_error()));
		} finally {
			asking = '';
		}
	}

	// While a code is shown the page looks for the account it links, and says when the code no longer works
	$effect(() => {
		if (!code || expired) return;
		const { provider, expires_at } = code;
		const timer = setInterval(async () => {
			if (Date.now() >= Date.parse(expires_at)) {
				expired = true;
				return;
			}
			if (document.hidden) return;
			const now = await listMyLinks().catch(() => null); // The next look may work
			if (!now) return;
			const added = newLink(links ?? [], now, provider);
			links = now;
			if (!added || code?.expires_at !== expires_at) return;
			code = null;
			toasts.success(m.chat_account_linked({ platform: platformName(provider) }));
		}, POLL_MS);
		return () => clearInterval(timer);
	});

	async function unlink(link: ChatLink) {
		const platform = platformName(link.provider);
		const ok = await MmConfirmDialog.confirm({
			heading: m.chat_unlink_heading({ name: link.external_name }),
			body: m.chat_unlink_body({ platform }),
			confirmLabel: m.chat_unlink(),
			confirmIcon: 'link-off',
			tone: 'danger'
		});
		if (!ok) return;
		try {
			await unlinkAccount(link.id);
			links = links?.filter((l) => l.id !== link.id) ?? null;
			toasts.success(m.chat_unlinked({ name: link.external_name }));
		} catch (err) {
			toasts.error(chatErrorWords(err, m.chat_unlink_error()));
		}
	}

	const line = (link: ChatLink) =>
		link.workspace_name
			? m.chat_account_line_in({
					platform: platformName(link.provider),
					workspace: link.workspace_name,
					date: formatDate(link.created_at)
				})
			: m.chat_account_line({
					platform: platformName(link.provider),
					date: formatDate(link.created_at)
				});
</script>

<mm-section heading={m.account_chat()} description={m.account_chat_description()}>
	{#if refused}
		<NoAccess compact thing={m.account_chat_thing()} />
	{:else if error}
		<mm-callout tone="danger" heading={m.chat_links_error()}>
			{error}
			<mm-button slot="actions" size="sm" icon="refresh" onclick={load}>
				{m.common_retry()}
			</mm-button>
		</mm-callout>
	{:else if !status || !links}
		<mm-skeleton loading count={2}></mm-skeleton>
	{:else}
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			{#if links.length}
				<mm-list aria-label={m.account_chat()}>
					{#each links as link (link.id)}
						<mm-list-item secondary={line(link)}>
							<mm-provider-logo slot="start" provider={link.provider} size={20} decorative
							></mm-provider-logo>
							{link.external_name}
							<mm-button slot="end" size="sm" variant="ghost" onclick={() => unlink(link)}>
								{m.chat_unlink()}
							</mm-button>
						</mm-list-item>
					{/each}
				</mm-list>
			{/if}
			{#if connected.length}
				<div class="mm-cluster" style="--mm-gap: var(--space-2)">
					{#each connected as p (p.provider)}
						<mm-button icon="link" loading={asking === p.provider} onclick={() => ask(p.provider)}>
							{m.chat_link_platform({ platform: platformName(p.provider) })}
						</mm-button>
					{/each}
				</div>
			{:else}
				<p class="m-0 text-mm-text-2">
					{status.enabled ? m.account_chat_no_bot() : m.account_chat_off()}
				</p>
			{/if}
		</div>
	{/if}
</mm-section>

{#if code}
	{@const platform = platformName(code.provider)}
	{@const provider = code.provider}
	<mm-drawer
		open
		dismissible
		heading={m.chat_link_platform({ platform })}
		onmm-close={() => (code = null)}
	>
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			{#if expired}
				<mm-callout tone="warning" heading={m.chat_code_expired()}>
					<mm-button
						slot="actions"
						size="sm"
						icon="refresh"
						loading={!!asking}
						onclick={() => ask(provider)}
					>
						{m.chat_code_new()}
					</mm-button>
				</mm-callout>
			{:else}
				<p class="m-0">{m.chat_code_send({ platform })}</p>
				<mm-copy-value label={m.chat_code_message()} value={code.command}></mm-copy-value>
				{#if code.urls?.length}
					<div class="mm-cluster" style="--mm-gap: var(--space-2)">
						{#each code.urls as bot (bot.url)}
							<mm-button size="sm" href={bot.url} external>
								{m.chat_code_open({ name: bot.name })}
							</mm-button>
						{/each}
					</div>
				{/if}
				<p class="m-0 text-mm-text-2">{m.chat_code_once()}</p>
				<mm-callout tone="info" compact aria-live="polite">{m.chat_code_waiting()}</mm-callout>
			{/if}
		</div>
		<mm-button slot="footer" data-close="done">{m.common_close()}</mm-button>
	</mm-drawer>
{/if}
