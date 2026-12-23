<script lang="ts">
	import { onDestroy, untrack } from 'svelte';
	import '@marmotdata/elements/drawer.js';
	import '@marmotdata/elements/instructions.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { ensureRecentSignIn } from '#lib/auth/stepUp.ts';
	import {
		chatErrorWords,
		checkTokens,
		connectBot,
		replaceTokens,
		type ChatCheck,
		type ChatConnection,
		type ChatPlatformOffer,
		type ChatTokens
	} from '#lib/chat/api.ts';
	import { tokenFields, tokenProblem, type Platform } from '#lib/chat/platforms.ts';

	// Connects a bot, or gives one already connected new tokens. The tokens are checked with the platform as soon as they are all pasted, and only what passed can be saved. They live in this component alone and go with it.
	let {
		platform,
		offer,
		connection = null,
		onclose,
		onsaved
	}: {
		platform: Platform;
		/** What the server says about creating the bot there. */
		offer?: ChatPlatformOffer;
		/** The bot whose tokens are being replaced. */
		connection?: ChatConnection | null;
		onclose: () => void;
		onsaved: (saved: ChatConnection) => void;
	} = $props();

	const fields = untrack(() => tokenFields(platform));

	let tokens = $state<ChatTokens>({ bot_token: '', app_token: '' });
	let check = $state<ChatCheck | null>(null);
	let checking = $state(false);
	let error = $state('');
	let saving = $state(false);
	let timer: ReturnType<typeof setTimeout> | undefined;
	// Only the answer about the tokens now in the fields counts
	let asked = 0;

	let ready = $derived(
		fields.every((f) => tokens[f.key]?.trim() && !tokenProblem(f, tokens[f.key] ?? ''))
	);

	const trimmed = () =>
		Object.fromEntries(fields.map((f) => [f.key, tokens[f.key]?.trim()])) as unknown as ChatTokens;

	onDestroy(() => {
		clearTimeout(timer);
		asked++;
	});

	function typed(key: 'bot_token' | 'app_token', value: string) {
		tokens[key] = value;
		check = null;
		error = '';
		checking = false;
		asked++;
		clearTimeout(timer);
		if (ready) timer = setTimeout(runCheck, 500);
	}

	async function runCheck() {
		const mine = ++asked;
		checking = true;
		check = null;
		error = '';
		try {
			const result = await checkTokens(platform.id, trimmed(), connection?.id);
			if (mine === asked) check = result;
		} catch (err) {
			if (mine === asked) error = chatErrorWords(err, m.chat_check_error());
		} finally {
			if (mine === asked) checking = false;
		}
	}

	async function save(e: Event) {
		e.preventDefault();
		if (saving || !check?.ok) return;
		saving = true;
		error = '';
		try {
			// Replacing a token needs a recent sign-in, asked for straight from the click so the browser lets the window open
			if (connection && !(await ensureRecentSignIn({ kind: 'chat_token' }))) return;
			onsaved(
				connection
					? await replaceTokens(connection.id, trimmed())
					: await connectBot(platform.id, trimmed())
			);
		} catch (err) {
			error = chatErrorWords(err, m.chat_save_error());
		} finally {
			saving = false;
		}
	}
</script>

<mm-drawer
	open
	heading={connection
		? m.chat_replace_heading({ platform: platform.name() })
		: m.chat_connect_platform({ platform: platform.name() })}
	onmm-close={onclose}
>
	<form
		id="connect-chat"
		class="mm-stack"
		style="--mm-gap: var(--space-6)"
		novalidate
		onsubmit={save}
	>
		<mm-instructions>
			{#each platform.steps as step (step.heading)}
				{#if !connection || step.field}
					<mm-instruction heading={step.heading()}>
						<div class="mm-stack" style="--mm-gap: var(--space-3)">
							<p class="m-0 text-mm-text-2">{step.body()}</p>
							{#if step.link}
								<div>
									<mm-button size="sm" href={step.link.href} external>
										{step.link.label()}
									</mm-button>
								</div>
							{/if}
							{#if step.create && (offer?.create_url || offer?.app_manifest)}
								<div class="mm-cluster" style="--mm-gap: var(--space-2)">
									{#if offer.create_url}
										<mm-button size="sm" href={offer.create_url} external>
											{step.create.open()}
										</mm-button>
									{/if}
									{#if offer.app_manifest}
										<mm-copy-button
											size="sm"
											icon-only="false"
											label={step.create.copy()}
											value={offer.app_manifest}
										></mm-copy-button>
									{/if}
								</div>
							{/if}
							{#if step.invite && check?.invite_url}
								<div>
									<mm-button size="sm" href={check.invite_url} external>
										{m.chat_discord_invite_open()}
									</mm-button>
								</div>
							{/if}
							{#if step.field}
								{@const field = step.field}
								<mm-text-field
									type="password"
									label={field.label()}
									required
									autocomplete="new-password"
									value={tokens[field.key]}
									error={tokenProblem(field, tokens[field.key] ?? '')}
									onmm-input={(e: CustomEvent<MmValueDetail>) => typed(field.key, e.detail.value)}
								></mm-text-field>
							{/if}
						</div>
					</mm-instruction>
				{/if}
			{/each}
		</mm-instructions>

		<div class="mm-stack" style="--mm-gap: var(--space-3)" aria-live="polite">
			{#if checking}
				<mm-callout tone="info" compact>
					{m.chat_checking({ platform: platform.name() })}
				</mm-callout>
			{/if}
			{#if check?.ok}
				<mm-callout
					tone="success"
					compact
					heading={check.workspace_name
						? m.chat_check_found_in({
								bot: check.bot_name ?? '',
								workspace: check.workspace_name
							})
						: m.chat_check_found({ bot: check.bot_name ?? '' })}
				></mm-callout>
			{/if}
			{#if check?.problems.length}
				<mm-callout
					tone={check.ok ? 'warning' : 'danger'}
					heading={check.ok ? m.chat_check_also() : m.chat_check_failed()}
				>
					{#if check.problems.length === 1}
						{check.problems[0]}
					{:else}
						<ul class="problems">
							{#each check.problems as problem (problem)}<li>{problem}</li>{/each}
						</ul>
					{/if}
					<mm-button slot="actions" size="sm" icon="refresh" onclick={runCheck}>
						{m.chat_check_again()}
					</mm-button>
				</mm-callout>
			{/if}
			{#if error}
				<mm-callout tone="danger" heading={check?.ok ? m.chat_save_error() : m.chat_check_error()}>
					{error}
					{#if !check?.ok}
						<mm-button slot="actions" size="sm" icon="refresh" onclick={runCheck}>
							{m.chat_check_again()}
						</mm-button>
					{/if}
				</mm-callout>
			{/if}
		</div>
	</form>
	<mm-button slot="footer" data-close="cancel">{m.common_cancel()}</mm-button>
	<mm-button
		slot="footer"
		variant="primary"
		type="submit"
		form="connect-chat"
		loading={saving}
		disabled={saving || !check?.ok}
	>
		{connection ? m.chat_replace_token() : m.chat_connect_platform({ platform: platform.name() })}
	</mm-button>
</mm-drawer>

<style>
	.problems {
		display: grid;
		gap: var(--space-1);
		margin: 0;
		padding-inline-start: var(--space-5);
		list-style: disc;
	}
</style>
