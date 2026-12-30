import type { ModelConnection, SensitiveData, SensitiveDataState } from './api.ts';

/** Whether sensitive data may go to a model, by the stricter of the rule and what was chosen for the model. A location that was never set counts as external. */
export function permits(
	allowed: SensitiveData['allowed'],
	{ location, private_data }: Pick<ModelConnection, 'location' | 'private_data'>
): boolean {
	if (private_data === 'withheld') return false;
	if (allowed === 'any' || (allowed === 'per_model' && private_data === 'allowed')) return true;
	return location === 'local' || (allowed !== 'local' && location === 'private');
}

/** The rule to send when part of it changes. The server takes it whole and refuses a model to continue on that may not receive sensitive data, so one the change rules out is taken off, unless the configuration sets it. */
export function changedRule(
	rule: SensitiveDataState,
	change: Partial<SensitiveData>,
	models: Pick<ModelConnection, 'id' | 'location' | 'private_data'>[]
): SensitiveData {
	const { allowed, untraced, continue_on } = { ...rule, ...change };
	const next = models.find((c) => c.id === continue_on);
	const keeps = rule.continue_on_from_config || (next && permits(allowed, next));
	return { allowed, untraced, continue_on: keeps ? continue_on : '' };
}

/** The model in use that may not receive sensitive data while nothing takes over from it, so that what it answers stops there. One that somebody chose to keep it from is no news to them. */
export function stopsAt(
	rule: SensitiveDataState,
	models: ModelConnection[],
	inUse: string | undefined
): ModelConnection | undefined {
	if (models.some((c) => c.id === rule.continue_on && permits(rule.allowed, c))) return;
	return models.find(
		(c) => c.id === inUse && c.private_data !== 'withheld' && !permits(rule.allowed, c)
	);
}

/** Whether model, which sensitive data stops at, only lacks a location, and who can set that: someone on the page, or whoever writes the configuration. */
export function lacksLocation(
	model: ModelConnection | undefined,
	canEdit: boolean
): 'here' | 'configuration' | undefined {
	if (!model || model.location || model.private_data) return;
	if (model.read_only) return 'configuration';
	return canEdit ? 'here' : undefined;
}

/** An upgrade left every model allowed, and nobody has said yet whether that is right. */
export const awaitsChoice = (rule: SensitiveDataState) => !rule.chosen && rule.allowed === 'any';
