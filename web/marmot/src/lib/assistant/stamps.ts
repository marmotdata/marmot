import { dateLocale } from '#lib/utils/dateLocale.ts';

// When a conversation was last written in, in the person's own time zone.

/** Whole days from today: 0 today, -1 yesterday, 1 tomorrow. */
export function daysFromToday(date: Date, now: Date = new Date()): number {
	const day = (d: Date) => Date.UTC(d.getFullYear(), d.getMonth(), d.getDate());
	return Math.round((day(date) - day(now)) / 86_400_000);
}

/** The time for one from today or yesterday, which its group's heading names, and the date for one from before. */
export function formatStamp(iso: string): string {
	const date = new Date(iso);
	if (Number.isNaN(date.getTime())) return '';
	if (daysFromToday(date) >= -1)
		return date.toLocaleTimeString(dateLocale(), { hour: '2-digit', minute: '2-digit' });
	return date.toLocaleDateString(dateLocale(), {
		day: 'numeric',
		month: 'short',
		year: date.getFullYear() === new Date().getFullYear() ? undefined : 'numeric'
	});
}
