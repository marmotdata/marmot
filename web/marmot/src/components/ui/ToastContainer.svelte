<script lang="ts">
	import { toasts, type Toast } from '#lib/stores/toast.ts';

	// How wide the panel docked on the end edge is, 0 when none is open. Toasts stand beside it, since its message box is where they would otherwise be.
	let { dockWidth = 0 }: { dockWidth?: number } = $props();

	// The app's toasts as mm-toast elements in one mm-toaster. The store keeps owning each toast's lifetime, so the elements get no timer of their own and closing one removes it from the store.
	const TONES: Record<Toast['variant'], 'success' | 'danger' | 'info' | 'warning'> = {
		success: 'success',
		error: 'danger',
		info: 'info',
		warning: 'warning'
	};
</script>

<mm-toaster class:docked={dockWidth > 0} style:--dock-width="{dockWidth}px">
	{#each $toasts as toast (toast.id)}
		<mm-toast
			tone={TONES[toast.variant]}
			message={toast.message}
			duration={0}
			onmm-dismiss={() => toasts.remove(toast.id)}
		></mm-toast>
	{/each}
</mm-toaster>

<style>
	.docked {
		inset-inline-end: calc(var(--dock-width) + var(--space-6));
	}
	/* Too narrow for a toast beside the panel, which covers the page on a phone: toasts go under its heading, clear of the message box */
	@media (max-width: 880px) {
		.docked {
			inset-block: calc(var(--space-12) * 2) auto;
			inset-inline-end: var(--space-4);
		}
	}
</style>
