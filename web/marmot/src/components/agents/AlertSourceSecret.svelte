<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { alertAuthWords } from '#lib/agents/tools.ts';
	import {
		GENERIC_WEBHOOK,
		signedRequestExample,
		type AlertSourceSecret
	} from '#lib/agents/api.ts';
	import '@marmotdata/elements/code-sample.js';
	import '@marmotdata/elements/copy-value.js';

	// An alert source's address and secret, shown once when it is made or replaced, with how its alerting system sends the secret
	let { fresh }: { fresh: AlertSourceSecret } = $props();

	// Without a root URL in its settings the server knows only the path, so the address is where this page was opened
	let address = $derived(new URL(fresh.url ?? '', location.origin).href);

	let generic = $derived(fresh.provider === GENERIC_WEBHOOK);
</script>

<div class="secret">
	<p>{m.agents_alert_sources_secret_note()}</p>
	<mm-copy-value label={m.agents_alert_sources_url()} value={address}></mm-copy-value>
	<mm-copy-value label={m.agents_alert_sources_secret()} value={fresh.secret}></mm-copy-value>
	<mm-description-list layout="stacked">
		<mm-description term={generic ? m.agents_webhook_how() : m.agents_alert_sources_how()}>
			{alertAuthWords(fresh.provider) || fresh.auth}
		</mm-description>
	</mm-description-list>
	{#if generic}
		<span class="mm-label" aria-hidden="true">{m.agents_webhook_example()}</span>
		<mm-code-sample
			wrap
			label={m.agents_webhook_example()}
			language="bash"
			code={signedRequestExample(address)}
		></mm-code-sample>
	{/if}
</div>

<style>
	.secret {
		display: grid;
		gap: var(--space-4);
		min-inline-size: 0;
	}
	p {
		margin: 0;
	}
</style>
