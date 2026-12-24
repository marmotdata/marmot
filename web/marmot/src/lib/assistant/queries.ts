import type { Message } from './api.ts';

/** An answer's queries: the ones it rests on, each a card, and the earlier ones it does not, which fold into one line. */
export function splitQueries(messages: Message[]): { cards: Message[]; earlier: Message[] } {
	const queries = messages.filter(
		(msg) => msg.role === 'query' && msg.body.statement !== undefined
	);
	return {
		cards: queries.filter((msg) => !msg.body.superseded),
		earlier: queries.filter((msg) => msg.body.superseded)
	};
}

/** Where a page can be made from an answer that is done: under the last card it rests on, with its question and its last query. An answer that rests on none has no page. */
export function pageable(
	messages: Message[],
	running: boolean
): Record<number, { question: number; query: number }> {
	const out: Record<number, { question: number; query: number }> = {};
	let question = 0;
	let answer: Message[] = [];
	const flush = () => {
		const { cards, earlier } = splitQueries(answer);
		const card = cards.at(-1);
		if (question > 0 && card) {
			out[card.id] = { question, query: Math.max(card.id, earlier.at(-1)?.id ?? 0) };
		}
		answer = [];
	};
	for (const msg of messages) {
		if (msg.role === 'user') {
			flush();
			question = msg.id;
		} else answer.push(msg);
	}
	if (!running) flush();
	return out;
}
