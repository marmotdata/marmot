import { columnList } from '#components/schema/columnFacts.ts';
import { m } from '#lib/paraglide/messages.js';
import { formatList, formatNumber, formatRelativeTime } from '../utils/format.ts';

export type Doing = 'reading' | 'writing' | 'counting' | 'joining' | 'linking' | 'placing';

/** One thing that Marmot is at now. */
export interface Now {
	doing: Doing;
	of?: string;
	with?: string;
	id?: string;
	with_id?: string;
	mrn?: string;
	with_mrn?: string;
}

/** What Home is told of what Marmot learns. */
export interface Learned {
	working: boolean;
	now: Now[];
	things: number;
	links: number;
	joins: { proved: number };
	last_learned_at?: string;
	newest: Lesson[];
	to_confirm: Question[];
	/** Only for somebody who may connect a source, and only while there is one. */
	would_help?: WouldHelp;
}

/** A source that what is in the catalog points at and nobody has connected. */
export interface WouldHelp {
	id: string;
	plugin_id: string;
	name: string;
	things: number;
	/** What those are from, where that is one or two sources. */
	from?: string[];
	hosts: string[];
	/** The most of what they point at that connecting it can bring. */
	readable: number;
}

/** One thing that Marmot has learned. */
export interface Lesson {
	what: 'join' | 'link' | 'replaces' | 'span' | 'repeats';
	of: string;
	id?: string;
	mrn?: string;
	with?: string;
	with_id?: string;
	with_mrn?: string;
	columns?: string[];
	to_columns?: string[];
	values?: number;
	values_found?: number;
	/** What a column runs from and to, in a few words. */
	said?: string;
	standing: 'fact' | 'likely';
	at: string;
	/** Who said that a join is right, where that is what it rests on. */
	confirmed?: { by: string; at: string };
}

/** A guess that a person can settle. */
export interface Question extends Lesson {
	/** The line of the table's facts that says it. */
	line?: string;
	/** What leaves a join open: its values only count up, or are few. */
	doubt?: 'counts_up' | 'few';
	may_confirm?: boolean;
}

/** Whether there is anything to tell. */
export const worthTelling = (l: Learned): boolean =>
	l.working ||
	!!l.last_learned_at ||
	l.links + l.joins.proved + l.to_confirm.length > 0 ||
	!!l.would_help;

/** What is being done now, of the first thing named, or nothing where nothing runs. */
export function doingNow(l: Learned): string {
	if (!l.working) return '';
	const now = l.now[0];
	if (!now) return m.home_learning_working();
	const { of, with: other } = now;
	switch (now.doing) {
		case 'reading':
			return of ? m.home_learning_reading({ name: of }) : m.home_learning_phase_reading();
		case 'writing':
			return of ? m.home_learning_writing({ name: of }) : m.home_learning_phase_writing();
		case 'counting':
			return of ? m.home_learning_counting({ name: of }) : m.home_learning_phase_counting();
		case 'joining':
			return of && other && of !== other
				? m.home_learning_joining({ name: of, other })
				: m.home_learning_phase_joining();
		case 'linking':
			return of ? m.home_learning_linking({ name: of }) : m.home_learning_phase_linking();
		case 'placing':
			return m.home_learning_phase_placing();
		default:
			return m.home_learning_working();
	}
}

/** The phase alone, for reading out: the names within one change too fast to be heard. */
export const phaseNow = (l: Learned): string =>
	l.working ? doingNow({ ...l, now: l.now.slice(0, 1).map(({ doing }) => ({ doing })) }) : '';

/** How long ago, to stand within a sentence. */
export function ago(at: string): string {
	const when = formatRelativeTime(at);
	return when === m.common_just_now() ? when.toLocaleLowerCase() : when;
}

/** When it last learned something, for when nothing runs. */
export function lastLearned(l: Learned): string {
	return l.last_learned_at ? m.home_learning_last({ when: ago(l.last_learned_at) }) : '';
}

const count = (n: number) => ({ count: n, formatted: formatNumber(n) });

/** What Marmot knows, in numbers. One that is none is left out. */
export function known(l: Learned): string[] {
	return [
		l.links ? m.home_learning_links(count(l.links)) : '',
		l.joins.proved ? m.home_learning_joins(count(l.joins.proved)) : '',
		l.to_confirm.length ? m.home_learning_to_confirm(count(l.to_confirm.length)) : '',
		l.would_help ? m.home_learning_would_help({ formatted: formatNumber(1) }) : ''
	].filter(Boolean);
}

const SECOND = 1000;

/** How long until Home asks again: soon while something runs or has changed, and twice as long each time the answer was the same. */
export function pace(before: number, working: boolean, changed: boolean): number {
	const [first, most] = working ? [3 * SECOND, 10 * SECOND] : [5 * SECOND, 120 * SECOND];
	return changed || !before ? first : Math.min(before * 2, most);
}

/** A piece of a sentence. One with a thing is its name and leads to it. */
export interface Piece {
	text: string;
	mrn?: string;
}

const OF = '\u0001';
const WITH = '\u0002';

/** What was learned, in plain words, with the names apart so that each can be a link. */
export function lessonWords(l: Lesson): Piece[] {
	return sentenceOf(l)
		.split(new RegExp(`(${OF}|${WITH})`))
		.flatMap((text): Piece[] => {
			if (text === OF) return [{ text: l.of, mrn: l.mrn }];
			if (text === WITH) return [{ text: l.with ?? '', mrn: l.with_mrn }];
			return text ? [{ text }] : [];
		});
}

/** What points at a source that nobody has connected. */
export function wouldHelpWords(w: WouldHelp): string {
	const said = { things: formatNumber(w.things), hosts: formatList(w.hosts) };
	return w.from?.length
		? m.home_learned_point_from({ ...said, from: formatList(w.from) })
		: m.home_learned_point(said);
}

/** Why a join is only a guess: what matches, and why that may be chance. */
export function doubtWords(q: Question): string {
	const few = q.doubt === 'few';
	if (!q.values || q.values_found === undefined)
		return few ? m.home_learned_few() : m.home_learned_counts_up();
	const { count: all, formatted } = count(q.values);
	if (q.values_found >= all)
		return few
			? m.home_learned_few_all({ count: all, formatted })
			: m.home_learned_counts_up_all({ formatted });
	const some = { found: formatNumber(q.values_found), formatted };
	return few ? m.home_learned_few_some(some) : m.home_learned_counts_up_some(some);
}

function sentenceOf(l: Lesson): string {
	const name = { of: OF, other: WITH };
	const columns = columnList(l.columns ?? []);
	switch (l.what) {
		case 'join': {
			if (l.standing === 'likely') return m.home_learned_join_maybe({ ...name, columns });
			if (!l.values || l.values_found === undefined)
				return m.home_learned_join({ ...name, columns });
			const { count: all, formatted } = count(l.values);
			return l.values_found >= all
				? m.home_learned_join_all({ ...name, columns, count: all, formatted })
				: m.home_learned_join_some({
						...name,
						columns,
						found: formatNumber(l.values_found),
						formatted
					});
		}
		case 'replaces':
			return m.home_learned_replaces(name);
		case 'span':
			return m.home_learned_span({ of: OF, said: l.said ?? columns });
		case 'repeats':
			return m.home_learned_repeats({ of: OF, columns });
		default:
			return l.with ? m.home_learned_link(name) : OF;
	}
}
