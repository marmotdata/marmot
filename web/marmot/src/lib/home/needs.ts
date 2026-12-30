import { changeTitle, visible } from '#lib/changes/view.ts';
import { m } from '#lib/paraglide/messages.js';
import { formatList, formatNumber } from '#lib/utils/format.ts';

export type NeedKind = 'change' | 'pipeline' | 'review';

/** A job of the catalog whose newest run failed in the last day. It waits for nobody in particular. */
export interface FailedJob {
	id: string;
	name: string;
	mrn: string;
	at: string;
	/** How many other jobs failed too. */
	others: number;
}

/** One thing that waits for the person looking. */
export interface Need {
	kind: NeedKind;
	id: string;
	title: string;
	tool?: string;
	source?: string;
	undo?: boolean;
	why: 'you' | 'team' | 'set_up' | 'may' | 'nobody';
}

export interface Needs {
	/** Up to three, what is theirs first. */
	rows: Need[];
	/** The kinds that were read, with how many wait. */
	looked: { kind: NeedKind; total: number }[];
	/** The kinds that could not be read. */
	unread: (NeedKind | 'job')[];
	failed?: FailedJob;
}

export function needTitle(n: Need): string {
	if (n.kind === 'pipeline') return m.home_needs_pipeline({ name: visible(n.title) });
	if (n.kind === 'review') return m.home_needs_review({ name: visible(n.title) });
	return changeTitle({
		summary: n.title,
		action: n.tool ?? '',
		tool_title: n.tool,
		source: n.source ?? '',
		undo_of: n.undo ? n.id : undefined
	});
}

/** Why it waits for them and not for somebody else. */
export function needWhy(n: Need): string {
	if (n.kind === 'change') {
		if (n.why === 'you') return m.home_needs_named();
		return n.why === 'team' ? m.home_needs_named_team() : m.home_needs_may();
	}
	if (n.why === 'you') return m.home_needs_owned();
	if (n.why === 'team') return m.home_needs_owned_team();
	return n.why === 'set_up' ? m.home_needs_set_up() : m.home_needs_unowned();
}

/** Which job failed, and how many more did. */
export function failedTitle({ name, others }: FailedJob): string {
	return others
		? m.home_needs_jobs({ name: visible(name), count: others, formatted: formatNumber(others) })
		: m.home_needs_pipeline({ name: visible(name) });
}

/** What waits beside the rows, by kind, since each kind has a page of its own that lists it. */
export function moreNeeds(needs: Needs): { kind: NeedKind; label: string }[] {
	const words = {
		change: m.home_needs_more_changes,
		pipeline: m.home_needs_more_pipelines,
		review: m.home_needs_more_reviews
	};
	return needs.looked.flatMap(({ kind, total }) => {
		const count = total - needs.rows.filter((r) => r.kind === kind).length;
		return count > 0
			? [{ kind, label: words[kind]({ count, formatted: formatNumber(count) }) }]
			: [];
	});
}

/** The kinds as a sentence names them. */
export function kindsInWords(kinds: Needs['unread']): string {
	const words = {
		change: m.home_needs_kind_changes,
		pipeline: m.home_needs_kind_pipelines,
		review: m.home_needs_kind_reviews,
		job: m.home_needs_kind_jobs
	};
	return formatList(kinds.map((k) => words[k]()));
}
