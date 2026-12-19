<script lang="ts">
	import { onMount } from 'svelte';
	import '@marmotdata/elements/copy-value.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { signInProvider } from '#lib/plugins/permissions.ts';
	import {
		communitySignIns,
		listCommunity,
		removeSignInApp,
		setSignInApp,
		type CommunitySignIn
	} from '#lib/plugins/community.ts';

	// The OAuth apps behind community plugins' one-click sign-ins: an administrator registers each with its provider once, using the redirect URI shown, and enters the client ID and secret here. The secret is stored encrypted and never shown again.
	const canManage = $derived(holdsAtRoot($myAccess, 'plugins:manage'));

	interface Item {
		pluginId: string;
		redirectUri: string;
		signIn: CommunitySignIn;
	}

	let items = $state<Item[]>([]);
	let loaded = $state(false);
	let forms = $state<Record<string, { clientId: string; secret: string; open: boolean }>>({});
	let busy = $state<string | null>(null);

	const key = (i: Item) => `${i.pluginId}#${i.signIn.token_field}`;
	const provider = (s: CommunitySignIn) =>
		signInProvider({ type: 'oauth2', authorize_url: s.authorize_url });

	async function load() {
		const out: Item[] = [];
		try {
			const { plugins } = await listCommunity();
			const withOAuth = plugins.filter((p) =>
				(p.permissions.sign_in ?? []).some((s) => s.type === 'oauth2')
			);
			for (const p of withOAuth) {
				const res = await communitySignIns(p.id);
				for (const s of res.sign_ins)
					out.push({ pluginId: p.id, redirectUri: res.redirect_uri, signIn: s });
			}
		} catch {
			// No community plugins here, or none can be read: the section stays away
		}
		items = out;
		for (const i of out) forms[key(i)] ??= { clientId: '', secret: '', open: !i.signIn.configured };
		loaded = true;
	}

	onMount(load);

	async function save(i: Item) {
		const f = forms[key(i)];
		busy = key(i);
		try {
			await setSignInApp(i.pluginId, i.signIn.token_field, f.clientId.trim(), f.secret);
			toasts.success(m.community_apps_saved({ name: i.pluginId }));
			forms[key(i)] = { clientId: '', secret: '', open: false };
			await load();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.community_apps_save_error());
		} finally {
			busy = null;
		}
	}

	async function remove(i: Item) {
		const ok = await MmConfirmDialog.confirm({
			heading: m.community_apps_remove_heading({ provider: provider(i.signIn) }),
			body: m.community_apps_remove_body(),
			confirmLabel: m.community_apps_remove(),
			confirmIcon: 'delete',
			tone: 'danger'
		});
		if (!ok) return;
		busy = key(i);
		try {
			await removeSignInApp(i.pluginId, i.signIn.token_field);
			toasts.success(m.community_apps_removed({ name: i.pluginId }));
			await load();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.community_apps_remove_error());
		} finally {
			busy = null;
		}
	}
</script>

{#if loaded && items.length > 0}
	<mm-section heading={m.community_apps_heading()} description={m.community_apps_intro()}>
		<div class="mm-stack" style="--mm-gap: var(--space-8)">
			{#each items as i (key(i))}
				{@const f = forms[key(i)]}
				<div class="mm-stack app" style="--mm-gap: var(--space-3)" data-testid="community-app">
					<mm-heading level={3} variant="heading-sm">
						{m.community_apps_item_heading({
							name: i.pluginId,
							provider: provider(i.signIn)
						})}
					</mm-heading>
					<mm-copy-value label={m.community_apps_redirect_uri()} value={i.redirectUri}
					></mm-copy-value>
					{#if i.signIn.problem}
						<mm-callout tone="warning" compact heading={i.signIn.problem}></mm-callout>
					{/if}
					{#if i.signIn.configured}
						<mm-description-list>
							<mm-description term={m.community_apps_client_id()} mono>
								{i.signIn.client_id}
							</mm-description>
							<mm-description term={m.community_apps_client_secret()}>
								{m.community_apps_secret_stored()}
							</mm-description>
						</mm-description-list>
					{/if}
					{#if !canManage}
						<p class="mm-caption m-0">{m.community_apps_ask_admin()}</p>
					{:else if f?.open}
						<form
							class="mm-stack"
							style="--mm-gap: var(--space-4)"
							onsubmit={(e) => {
								e.preventDefault();
								save(i);
							}}
						>
							<mm-text-field
								label={m.community_apps_client_id()}
								required
								mono
								autocomplete="off"
								value={f.clientId}
								onmm-input={(e: CustomEvent<{ value: string }>) => (f.clientId = e.detail.value)}
							></mm-text-field>
							<mm-text-field
								type="password"
								label={m.community_apps_client_secret()}
								required
								autocomplete="new-password"
								value={f.secret}
								onmm-input={(e: CustomEvent<{ value: string }>) => (f.secret = e.detail.value)}
							></mm-text-field>
							<div>
								<mm-button
									type="submit"
									variant="secondary"
									loading={busy === key(i)}
									disabled={busy !== null || !f.clientId.trim() || !f.secret}
								>
									{m.community_apps_save()}
								</mm-button>
							</div>
						</form>
					{:else}
						<div class="mm-cluster" style="--mm-gap: var(--space-3)">
							<mm-button size="sm" variant="secondary" onclick={() => (f.open = true)}>
								{m.community_apps_replace()}
							</mm-button>
							<mm-button
								size="sm"
								variant="ghost"
								icon="delete"
								disabled={busy !== null}
								onclick={() => remove(i)}
							>
								{m.community_apps_remove()}
							</mm-button>
						</div>
					{/if}
				</div>
			{/each}
		</div>
	</mm-section>
{/if}

<style>
	.app {
		max-inline-size: 32rem;
	}
</style>
