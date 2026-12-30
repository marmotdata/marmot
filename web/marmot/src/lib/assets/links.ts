import type { LineageEdge } from '#lib/lineage/types.ts';

/** The other end of a link. */
export interface LinkedAsset {
	id: string;
	mrn: string;
	name: string;
	type: string;
	providers: string[];
}

/** A link Marmot made because one asset names an address or identifier that only the other answers to. */
export interface AssetLink {
	relation: string;
	/** Set when the asset asked about is the one that names the other. */
	outgoing: boolean;
	asset: LinkedAsset;
	evidence: string;
	identifier?: string;
	since: string;
	seen_at: string;
}

export interface AssetLinks {
	links: AssetLink[];
	total: number;
	more?: boolean;
	doubts?: {
		identifier: string;
		answers: { asset: LinkedAsset; pipelines: string[] }[];
		/** Set when a source has two things under one MRN, so that even one answer is no link. */
		shared_mrn?: boolean;
		/** What the two things are called, when that is not the name of the asset asked about. */
		thing?: string;
		/** The pipelines that read different things under that MRN, each of which needs a name of its own. One without an id sends its runs, so its settings are elsewhere. */
		unnamed?: { id?: string; name: string }[];
	}[];
	places?: LinkPlace[];
	said?: LinkPlace;
	/** Where the address its source was reached at shows that it runs. Then the places are the others there are. */
	found?: LinkPlace;
}

export interface LinkPlace {
	scope: string;
	pipelines: string[];
	/** One the asset points at that something in this place answers to. */
	identifier?: string;
	/** Set when Marmot read nothing there itself: what it knows of the place was sent to it. */
	sent?: boolean;
	/** Who sent it, since a pipeline is called what they like. */
	sent_by?: string[];
	said_by?: string;
	said_at?: string;
}

/** Something an asset is linked to, under what it is to it: a relation of a link, or a lineage type that moves no data, with ">" when the asset is the one that has it. */
export interface Neighbour {
	how: string;
	asset: LinkedAsset;
	link?: AssetLink;
}

const STRUCTURAL = ['DEPLOYS', 'EXPOSES', 'RUNS'];

/** What an asset is linked to without data moving, links between sources first. What contains it is only told beside something else, since a table in its schema is no news. */
export function neighbours(
	mrn: string,
	links: AssetLink[],
	edges: Pick<LineageEdge, 'source' | 'target' | 'type' | 'origin'>[],
	assets: LinkedAsset[]
): Neighbour[] {
	const found: Neighbour[] = links.map((link) => ({
		how: (link.outgoing ? '>' : '<') + link.relation,
		asset: link.asset,
		link
	}));
	const byMrn = new Map(assets.map((a) => [a.mrn, a]));
	const inside: Neighbour[] = [];
	const seen = new Set<string>();
	for (const e of edges) {
		// Those are in links already
		if (e.origin === 'linked') continue;
		const type = (e.type ?? '').toUpperCase();
		const other = byMrn.get(e.source === mrn ? e.target : e.source);
		if (!other || other.mrn === mrn || (e.source !== mrn && e.target !== mrn)) continue;
		const key = `${type} ${e.source} ${e.target}`;
		if (seen.has(key)) continue;
		seen.add(key);
		if (STRUCTURAL.includes(type))
			found.push({ how: (e.source === mrn ? '>' : '<') + type, asset: other });
		else if (type === 'CONTAINS' && e.target === mrn)
			inside.push({ how: '<CONTAINS', asset: other });
	}
	return found.length > 0 ? [...found, ...inside] : [];
}
