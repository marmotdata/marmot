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
	let { fresh, ondone }: { fresh: AlertSourceSecret; ondone: () => void } = $props();
</script>

<section class="secret" aria-labelledby="alert-source-secret">
	<h3 id="alert-source-secret" class="heading">
		{m.agents_alert_sources_secret_heading({ name: fresh.name })}
	</h3>
	<p class="note">{m.agents_alert_sources_secret_note()}</p>
	<mm-copy-value label={m.agents_alert_sources_url()} value={fresh.url ?? ''}></mm-copy-value>
	<mm-copy-value label={m.agents_alert_sources_secret()} value={fresh.secret}></mm-copy-value>
	<mm-description-list layout="stacked">
		<mm-description
			term={fresh.provider === GENERIC_WEBHOOK
				? m.agents_webhook_how()
				: m.agents_alert_sources_how()}
		>
			{alertAuthWords(fresh.provider)}
		</mm-description>
	</mm-description-list>
	{#if fresh.provider === GENERIC_WEBHOOK}
		<span class="mm-label" aria-hidden="true">{m.agents_webhook_example()}</span>
		<mm-code-sample
			wrap
			label={m.agents_webhook_example()}
			language="bash"
			code={signedRequestExample(fresh.url ?? '')}
		></mm-code-sample>
	{/if}
	<div>
		<mm-button size="sm" onclick={ondone}>{m.agents_alert_sources_done()}</mm-button>
	</div>
</section>

<style>
	.heading {
		margin: 0;
		font: var(--text-heading-sm);
	}
	.note {
		margin: 0;
		color: var(--mm-text-2);
		font: var(--text-dense);
	}
	.secret {
		display: grid;
		gap: var(--space-3);
		padding: var(--space-4);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-md);
		background: var(--mm-surface);
	}
</style>
