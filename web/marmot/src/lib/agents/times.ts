import { m } from '#lib/paraglide/messages.js';
import { dateLocale } from '#lib/utils/dateLocale.ts';

// When something on an agent happened or happens next, in the reader's own time zone as pipelines and changes show it. A schedule keeps to the clock of its own time zone, so the words that describe one name it.

function hhmm(date: Date): string {
	return date.toLocaleTimeString(dateLocale(), {
		hour: '2-digit',
		minute: '2-digit',
		hourCycle: 'h23'
	});
}

function dayOnly(date: Date): string {
	const sameYear = date.getFullYear() === new Date().getFullYear();
	return date.toLocaleDateString(dateLocale(), {
		day: 'numeric',
		month: 'short',
		...(sameYear ? {} : { year: 'numeric' })
	});
}

/** Whole days from today where the reader is: 0 today, -1 yesterday, 1 tomorrow. */
export function daysFromToday(date: Date): number {
	// Counted in UTC so a day the clocks change on is still one day
	const day = (d: Date) => Date.UTC(d.getFullYear(), d.getMonth(), d.getDate());
	return Math.round((day(date) - day(new Date())) / 86_400_000);
}

function parse(iso: string | undefined): Date | null {
	if (!iso) return null;
	const date = new Date(iso);
	return Number.isNaN(date.getTime()) ? null : date;
}

/** When something happened, as a row says it: "08:00" today, "Yesterday 16:42", then the date. */
export function formatStamp(iso: string | undefined): string {
	const date = parse(iso);
	if (!date) return '';
	const days = daysFromToday(date);
	if (days === 0) return hhmm(date);
	if (days === -1) return m.agents_stamp_yesterday({ time: hhmm(date) });
	return dayOnly(date);
}

/** A time to come, as a row says it: "Today 18:00", "Tomorrow 08:00", then the date and time. */
export function formatNext(iso: string | undefined): string {
	const date = parse(iso);
	if (!date) return '';
	const days = daysFromToday(date);
	if (days === 0) return m.agents_stamp_today({ time: hhmm(date) });
	if (days === 1) return m.agents_stamp_tomorrow({ time: hhmm(date) });
	return m.agents_stamp_on({ date: dayOnly(date), time: hhmm(date) });
}

/** A time inside a sentence: "today at 08:00", "yesterday at 16:42", "on 2 Dec at 08:00". */
export function dayAt(iso: string | undefined): string {
	const date = parse(iso);
	if (!date) return '';
	const days = daysFromToday(date);
	if (days === 0) return m.agents_day_today_at({ time: hhmm(date) });
	if (days === -1) return m.agents_day_yesterday_at({ time: hhmm(date) });
	return m.agents_day_on_at({ date: dayOnly(date), time: hhmm(date) });
}

/** The day a time falls on, for headings over rows: "Today", "Yesterday", then the date. */
export function dayHeading(iso: string | undefined): string {
	const date = parse(iso);
	if (!date) return '';
	const days = daysFromToday(date);
	if (days === 0) return m.agents_day_today();
	if (days === -1) return m.agents_day_yesterday();
	return dayOnly(date);
}

/** The time of day alone, for rows under a day heading. */
export function timeOfDay(iso: string | undefined): string {
	const date = parse(iso);
	return date ? hhmm(date) : '';
}
