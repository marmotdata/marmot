import { scrollToShow } from './bringIntoView.ts';

/** How long after a press of a key another one belongs to it, as the browser itself says for a mouse. */
const DOUBLE_PRESS = 500;

interface Press {
	/** When the finger went down, on the clock of the page. */
	began: number;
	/** Whether it is the rest of a double press or of a key held down. */
	again: boolean;
}

/** Tells a press that answers what the page asks from one that began before it could be read, such as the second of a double click. */
export class Presses {
	#press: Press | null = null;
	#lastKey = -Infinity;
	/** What has to be read first, with how to ask when it came into view. */
	#read = new Map<HTMLElement, () => number>();

	/** Watches how presses begin, for as long as the form is there. */
	watch = (form: HTMLElement) => {
		const page = form.ownerDocument;
		const watching = new AbortController();
		const on = { capture: true, signal: watching.signal };
		page.addEventListener(
			'pointerdown',
			(e) => {
				if (e.button === 0) this.#press = { began: e.timeStamp, again: false };
			},
			on
		);
		page.addEventListener('pointercancel', () => (this.#press = null), on);
		page.addEventListener(
			'keydown',
			(e) => {
				if (e.key !== 'Enter' && e.key !== ' ') return;
				// The space bar presses as it is let go, so holding it down is one press
				if (e.key === ' ' && e.repeat) return;
				this.#press = {
					began: e.timeStamp,
					again: e.repeat || e.timeStamp - this.#lastKey < DOUBLE_PRESS
				};
				this.#lastKey = e.timeStamp;
			},
			on
		);
		page.addEventListener('keyup', () => this.#done(), on);
		page.addEventListener(
			'click',
			(e) => {
				if (!e.isTrusted) return;
				// A screen reader presses without a pointer or a key
				this.#press ??= { began: e.timeStamp, again: false };
				if (e.detail > 1) this.#press.again = true;
				this.#done();
			},
			on
		);
		return () => watching.abort();
	};

	/** Marks what a person has to read before their next press counts. */
	first = (_what: unknown) => (node: HTMLElement) => {
		let since = Infinity;
		const look = (entries: IntersectionObserverEntry[]) => {
			for (const { time, intersectionRatio, intersectionRect } of entries) {
				const inView =
					intersectionRect.height > 0 &&
					(intersectionRatio >= 0.5 || intersectionRect.height >= window.innerHeight / 2);
				if (inView) since = Math.min(since, time);
			}
			if (since < Infinity) observer.disconnect();
		};
		const observer = new IntersectionObserver(look, {
			threshold: Array.from({ length: 21 }, (_, i) => i / 20)
		});
		this.#read.set(node, () => {
			// The browser tells it when it finds the time, which can be after the press
			look(observer.takeRecords());
			return since;
		});
		observer.observe(node);
		return () => {
			observer.disconnect();
			this.#read.delete(node);
		};
	};

	/** Whether the press at work began once everything there is to read was in view. One that came too early brings it into view. To be asked in the handler of the press. */
	counts(): boolean {
		const { began, again } = this.#press ?? { began: performance.now(), again: false };
		for (const [node, since] of this.#read) {
			if (!again && began > since()) continue;
			scrollToShow(node);
			return false;
		}
		return true;
	}

	/** Forgets the press once its handlers have run. */
	#done() {
		const press = this.#press;
		setTimeout(() => {
			if (this.#press === press) this.#press = null;
		});
	}
}
