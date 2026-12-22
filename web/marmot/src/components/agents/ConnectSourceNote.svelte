<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';

	// What to do when no source's tools run here yet, said once and pointing at where to fix it
</script>

<mm-text variant="dense" tone="secondary" block>
	{m.agents_connect_source()}
	<mm-link href={resolve('/runs')}>{m.agents_open_pipelines()}</mm-link>
</mm-text>
