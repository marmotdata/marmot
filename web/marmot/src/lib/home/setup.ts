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

export interface SetupRun {
	id: string;
	schedule_id?: string;
	pipeline_name?: string;
	status: string;
	extracting_at?: string;
	writing_at?: string;
	finished_at?: string;
	assets_created?: number;
	assets_updated?: number;
	lineage_created?: number;
}

/** What Marmot is doing with a source it reads for the first time. */
export interface FirstRead {
	phase: 'connecting' | 'reading' | 'writing' | 'read';
	name: string;
	things: number;
	links: number;
	/** How many others are being read for the first time as well. */
	others: number;
}

/** How long after its end a first read is still told of. */
export const TOLD_FOR = 5 * 60 * 1000;

const underWay = (r: SetupRun) => ['pending', 'claimed', 'running'].includes(r.status);

/** The first read under way, or else the one that has just ended well. The runs come newest first. */
export function firstRead(runs: SetupRun[], now: number): FirstRead | null {
	const first = runs.filter(
		(r, i) =>
			r.schedule_id &&
			r.pipeline_name &&
			!runs.slice(i + 1).some((b) => b.schedule_id === r.schedule_id && b.status === 'succeeded')
	);
	const reading = first.filter(underWay);
	const run =
		reading[0] ??
		first.find(
			(r) =>
				r.status === 'succeeded' &&
				r.finished_at &&
				now - new Date(r.finished_at).getTime() < TOLD_FOR
		);
	if (!run) return null;
	return {
		phase:
			run.status === 'succeeded'
				? 'read'
				: run.writing_at
					? 'writing'
					: run.extracting_at
						? 'reading'
						: 'connecting',
		name: run.pipeline_name!,
		things: (run.assets_created ?? 0) + (run.assets_updated ?? 0),
		links: run.lineage_created ?? 0,
		others: Math.max(0, reading.length - 1)
	};
}

/** The step to go on with: the first that is neither done nor skipped. */
export const nextStep = (
	steps: SetupStep[],
	done: Record<SetupStep, boolean>,
	skipped: string[]
): SetupStep | null => steps.find((s) => !done[s] && !skipped.includes(s)) ?? null;
