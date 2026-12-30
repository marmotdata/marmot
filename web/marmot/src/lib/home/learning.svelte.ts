import { fetchApi } from '#lib/api.ts';
import { lastLearned, pace, phaseNow, type Learned } from './learning.ts';

/** Follows what Marmot learns for as long as Home is looked at. */
export class Learning {
	/** Null until it is known, and where this person is told nothing. */
	now = $state.raw<Learned | null>(null);
	/** Whether an answer came at all, be it that nothing is told. */
	asked = $state(false);
	/** Counts the answers that said something runs, so that each can be shown once. */
	beats = $state(0);
	/** What is read out: each phase once in a stretch of work, and the end of it. */
	said = $state('');
	#told: string[] = [];
	/** Settled here. The server keeps its answers for a while, so the next may still bring them. */
	#settled: string[] = [];
	#onthings: () => void;
	#onlearned: () => void;
	#text = '';
	#wait = 0;
	#turn = 0;
	#timer: ReturnType<typeof setTimeout> | undefined;

	/** `onthings` is told when there are more or fewer things than before, and `onlearned` when the first came or a stretch of work has ended, as the page then has more to show. */
	constructor(onthings: () => void, onlearned: () => void) {
		this.#onthings = onthings;
		this.#onlearned = onlearned;
	}

	/** Asks at once, and again later until `stop`. */
	look = async (): Promise<void> => {
		this.stop();
		const turn = this.#turn;
		const res = await fetchApi('/home/learned').catch(() => null);
		const text = res?.ok ? await res.text().catch(() => '') : '';
		if (turn !== this.#turn) return;
		const was = this.now;
		this.asked = true;
		if (text) {
			if (text !== this.#text) this.now = this.#open(JSON.parse(text) as Learned);
		} else {
			// What is known stays, but nobody can say now that something runs
			this.now = was && res?.status !== 403 ? { ...was, working: false, now: [] } : null;
		}
		const working = !!this.now?.working;
		if (working) this.beats++;
		this.#tell();
		this.#wait = pace(this.#wait, working, text !== this.#text);
		this.#text = text;
		this.#timer = setTimeout(this.look, this.#wait);
		if (!text || !was) return;
		const things = this.now?.things ?? 0;
		if ((was.working && !working) || (!was.things && things)) this.#onlearned();
		else if (was.things !== things) this.#onthings();
	};

	/** Takes away what somebody has settled, by its line or, where it is a source that would help, by its id. */
	settle(line: string): void {
		this.#settled.push(line);
		if (this.now) this.now = this.#open(this.now);
	}

	#open(l: Learned): Learned {
		const open = {
			...l,
			to_confirm: l.to_confirm.filter((q) => !this.#settled.includes(q.line ?? ''))
		};
		if (this.#settled.includes(l.would_help?.id ?? '')) delete open.would_help;
		return open;
	}

	#tell(): void {
		const phase = this.now ? phaseNow(this.now) : '';
		if (!phase) {
			if (this.now && this.#told.length) this.said = lastLearned(this.now);
			this.#told = [];
		} else if (!this.#told.includes(phase)) {
			this.#told.push(phase);
			this.said = phase;
		}
	}

	stop(): void {
		clearTimeout(this.#timer);
		this.#turn++;
	}

	/** Asks no more while nobody can see it, and at once when they come back. */
	seen = (): void => {
		this.#wait = 0;
		if (document.hidden) this.stop();
		else void this.look();
	};
}
