import { listPages, makePage } from './api.ts';

/** Which answers in chat have a page, so each says "Make a page" or opens the one it has. */
class PagesState {
	/** Whether pages can be made here, which takes an encryption key. Null until asked. */
	available = $state<boolean | null>(null);
	private made = $state<Record<number, string>>({});

	/** Asks which answers have a page. Until it is known, or when it cannot be asked, no answer offers one. */
	async load(): Promise<void> {
		const list = await listPages().catch(() => null);
		if (!list) return;
		this.available = list.available;
		this.made = Object.fromEntries(
			list.pages.flatMap((p) => (p.made_from ? [[p.made_from, p.id]] : []))
		);
	}

	/** The page made of the answer to a question. */
	of(questionId: number): string | undefined {
		return this.made[questionId];
	}

	async make(conversationId: string, questionId: number, messageId: number): Promise<string> {
		const { id } = await makePage(conversationId, messageId);
		this.made = { ...this.made, [questionId]: id };
		return id;
	}

	forget(pageId: string): void {
		this.made = Object.fromEntries(Object.entries(this.made).filter(([, id]) => id !== pageId));
	}
}

export const pages = new PagesState();
