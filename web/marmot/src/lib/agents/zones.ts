import { m } from '#lib/paraglide/messages.js';
import { timeZone } from '#lib/utils/timeZone.ts';

// A schedule keeps to the clock of one time zone, where none is UTC. Its times are written YYYY-MM-DDTHH:MM on that clock.

const UTC_NAMES = ['UTC', 'Etc/UTC', 'GMT', 'Etc/GMT'];

/** Names browsers still send for places that go by another. */
const RENAMED: Record<string, string> = {
	Calcutta: 'Kolkata',
	Katmandu: 'Kathmandu',
	Kiev: 'Kyiv',
	Rangoon: 'Yangon',
	Saigon: 'Ho Chi Minh'
};

/** The reader's own time zone, as a trigger holds one. */
export function ownZone(): string {
	const zone = timeZone();
	return !zone || UTC_NAMES.includes(zone) ? 'UTC' : zone;
}

/** Whose clock a time is on, to follow it: "Toronto time", or "UTC". */
export function zoneWords(zone: string | undefined): string {
	if (!zone || UTC_NAMES.includes(zone)) return m.agents_utc();
	// The names of these have the sign the other way round
	const fixed = /^Etc\/GMT([+-])(\d+)$/.exec(zone);
	if (fixed) return `${m.agents_utc()}${fixed[1] === '+' ? '-' : '+'}${fixed[2]}`;
	const place = zone.slice(zone.lastIndexOf('/') + 1).replaceAll('_', ' ');
	return m.agents_zone_time({ place: RENAMED[place] ?? place });
}

/** What the clock in a zone shows at an instant, in the form of a time in UTC. */
function onClock(at: number, zone: string): number {
	if (!zone) return at;
	const parts = Object.fromEntries(
		new Intl.DateTimeFormat('en-GB', {
			timeZone: zone,
			year: 'numeric',
			month: 'numeric',
			day: 'numeric',
			hour: 'numeric',
			minute: 'numeric',
			second: 'numeric',
			hourCycle: 'h23'
		})
			.formatToParts(at)
			.map((p) => [p.type, Number(p.value)])
	);
	return Date.UTC(parts.year, parts.month - 1, parts.day, parts.hour, parts.minute, parts.second);
}

const DAY = 86_400_000;

/** When the clock in a zone shows a time: the first time where it does so twice, and as long after the change where it skips it, as the server has it. */
export function instantOf(wall: Date, zone: string): Date {
	const shown = wall.getTime();
	const offset = (at: number) => onClock(at, zone) - at;
	const at = shown - offset(shown - DAY - DAY / 12);
	const later = shown - offset(at);
	return new Date(onClock(at, zone) !== shown && onClock(later, zone) === shown ? later : at);
}

/** The clock in a zone now, to look for the next time on it. */
export function clockNow(zone: string): Date {
	return new Date(onClock(Math.floor(Date.now() / 1000) * 1000, zone));
}

/** An instant as the value of a date and time field on a zone's clock. */
export function toZoneInput(iso: string | undefined, zone: string): string {
	const date = new Date(iso ?? '');
	if (Number.isNaN(date.getTime())) return '';
	return new Date(onClock(Math.floor(date.getTime() / 1000) * 1000, zone))
		.toISOString()
		.slice(0, 16);
}

/** The instant a date and time field on a zone's clock holds, or null when it holds none. */
export function fromZoneInput(value: string, zone: string): string | null {
	if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value)) return null;
	const wall = new Date(`${value}:00Z`);
	return Number.isNaN(wall.getTime()) ? null : instantOf(wall, zone).toISOString();
}
