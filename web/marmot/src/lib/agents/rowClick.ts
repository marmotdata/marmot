/** Makes what sits in a row's end slot open the row too. The slot lies above the row's link, so a pointer landing on a pill or a time would otherwise do nothing; keyboard users reach the row itself. */
export function opensRow(node: HTMLElement) {
	node.style.cursor = 'pointer';
	const open = (e: MouseEvent) => {
		const target = node.closest('mm-list-item')?.shadowRoot?.querySelector('a, button');
		target?.dispatchEvent(
			new MouseEvent('click', {
				bubbles: true,
				composed: true,
				cancelable: true,
				ctrlKey: e.ctrlKey,
				metaKey: e.metaKey,
				shiftKey: e.shiftKey
			})
		);
	};
	node.addEventListener('click', open);
	return { destroy: () => node.removeEventListener('click', open) };
}
