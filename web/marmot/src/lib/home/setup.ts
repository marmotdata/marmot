/** The steps that get a new Marmot going, in the order they are asked for. */
export type SetupStep = 'source' | 'model' | 'agent';

export interface SetupPipeline {
	plugin_id: string;
	last_run_status?: string;
	created_by?: string;
	managed_by?: string;
}

export interface CatalogCounts {
	types: Record<string, { count?: number }>;
	providers: Record<string, number>;
}

/** The pipeline Marmot makes for the Docker it was given. It shows which sources there are and is none that somebody connected. */
const madeByMarmot = (p: SetupPipeline) =>
	p.plugin_id === 'docker' && !p.created_by && !p.managed_by;

/** Whether a source is connected, by hand, in the configuration or from the command line. It has failed when nothing of it was ever read. */
export function sourceState(
	pipelines: SetupPipeline[],
	{ types, providers }: CatalogCounts
): 'none' | 'failed' | 'connected' {
	const others = pipelines.filter((p) => !madeByMarmot(p));
	const from = (provider: string) =>
		Object.entries(providers).find(([name]) => name.toLowerCase() === provider)?.[1] ?? 0;
	// Agents and knowledge entries are written into Marmot, not read from a source
	const things =
		Object.entries(types).reduce((n, [type, t]) => (type === 'Agent' ? n : n + (t.count ?? 0)), 0) -
		from('marmot') -
		(others.length < pipelines.length ? from('docker') : 0);
	if (things > 0 || others.some((p) => p.last_run_status !== 'failed')) return 'connected';
	return others.length > 0 ? 'failed' : 'none';
}

/** The step to go on with: the first that is neither done nor skipped. */
export const nextStep = (
	steps: SetupStep[],
	done: Record<SetupStep, boolean>,
	skipped: string[]
): SetupStep | null => steps.find((s) => !done[s] && !skipped.includes(s)) ?? null;
