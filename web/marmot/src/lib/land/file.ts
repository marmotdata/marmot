/** The file the land is drawn from. The server works out every number; one that isn't known is left out and never sent as 0. */
export interface LandFile {
	/** Which level this is: '' for the whole, else the ids on the way in, joined by '/'. */
	at: string;
	/** The way here, the whole first. */
	trail: { id: string; name: string }[];
	/** What makes the place gone into one. A word is Marmot's own guess from the names of things, the others are facts. */
	rule?: 'product' | 'container' | 'word';
	/** How many things the whole land holds. */
	whole: number;
	count: LandCount;
	/** How many things of a place too full to draw are not drawn. */
	rest?: number;
	/** What the sources say at all. Without health nothing is ever red, without need no height is known. */
	reads: { health: boolean; need: boolean };
	places: LandPlace[];
	/** Two places, how near they belong from 0 to 1, and in which step of ten their links are. The last is there when these only say what is installed by or after what. */
	ties: [string, string, near: number, step?: number, only?: 'install'][];
	/** For each place what depends on it: a place, or a part as place/part, and how many things. */
	reach: Record<string, [string, number][]>;
	/** The same outside this level, as a path from the top. */
	out?: Record<string, [string, number][]>;
}

export interface LandCount {
	things: number;
	/** Things Marmot understands. */
	known?: number;
	new?: number;
	wrong?: number;
	/** Things elsewhere that would stop if this did. */
	depend?: number;
	/** Things of the same place that depend on this part. */
	inside?: number;
}

/** Ground with one name: x to the right and y towards the reader from the middle, on land 2.84 wide and 2.1 deep. */
export interface LandPart {
	id: string;
	name: string;
	x: number;
	y: number;
	r: number;
	/** 0 to 1, log10(1 + things that depend on it) / 6. Absent when nothing read says what does. */
	height?: number;
	/** Low ground for what depends on each other inside a place, under the lowest height. */
	relief?: number;
	fog?: number;
	gold?: number;
	red?: number;
	count: LandCount;
}

export interface LandPlace extends LandPart {
	/** Who named it: a person, or a source by what it calls its things. */
	named_by?: 'person' | 'source' | 'marmot';
	/** The type of a single thing, as Marmot has it. Absent for a place that holds several. */
	type?: string;
	/** The page of a single thing. */
	mrn?: string;
	/** Can be gone into. */
	open?: boolean;
	parts?: LandPart[];
}

/** The place an address on the land belongs to. */
export const placeOf = (at: string): string => at.split('/')[0];

/** The address of what lies inside `at`. */
export const inside = (at: string, id: string): string => (at ? `${at}/${id}` : id);

/** The address one level up. */
export const above = (at: string): string => at.split('/').slice(0, -1).join('/');
