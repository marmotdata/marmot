import type { ModelConnection, ModelConnectionInput, ModelProtocol } from './api.ts';

/** Which API a model speaks, from what someone typed: Anthropic's own, or the one nearly everything else offers. The form has a way to say otherwise. */
export function inferProtocol(baseURL: string, model: string, key = ''): ModelProtocol {
	const address = baseURL.trim().toLowerCase();
	if (address) return /(^|[/.])anthropic\.com(?=[:/]|$)/.test(address) ? 'anthropic' : 'openai';
	return /^claude/i.test(model.trim()) || key.trim().startsWith('sk-ant-') ? 'anthropic' : 'openai';
}

/** A name for a model nobody named: its own, with a number when that is taken. */
export function nameFor(model: string, taken: string[]): string {
	const base = model.trim();
	const used = new Set(taken.map((n) => n.toLowerCase()));
	let name = base;
	for (let n = 2; used.has(name.toLowerCase()); n++) name = `${base} ${n}`;
	return name;
}

/** A connection as a save takes it. A save replaces everything but the key, so a change to one part sends the rest as it was. */
export const inputOf = (c: ModelConnection): ModelConnectionInput => ({
	name: c.name,
	protocol: c.protocol,
	base_url: c.base_url,
	model: c.model,
	context_tokens: c.context_tokens,
	max_output_tokens: c.max_output_tokens,
	effort: c.effort,
	input_price_per_mtok: c.input_price_per_mtok,
	output_price_per_mtok: c.output_price_per_mtok,
	cached_input_price_per_mtok: c.cached_input_price_per_mtok,
	location: c.location
});
