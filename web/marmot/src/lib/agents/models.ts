import { m } from '#lib/paraglide/messages.js';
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

/** What stands between agents and a model: none connected, or several with none chosen as the default. Empty when an agent that names no model can run. */
export type ModelGap = '' | 'none' | 'no-default';

/** Read from the list itself where the viewer may see it, and otherwise from what the server says of agents. */
export function modelGap(models: AgentModels, reason?: string): ModelGap {
	if (!models.known) return reason === 'no_model' ? 'none' : '';
	if (!models.connections.length) return 'none';
	return models.defaultId ? '' : 'no-default';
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
	return modelGap(models) === 'no-default' ? m.agents_model_no_default() : m.agents_model_default();
}
