<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { AssistantError, type Action } from '#lib/assistant/api.ts';
	import { changeId, toolChange } from '#lib/assistant/held.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { ChangeError, getChange, type Change } from '#lib/changes/api.ts';
	import ChangeView from '#components/changes/ChangeView.svelte';

	// A change through a plugin's tool, asked for in chat. It is the change card of the Changes pages with its decisions sent through the conversation, so Marmot carries on once it was decided. It waits as long as it has to: writing a message does not cancel it.
	let { action }: { action: Action } = $props();

	// The change card acts on the codes of the changes API, which the conversation passes on as they are but for its own few
	function toChangeError(err: unknown): unknown {
		if (!(err instanceof AssistantError)) return err;
		if (err.code === 'lost') return new ChangeError(m.changes_error_lost(), 0, 'lost');
		const words = err.detail || (err.code === 'busy' ? m.assistant_error_busy() : '');
		const code = err.code === 'action_closed' ? 'closed' : err.code;
		return new ChangeError(words || m.changes_error_failed(), 0, code);
	}

	async function send(run: () => Promise<Action>): Promise<Change> {
		let now: Action;
		try {
			now = await run();
		} catch (err) {
			throw toChangeError(err);
		}
		return toolChange(now) ?? getChange(changeId(action));
	}
</script>

{#if action.undo_unknown}
	<mm-callout tone="warning" compact heading={m.assistant_change_undo_unknown()}>
		{m.assistant_change_undo_unknown_body()}
	</mm-callout>
{/if}
<ChangeView
	id={changeId(action)}
	chat={{
		change: toolChange(action),
		title: action.display?.title || action.summary,
		busy: assistant.running,
		approve: (version, typed, dontAskAgain) =>
			send(() =>
				assistant.decideHeld(action.id, true, {
					version,
					typed: typed || undefined,
					dont_ask_again: dontAskAgain || undefined
				})
			),
		decline: () => send(() => assistant.decideHeld(action.id, false)),
		undo: () => send(() => assistant.undoHeld(action.id))
	}}
/>
