import { MmFormControl } from '@marmotdata/elements/core/form-control.js';

/**
 * Works around @marmotdata/elements 0.1.18: a control that was disabled and is enabled again keeps its box disabled, because it draws while the browser still reports the old state and drops the redraw asked for when that changes. Reading the state from the element and its fieldset, rather than from what the browser last reported, is always up to date. Remove it once the element is fixed.
 */
Object.defineProperty(MmFormControl.prototype, 'isDisabled', {
	configurable: true,
	get(this: MmFormControl) {
		return this.disabled || !!this.closest('fieldset[disabled]');
	}
});
