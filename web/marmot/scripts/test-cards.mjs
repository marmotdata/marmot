/**
 * Shows that every rule of cardcheck.mjs fires and stays quiet: the cards in internal/evals/fixtures/cards, at least one
 * of every type, have no fault, and each one in broken-cards.json, a good card with one thing changed, has just the
 * fault it is there for. Part of `pnpm run lint`; Node runs the TypeScript directly.
 *
 *   node scripts/test-cards.mjs
 */

import { readFileSync } from 'fs';
import { dirname, join } from 'path';
import { fileURLToPath } from 'url';
import { CARD_TYPES, checkTranscript, RULES } from './cardcheck.mjs';

const fixtures = join(
	dirname(fileURLToPath(import.meta.url)),
	...['..', '..', '..', 'internal', 'evals', 'fixtures']
);
const read = (...path) => JSON.parse(readFileSync(join(fixtures, ...path), 'utf8'));

let failed = 0;
const fail = (message) => {
	failed++;
	console.error(message);
};
const said = (faults) =>
	faults.map((f) => `${f.rule} at ${f.at}: ${f.message}`).join('; ') || 'none';

let good = 0;
for (const type of CARD_TYPES) {
	const cards = checkTranscript(read('cards', `${type}.json`));
	if (!cards.some((card) => card.type === type)) fail(`${type}.json has no card of its type`);
	for (const card of cards) {
		good++;
		if (card.faults.length)
			fail(`${type}, turn ${card.turn} is good and has faults: ${said(card.faults)}`);
	}
}

/** What holds the last key of a path such as rows.0.1 in a card */
function parent(card, path) {
	const keys = path.split('.');
	const last = keys.pop();
	return [keys.reduce((at, key) => at[key], card), last];
}

const fired = new Set();
const broken = read('broken-cards.json');
for (const { rule, why, card: type, turn, set = {}, unset = [], repeat = {} } of broken) {
	const transcript = read('cards', `${type}.json`);
	const from = transcript.turns[turn - 1];
	const card = from.events[0]?.data ?? from.stored.at(-1).body;
	for (const [path, value] of Object.entries(set)) {
		const [at, key] = parent(card, path);
		at[key] = value;
	}
	for (const path of unset) {
		const [at, key] = parent(card, path);
		delete at[key];
	}
	for (const [path, times] of Object.entries(repeat)) {
		const [at, key] = parent(card, path);
		at[key] = `${at[key] || 'More'} `.repeat(times);
	}
	const faults = checkTranscript({ ...transcript, turns: [from] }).flatMap((c) => c.faults);
	if (!faults.length || faults.some((f) => f.rule !== rule))
		fail(`${why} (${type}, turn ${turn}) should be ${rule} alone and is ${said(faults)}`);
	else fired.add(rule);
}
for (const rule of Object.keys(RULES))
	if (!fired.has(rule)) fail(`nothing shows that ${rule} fires`);

if (failed) process.exit(1);
console.log(`cards: ${good} good and ${broken.length} broken cards read as they should`);
