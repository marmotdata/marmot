import { m } from '#lib/paraglide/messages.js';
import type { AgentCapabilities } from './api.ts';
import type { HeldModel } from '#lib/assistant/api.ts';
import { getModelDefaults, listModels, type ModelConnection } from '#lib/models/api.ts';

// The model connections an agent can run on. An agent names one or runs on the default for agents, and one whose own model was removed never moves to another without someone choosing it.

export interface AgentModels {
	connections: ModelConnection[];
	/** The default for agents: the one chosen in Settings, or the only one connected. */
	defaultId: string;
	/** Whether the list was read, so a connection missing from it was removed. */
	known: boolean;
}

export const noModels: AgentModels = { connections: [], defaultId: '', known: false };

/** The connections and the default. Someone who may not list them still sees the agent, without a choice of model. */
export async function loadModels(): Promise<AgentModels> {
	try {
		const [{ models: connections }, defaults] = await Promise.all([
			listModels(m.models_list_error()),
			getModelDefaults(m.models_list_error())
		]);
		const only = connections.length === 1 ? connections[0].id : '';
		return { connections, defaultId: defaults.tasks_model_id || only, known: true };
	} catch {
		return noModels;
	}
}

/** What stands between agents and a model: none connected, several with none chosen as the default, or a default that cannot be used. Empty when an agent that names no model can run. */
export type ModelGap = '' | 'none' | 'no-default' | 'unavailable';

/** What the server says agents lack. An agent can be written and saved with any of these. */
export function modelGap(caps: Pick<AgentCapabilities, 'enabled' | 'reason'> | null): ModelGap {
	if (!caps || caps.enabled) return '';
	switch (caps.reason) {
		case 'no_model':
			return 'none';
		case 'no_default':
			return 'no-default';
		case 'model_unavailable':
			return 'unavailable';
		default:
			return '';
	}
}

/** Agents are switched off on this instance. Without a model they can still be written, so that is not the same. */
export function isSwitchedOff(caps: Pick<AgentCapabilities, 'enabled' | 'reason'>): boolean {
	return !caps.enabled && !modelGap(caps);
}

/** The model an agent would run on, when it may not be sent what tools return. Someone who may not list the models still hears of the default. */
export function heldModel(
	models: AgentModels,
	id: string,
	from: string[],
	byDefault: HeldModel | undefined
): HeldModel | undefined {
	const runsOn = models.connections.find((c) => c.id === (id || models.defaultId));
	if (runsOn)
		return from.includes(runsOn.id)
			? { ...runsOn, withheld: runsOn.private_data === 'withheld' }
			: undefined;
	return id ? undefined : byDefault;
}

/** The connection an agent named has been removed. */
export function modelRemoved(models: AgentModels, id: string | undefined): boolean {
	return models.known && !!id && !models.connections.some((c) => c.id === id);
}

/** A choice of model in words: its name, or the default for agents and which one that is. */
export function modelLabel(models: AgentModels, id: string | undefined, name = ''): string {
	if (modelRemoved(models, id)) return m.agents_model_removed_name();
	const chosen = models.connections.find((c) => c.id === (id || models.defaultId))?.name || name;
	if (id) return chosen || id;
	if (chosen) return m.agents_model_default_named({ name: chosen });
	const several = models.known && models.connections.length > 1 && !models.defaultId;
	return several ? m.agents_model_no_default() : m.agents_model_default();
}
